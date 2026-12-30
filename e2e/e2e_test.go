//go:build e2e

package e2e

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/graphtransport"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/testutil"
)

// Suite state set once by TestMain and read by every test.
//
//nolint:gochecknoglobals // TestMain can hand suite setup to tests only through package variables.
var (
	binaryPath          string
	drive               string
	drive2              string // optional second drive for multi-drive E2E tests
	logDir              string
	liveConfig          testutil.LiveTestConfig
	suiteTimingRecorder *e2eTimingRecorder
	suiteQuirkRecorder  *e2eQuirkRecorder
	// suiteNames tells CI's log filter (testutil/redact) the names this run
	// meets on the test accounts.
	suiteNames *testutil.NameRecorder

	// suiteShortcuts are the paths of the shortcuts on each test drive, read
	// before the first test. A test of the account's own files leaves them all
	// out of its sync (driveSection), a test of a shortcut all but its own
	// (writeShortcutConfig).
	suiteShortcuts = map[string][]string{}
)

// secondAccountSkip is why a test that needs two accounts did not run.
const secondAccountSkip = "needs a second test account, and ONEDRIVE_TEST_DRIVE_2 is not set"

// requireSecondAccount skips a test that needs two accounts when the run has
// one: a test of two drives, and every test of something shared, since only
// another account can share it.
func requireSecondAccount(t *testing.T) {
	t.Helper()

	if drive2 == "" {
		t.Skip(secondAccountSkip)
	}
}

func TestMain(m *testing.M) {
	// Load live-test env files and validate safety guards before anything else.
	root := findModuleRoot()
	cfg, err := testutil.LoadLiveTestConfig(root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: %v\n", err)
		os.Exit(1)
	}
	liveConfig = cfg
	drive = cfg.PrimaryDrive
	drive2 = cfg.SecondaryDrive
	suiteNames = testutil.NewNameRecorder(root)

	testutil.ValidateAllowlist("ONEDRIVE_TEST_DRIVE")

	// Optional second drive for multi-drive E2E tests. Validated against
	// allowlist when set; multi-drive tests skip gracefully when empty.
	if drive2 != "" {
		testutil.ValidateAllowlist("ONEDRIVE_TEST_DRIVE_2")
		fmt.Fprintln(os.Stderr, "E2E multi-drive: ONEDRIVE_TEST_DRIVE_2 is set")
	}

	for _, variable := range cfg.DefaultedFixtureVariables {
		fmt.Fprintln(os.Stderr, "E2E fixtures: "+variable+" is unset; its default applies")
	}

	// Set up directory isolation (must be after drive is set, before binary build).
	cleanupIsolation := setupIsolation()

	// Build binary to temp dir.
	tmpDir, err := os.MkdirTemp("", "onedrive-e2e-*")
	if err != nil {
		fmt.Fprintf(os.Stderr, "creating temp dir: %v\n", err)
		os.Exit(1)
	}

	binaryPath = filepath.Join(tmpDir, "onedrive-go")
	buildSuiteBinary(binaryPath)

	// Set up debug log directory for E2E visibility.
	logDir = resolveSuiteLogDir()

	fmt.Fprintf(os.Stderr, "E2E debug logs: %s\n", logDir)
	suiteTimingRecorder, err = newE2ETimingRecorder(logDir)
	if err != nil {
		abortSuitef(cleanupIsolation, tmpDir, "creating E2E timing recorder: %v", err)
	}
	suiteQuirkRecorder, err = newE2EQuirkRecorder(logDir)
	if err != nil {
		abortSuitef(cleanupIsolation, tmpDir, "creating E2E quirk recorder: %v", err)
	}

	suiteCfgPath := filepath.Join(tmpDir, "e2e-suite-config.toml")
	if err := writeSuiteConfig(suiteCfgPath, drive, drive2); err != nil {
		abortSuitef(cleanupIsolation, tmpDir, "writing E2E suite config: %v", err)
	}
	if os.Getenv(e2eSkipSuiteScrubEnvVar) == "1" {
		fmt.Fprintf(os.Stderr, "E2E preflight scrub skipped via %s\n", e2eSkipSuiteScrubEnvVar)
	} else {
		if err := scrubRemoteSuiteArtifacts(suiteCfgPath, drive, drive2); err != nil {
			abortSuitef(cleanupIsolation, tmpDir, "scrubbing E2E remote artifacts: %v", err)
		}
		if err := recordAccountNames(suiteCfgPath, drive, drive2); err != nil {
			abortSuitef(cleanupIsolation, tmpDir, "recording the names on the test accounts, which no log may show: %v", err)
		}
	}
	if err := findShortcuts(drive, drive2); err != nil {
		abortSuitef(cleanupIsolation, tmpDir, "finding the shortcuts on the test drives: %v", err)
	}

	// Run tests, then clean up explicitly. os.Exit does not run defers,
	// so we must call cleanup before exiting to preserve rotated tokens.
	code := m.Run()
	cleanupIsolation()
	removeSuiteTempDir(tmpDir)
	os.Exit(code)
}

// buildSuiteBinary builds the CLI under test into path, exiting the process
// on failure.
func buildSuiteBinary(path string) {
	//nolint:gosec // a fixed `go build` of this module into the suite's own temp dir
	cmd := exec.CommandContext(context.Background(), "go", "build", "-o", path, ".")
	cmd.Dir = findModuleRoot()
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "building binary: %v\n", err)
		os.Exit(1)
	}
}

// abortSuitef reports a TestMain setup failure, undoes the isolation and temp
// dir set up so far, and exits. It never returns.
func abortSuitef(cleanupIsolation func(), tmpDir, format string, values ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", values...)
	cleanupIsolation()
	removeSuiteTempDir(tmpDir)
	os.Exit(1)
}

// resolveSuiteLogDir returns the E2E debug log directory: E2E_LOG_DIR when
// set, otherwise a fresh temp dir. It exits the process on failure because it
// runs from TestMain, before any test can report an error.
func resolveSuiteLogDir() string {
	if dir := os.Getenv("E2E_LOG_DIR"); dir != "" {
		//nolint:gosec // E2E_LOG_DIR is set by the CI workflow or the developer running the suite
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			fmt.Fprintf(os.Stderr, "creating E2E log dir: %v\n", mkErr)
			os.Exit(1)
		}

		return dir
	}

	dir, mkErr := os.MkdirTemp("", "onedrive-e2e-logs-*")
	if mkErr != nil {
		fmt.Fprintf(os.Stderr, "creating E2E log temp dir: %v\n", mkErr)
		os.Exit(1)
	}

	return dir
}

// removeSuiteTempDir removes the suite's build temp dir, reporting (but not
// failing on) a removal error so a leaked dir is visible in the CI log.
func removeSuiteTempDir(dir string) {
	if err := os.RemoveAll(dir); err != nil {
		fmt.Fprintf(os.Stderr, "WARNING: removing E2E temp dir %s: %v\n", dir, err)
	}
}

type syncAttemptResult struct {
	Stdout string
	Stderr string
	Err    error
}

func writeSuiteConfig(path string, drives ...string) error {
	var builder strings.Builder
	for _, driveID := range drives {
		if driveID == "" {
			continue
		}

		fmt.Fprintf(&builder, "[%q]\n", driveID)
	}

	if err := os.WriteFile(path, []byte(builder.String()), 0o600); err != nil {
		return fmt.Errorf("writing suite config %s: %w", path, err)
	}

	return nil
}

func scrubRemoteSuiteArtifacts(cfgPath string, drives ...string) error {
	for _, driveID := range drives {
		if driveID == "" {
			continue
		}

		if err := scrubRemoteDriveArtifacts(cfgPath, driveID); err != nil {
			return err
		}
	}

	return nil
}

// scrubRemoteDriveArtifacts deletes what earlier runs left in a drive's
// root, but nothing that holds a shortcut (ownDrive.artifacts).
func scrubRemoteDriveArtifacts(cfgPath string, driveID string) error {
	ownDrive, err := openOwnDrive(driveID)
	if err != nil {
		return err
	}
	deletable, kept, err := ownDrive.artifacts(context.Background())
	if err != nil {
		return fmt.Errorf("listing what earlier runs left on %s: %w", driveID, err)
	}
	for i := range kept {
		fmt.Fprintf(os.Stderr, "E2E preflight scrub: drive=%s keeps %s, which holds a shortcut\n", driveID, "/"+kept[i].Name)
	}

	for i := range deletable {
		remotePath := "/" + deletable[i].Name
		fmt.Fprintf(os.Stderr, "E2E preflight scrub: drive=%s deleting %s\n", driveID, remotePath)

		_, delStdout, delStderr, delErr := execCLI(cfgPath, nil, driveID, "rm", "-r", remotePath)
		if delErr != nil && !cliReportsRemoteItemMissing(delStderr) {
			return fmt.Errorf("deleting %s during preflight scrub on %s: %w\nstdout: %s\nstderr: %s",
				remotePath, driveID, delErr, outputTail(delStdout), outputTail(delStderr))
		}
	}

	return nil
}

// recordAccountNames records, before any test can print one, the names of
// everything a person put on the suite's drives and of everything shared with
// their accounts. The verifier starts the suite several times in one job, and
// the start that scrubs records for all.
func recordAccountNames(cfgPath string, drives ...string) error {
	for _, driveID := range drives {
		if driveID == "" {
			continue
		}
		ownDrive, err := openOwnDrive(driveID)
		if err != nil {
			return err
		}
		names, err := ownDrive.foreignNames(context.Background())
		if err != nil {
			return err
		}
		if err = suiteNames.Record(names...); err != nil {
			return fmt.Errorf("record the names on a drive: %w", err)
		}

		// Its JSON output is recorded as every command's is (execCLI).
		email, err := accountEmailOfDrive(driveID)
		if err != nil {
			return err
		}
		deadline := time.Now().Add(transientGraphRetryTimeout)
		for attempt := 0; ; attempt++ {
			_, err := sharedListForRecipientRaw(cfgPath, nil, email)
			if err == nil {
				break
			}
			if time.Now().After(deadline) {
				return err
			}
			sleepForLiveTestPropagation(pollBackoff(attempt))
		}
	}

	return nil
}

// findShortcuts fills suiteShortcuts.
func findShortcuts(drives ...string) error {
	for _, driveID := range drives {
		if driveID == "" {
			continue
		}
		ownDrive, err := openOwnDrive(driveID)
		if err != nil {
			return err
		}
		if suiteShortcuts[driveID], err = ownDrive.shortcutPaths(context.Background()); err != nil {
			return fmt.Errorf("list the shortcuts of %s: %w", driveID, err)
		}
	}

	return nil
}

// openOwnDrive is the drive of a test account, read with the suite's own copy
// of its token.
func openOwnDrive(driveID string) (*ownDrive, error) {
	tokenPath := filepath.Join(testDataDir, testutil.TokenFileName(driveID))
	ts, err := graph.TokenSourceFromPath(tokenPath, graphtransport.AuthClient(), slog.New(slog.DiscardHandler))
	if err != nil {
		return nil, fmt.Errorf("load the token of %s: %w", driveID, err)
	}

	return &ownDrive{
		baseURL: graph.DefaultBaseURL,
		client:  &http.Client{Timeout: time.Minute},
		token:   ts.Token,
		pause:   retry.TimeSleep,
	}, nil
}

// findModuleRoot walks up from the current dir to find go.mod.
func findModuleRoot() string {
	// Fallback to ".." — e2e/ is one level below module root.
	return testutil.FindModuleRoot("..")
}

// shouldAddDebug returns true unless args already contain a mutually exclusive
// verbosity flag (--quiet, -q, --verbose, -v, --debug).
func shouldAddDebug(args []string) bool {
	for _, a := range args {
		switch a {
		case "--quiet", "-q", "--verbose", "-v", "--debug":
			return false
		}
	}

	return true
}

// logCLIExecution appends CLI invocation details to a per-test debug log file.
func logCLIExecution(t *testing.T, args []string, stdout, stderr string) {
	t.Helper()

	if err := appendDebugLogChunk(debugLogPath(t.Name()), cliExecutionLogEntry(args, stdout, stderr)); err != nil {
		t.Logf("warning: cannot write debug log: %v", err)
	}
}

// cliExecutionLogEntry is the debug-log record of one CLI invocation.
func cliExecutionLogEntry(args []string, stdout, stderr string) string {
	return fmt.Sprintf(
		"=== %s ===\nCMD: %s\n--- STDOUT ---\n%s\n--- STDERR ---\n%s\n\n",
		time.Now().Format(time.RFC3339),
		strings.Join(args, " "),
		stdout,
		stderr,
	)
}

// registerLogDump registers a cleanup that prints, when the test failed, the
// last part of its debug log and the file that holds the whole of it
// (debugLogDump), and else the file's name.
func registerLogDump(t *testing.T) {
	t.Helper()

	logPath := debugLogPath(t.Name())

	t.Cleanup(func() {
		if t.Failed() {
			data, err := os.ReadFile(logPath) //nolint:gosec // the per-test debug log under the suite's own log dir
			if err != nil {
				return
			}

			t.Log(debugLogDump(logPath, string(data)))
		} else {
			t.Logf("debug log: %s", logPath)
		}
	})
}

func debugLogPath(testName string) string {
	return filepath.Join(logDir, debugLogFileName(testName))
}

// writeMinimalConfig writes a config file with drive but no sync_dir: enough for
// every command but sync.
func writeMinimalConfig(t *testing.T) string {
	t.Helper()

	content := fmt.Sprintf("[%q]\n", drive)
	cfgPath := writeConfigFile(t, content)

	return cfgPath
}

// skipIfPersonalDrive skips the test if the primary test drive is a Personal
// OneDrive account. Some Graph API endpoints (e.g., /special/recyclebin) are
// only available on Business/SharePoint drives.
func skipIfPersonalDrive(t *testing.T) {
	t.Helper()

	if strings.HasPrefix(drive, "personal:") {
		t.Skip("skipping: test requires Business/SharePoint drive (personal drive does not support this API)")
	}
}

// --- CLI execution helpers ---

// makeCmd creates an exec.Cmd for the CLI binary with explicit environment.
// envOverrides (if non-nil) are applied on top of the current process env,
// ensuring child processes have deterministic environments regardless of
// any concurrent env mutations. When nil, the process env is inherited as-is.
func makeCmd(args []string, envOverrides map[string]string) *exec.Cmd {
	//nolint:gosec // runs the suite-built CLI binary; args come from the test itself
	cmd := exec.CommandContext(context.Background(), binaryPath, args...)
	if len(envOverrides) > 0 {
		env := os.Environ()
		for k, v := range envOverrides {
			found := false
			prefix := k + "="
			for i, e := range env {
				if strings.HasPrefix(e, prefix) {
					env[i] = prefix + v
					found = true
					break
				}
			}
			if !found {
				env = append(env, prefix+v)
			}
		}
		cmd.Env = env
	}
	return cmd
}

// stopDaemon sends SIGTERM to a daemon the test started and reaps it, unless
// the test body already did. It is meant for t.Cleanup, so it logs rather
// than fails: the test's own assertions have already run.
func stopDaemon(t *testing.T, cmd *exec.Cmd) {
	t.Helper()

	if cmd.Process == nil || cmd.ProcessState != nil {
		return
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Logf("signaling daemon: %v", err)
	}

	waitForDaemonExit(t, cmd)
}

// waitForDaemonExit reaps a daemon after the test has signaled it. The exit
// status is logged, not asserted: these tests verify the daemon's effects, and
// a SIGTERM'd process may legitimately report a signal exit.
func waitForDaemonExit(t *testing.T, cmd *exec.Cmd) {
	t.Helper()

	if err := cmd.Wait(); err != nil {
		t.Logf("daemon exited with: %v", err)
	}
}

// pollTimeout is the default timeout for polling helpers waiting on Graph API
// eventual consistency. 30 seconds covers observed propagation delays.
const pollTimeout = 30 * time.Second

// sharedTargetSearchTimeout covers a shortcut fixture's shared folder in
// shared --json: Graph's search can lag longer than ordinary list/stat
// propagation.
const sharedTargetSearchTimeout = 2 * time.Minute

// remoteWritePropagationTimeout covers slower live-account propagation after
// successful writes. GitHub-hosted CI has observed newly created folders/files
// take longer than pollTimeout to become readable via list/stat.
const remoteWritePropagationTimeout = 2 * time.Minute

// remoteDeletePropagationTimeout covers eventual disappearance after remote
// deletes. Live accounts can continue listing deleted entries briefly after
// the delete command itself has succeeded.
const remoteDeletePropagationTimeout = 2 * time.Minute

// syncConvergeTimeout bounds a requireSyncEventuallyConverges loop whose passes
// wait for OneDrive to show a change: delta carrying a put or a delete the
// test made, which can trail the request by 60 to 120 seconds
// (graph-api-quirks.md, "Delta Endpoint Consistency Lag"), or a listing showing what the passes uploaded. The minute beyond the
// longest lag keeps a pass that lands on that edge from failing the wait.
const syncConvergeTimeout = 3 * time.Minute

// remoteScopeTransitionTimeout covers sync-scope transitions that require a
// follow-up reconcile pass before remote reads settle on the new state.
const remoteScopeTransitionTimeout = 3 * time.Minute

// daemonPollTimeout is the default timeout for polling in daemon tests.
// Daemon operations may take longer than one-shot sync due to poll intervals.
const daemonPollTimeout = 3 * time.Minute

// transientGraphRetryTimeout covers the rare case where a live Graph read-only
// command hits repeated 502/503/504 gateway failures before succeeding.
const transientGraphRetryTimeout = 4 * time.Minute

// pollBackoff returns exponential backoff: 500ms, 1s, 2s, 4s cap.
func pollBackoff(attempt int) time.Duration {
	base := 500 * time.Millisecond
	d := base << uint(attempt)

	maxBackoff := 4 * time.Second
	if d > maxBackoff {
		return maxBackoff
	}

	return d
}

// pollCLIWithConfigRetryingTransientGraphFailures retries only when a live CLI
// read fails due to an upstream Graph gateway error. Real command regressions
// still fail immediately instead of being retried until timeout.
func pollCLIWithConfigRetryingTransientGraphFailures(
	t *testing.T, cfgPath string, env map[string]string, driveID string, args ...string,
) (string, string) {
	t.Helper()

	timeout := transientGraphRetryTimeout
	deadline := time.Now().Add(timeout)

	for attempt := 0; ; attempt++ {
		stdout, stderr, err := runCLICore(t, cfgPath, env, driveID, args...)
		if err == nil {
			return stdout, stderr
		}

		if !isRetryableGraphGatewayFailure(stderr) {
			require.NoErrorf(t, err, "CLI command %v failed\nstdout: %s\nstderr: %s",
				args, outputTail(stdout), outputTail(stderr))
		}

		if time.Now().After(deadline) {
			require.Failf(t, "pollCLIWithConfigRetryingTransientGraphFailures: timed out",
				"after %v waiting for success of %v through transient Graph failures\nlast stdout: %s\nlast stderr: %s",
				timeout, args, outputTail(stdout), outputTail(stderr))
		}

		sleepForLiveTestPropagation(pollBackoff(attempt))
	}
}

// syncConvergePollInterval is the pause between two passes of
// requireSyncEventuallyConverges: long enough for delta to move on.
const syncConvergePollInterval = 5 * time.Second

// syncRunner is the drive selection the converge helpers run their one-shot
// sync passes against: the suite's default drive, one named drive, or every
// configured drive at once. It hands back a pass's exit error instead of
// failing the test, so each helper decides what a failed pass means.
//
// A one-shot sync in a live test either goes through one of the helpers built
// on a runner, or stays a single call with a "Single pass by design:" comment
// saying what that one pass proves (an "Uploaded ..." or "Up to date" line, a
// conflict, a dry run, an idempotence check). A converge loop would hide a
// regression where a pass that should finish in one go needs two, so a site
// whose proof is the pass itself never moves into one.
type syncRunner struct {
	cfgPath string
	env     map[string]string
	// driveID is the resolved --drive value; empty runs every configured
	// drive (no --drive flag).
	driveID string
}

// syncRunnerForDrive runs against one drive; an empty driveID is the suite's
// default drive, as in runCLIWithConfig.
func syncRunnerForDrive(cfgPath string, env map[string]string, driveID string) syncRunner {
	return syncRunner{cfgPath: cfgPath, env: env, driveID: resolveDriveSelection(env, driveID)}
}

// syncRunnerAllDrives runs every configured drive in one pass, as
// runCLIWithoutDrive does.
func syncRunnerAllDrives(cfgPath string, env map[string]string) syncRunner {
	return syncRunner{cfgPath: cfgPath, env: env}
}

func (r syncRunner) run(t *testing.T, args ...string) (string, string, error) {
	t.Helper()

	return runCLICore(t, r.cfgPath, r.env, r.driveID, args...)
}

// requireSyncEventuallyConverges runs `sync args...` on the default drive
// until ready holds for a pass, for state that reaches the client only
// eventually (a remote change not yet in delta). A pass's non-zero exit is
// handed to ready, which decides.
//
// It returns the stdout of every pass, in order. What a sync did, an action
// its summary names, may be in any of them: an earlier pass can have done the
// work and ended with an error from unrelated churn, leaving a later clean
// pass nothing to name. What must hold of the converged pass is ready's.
func requireSyncEventuallyConverges(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	timeout time.Duration,
	description string,
	ready func(syncAttemptResult) bool,
	args ...string,
) string {
	t.Helper()

	return requireSyncEventuallyConvergesWith(t, syncRunnerForDrive(cfgPath, env, ""), timeout, description, ready, args...)
}

// requireSyncEventuallyConvergesForDrive is requireSyncEventuallyConverges
// against one named drive.
func requireSyncEventuallyConvergesForDrive(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	driveID string,
	timeout time.Duration,
	description string,
	ready func(syncAttemptResult) bool,
	args ...string,
) string {
	t.Helper()

	return requireSyncEventuallyConvergesWith(t, syncRunnerForDrive(cfgPath, env, driveID), timeout, description, ready, args...)
}

// requireSyncEventuallyConvergesAllDrives is requireSyncEventuallyConverges
// with every configured drive in each pass.
func requireSyncEventuallyConvergesAllDrives(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	timeout time.Duration,
	description string,
	ready func(syncAttemptResult) bool,
	args ...string,
) string {
	t.Helper()

	return requireSyncEventuallyConvergesWith(t, syncRunnerAllDrives(cfgPath, env), timeout, description, ready, args...)
}

func requireSyncEventuallyConvergesWith(
	t *testing.T,
	runner syncRunner,
	timeout time.Duration,
	description string,
	ready func(syncAttemptResult) bool,
	args ...string,
) string {
	t.Helper()

	var stdouts []string
	syncArgs := append([]string{"sync"}, args...)
	startedAt := time.Now()
	deadline := time.Now().Add(timeout)

	for attempt := 0; ; attempt++ {
		var last syncAttemptResult
		last.Stdout, last.Stderr, last.Err = runner.run(t, syncArgs...)
		stdouts = append(stdouts, last.Stdout)
		requireLeftWorkExitsNonZero(t, last)
		if ready(last) {
			recordTimingEvent(t, timingKindSyncConvergence, description, runner.driveID, syncArgs,
				timeout, time.Since(startedAt), attempt+1, timingOutcomeSuccess)
			return strings.Join(stdouts, "\n")
		}

		if time.Now().After(deadline) {
			recordTimingEvent(t, timingKindSyncConvergence, description, runner.driveID, syncArgs,
				timeout, time.Since(startedAt), attempt+1, timingOutcomeTimeout)
			require.Failf(
				t,
				"requireSyncEventuallyConverges: timed out",
				"%s\ntimeout: %v\nlastErr: %v\nlastStdout: %s\nlastStderr: %s",
				description,
				timeout,
				last.Err,
				outputTail(last.Stdout),
				outputTail(last.Stderr),
			)
		}

		sleepForLiveTestPropagation(syncConvergePollInterval)
	}
}

// syncLeftWorkPattern matches the one-shot summary of a drive whose run left
// work: an action failed, work was left for the next sync, or the store
// still holds a condition that keeps a file unsynced. Such a run exits 1
// (R-6.6.28).
var syncLeftWorkPattern = regexp.MustCompile(`\d+ failed|will be retried on the next sync|still not synced`)

// syncPassFinishedWork reports whether a pass exited zero and left no work.
// A requireSyncEventuallyConverges predicate that waits for remote state and
// then reads what the same pass uploaded checks it, so the loop also runs
// through a transient failure on another action.
func syncPassFinishedWork(result syncAttemptResult) bool {
	return result.Err == nil && !syncLeftWorkPattern.MatchString(result.Stdout)
}

// requireLeftWorkExitsNonZero checks one half of the one-shot contract on
// every pass: a summary that says the run left work comes with a non-zero
// exit (R-6.6.28). The other half, that a non-zero exit comes with such a
// summary, holds only where no drive error is expected; the helpers that
// need a pass to succeed check it themselves.
func requireLeftWorkExitsNonZero(t *testing.T, result syncAttemptResult) {
	t.Helper()

	if syncLeftWorkPattern.MatchString(result.Stdout) {
		require.Errorf(t, result.Err, "a one-shot sync whose summary says it left work must exit non-zero\nstdout: %s\nstderr: %s",
			outputTail(result.Stdout), outputTail(result.Stderr))
	}
}

// syncRetryableWorkPattern matches the part of a one-shot summary a later
// pass can finish without the user: failed actions and work left for the
// next sync. A condition the store holds ("still not synced") is not in it.
var syncRetryableWorkPattern = regexp.MustCompile(`\d+ failed|will be retried on the next sync`)

// runSyncUntilOnlyConditionsRemain runs a one-shot sync on the default drive
// for a test that made a condition the scan records on purpose (a name or a
// path OneDrive refuses). It runs again while a pass left work a later pass
// can finish (a transient failure), and returns the first pass whose only
// left work is what the store still holds. That pass exits 1: a file stays
// unsynced (R-6.6.28). It returns that pass's summary (stdout) and debug log
// (stderr).
func runSyncUntilOnlyConditionsRemain(t *testing.T, cfgPath string, env map[string]string, args ...string) (string, string) {
	t.Helper()

	runner := syncRunnerForDrive(cfgPath, env, "")
	syncArgs := append([]string{"sync"}, args...)
	deadline := time.Now().Add(transientGraphRetryTimeout)

	for attempt := 0; ; attempt++ {
		stdout, stderr, err := runner.run(t, syncArgs...)
		if !syncRetryableWorkPattern.MatchString(stdout) {
			requireSyncLeftWork(t, stdout, stderr, err)
			return stdout, stderr
		}
		requireLeftWorkExitsNonZero(t, syncAttemptResult{Stdout: stdout, Stderr: stderr, Err: err})

		if time.Now().After(deadline) {
			require.Failf(t, "runSyncUntilOnlyConditionsRemain: timed out",
				"%v still left retryable work after %v and %d passes\nlast stdout: %s\nlast stderr: %s",
				syncArgs, transientGraphRetryTimeout, attempt+1, outputTail(stdout), outputTail(stderr))
		}

		sleepForLiveTestPropagation(pollBackoff(attempt))
	}
}

// requireSyncExitMatchesSummary checks the one-shot contract on one pass: it
// exits non-zero exactly when its summary says it left work (R-6.6.28). A
// non-zero exit without that summary is a drive that could not sync, which
// fails the test. It reports whether the pass left work.
func requireSyncExitMatchesSummary(
	t *testing.T,
	runner syncRunner,
	syncArgs []string,
	stdout, stderr string,
	err error,
) bool {
	t.Helper()

	// --quiet drops the summary; the command error still says it.
	leftWork := syncLeftWorkPattern.MatchString(stdout) || syncLeftWorkErrorPattern.MatchString(stderr)
	if leftWork != (err != nil) {
		require.Failf(t, "a one-shot sync exits non-zero exactly when its summary says it left work",
			"CLI command %s (drive=%s): left work %v, err: %v\nstdout: %s\nstderr: %s",
			syncArgs, runner.driveID, leftWork, err,
			outputTail(stdout), outputTail(stderr))
	}

	return leftWork
}

// runSyncPass runs one one-shot sync pass on the default drive for a test
// whose proof is that pass itself (a line it prints, a tree it leaves alone,
// a session it resumes). The pass may leave work a transient failure causes:
// it then exits 1 and says so, and the test's own assertion on the pass
// decides. A pass that exits non-zero without saying it left work is a drive
// that could not sync and fails the test. It returns the pass's summary
// (stdout) and debug log (stderr).
func runSyncPass(t *testing.T, cfgPath string, env map[string]string, args ...string) (string, string) {
	t.Helper()

	return runSyncPassWith(t, syncRunnerForDrive(cfgPath, env, ""), args...)
}

// runSyncPassForDrive is runSyncPass against one named drive.
func runSyncPassForDrive(t *testing.T, cfgPath string, env map[string]string, driveID string, args ...string) (string, string) {
	t.Helper()

	return runSyncPassWith(t, syncRunnerForDrive(cfgPath, env, driveID), args...)
}

// runSyncPassAllDrives is runSyncPass with every configured drive.
func runSyncPassAllDrives(t *testing.T, cfgPath string, env map[string]string, args ...string) (string, string) {
	t.Helper()

	return runSyncPassWith(t, syncRunnerAllDrives(cfgPath, env), args...)
}

func runSyncPassWith(t *testing.T, runner syncRunner, args ...string) (string, string) {
	t.Helper()

	syncArgs := append([]string{"sync"}, args...)
	stdout, stderr, err := runner.run(t, syncArgs...)
	requireSyncExitMatchesSummary(t, runner, syncArgs, stdout, stderr, err)

	return stdout, stderr
}

// syncExitLeftWork is the exit status of a one-shot sync that finished but
// left work (R-6.6.28, R-6.6.31).
const syncExitLeftWork = 1

// requireSyncLeftWork checks that a one-shot sync pass finished but left
// work: it exits 1, its summary says what was left, and its error says the
// run left files unsynced.
func requireSyncLeftWork(t *testing.T, stdout, stderr string, err error) {
	t.Helper()

	var exitErr *exec.ExitError
	require.ErrorAsf(t, err, &exitErr, "a sync that left work must exit non-zero\nstdout: %s\nstderr: %s", outputTail(stdout), outputTail(stderr))
	require.Equalf(t, syncExitLeftWork, exitErr.ExitCode(), "stderr: %s", outputTail(stderr))
	require.Regexp(t, syncLeftWorkPattern, stdout)
	require.Contains(t, stderr, "unsynced", "the command error says the run left files unsynced")
}

// runSyncThroughTransientFailures runs a one-shot sync on the default drive
// that must finish its work, and runs it again while a pass left work (a
// dropped connection or a 5xx on one transfer). One live sync is not a proof
// that every action ran: a test that asserts the remote result of a single
// pass fails on the network's bad minute rather than on the client. Every
// pass must say it left work exactly when it exits non-zero (R-6.6.28): an
// exit without that summary is a drive that could not sync and fails the
// test at once. Work that does not clear (a condition the test made on
// purpose) fails the test at the deadline; a test that expects one runs its
// sync with runCLIWithConfigAllowError and asserts the exit instead. It
// returns the last pass's summary (stdout) and the debug log (stderr) of
// every pass, in order. It does nothing for delta lag: a remote change not
// yet in delta needs requireSyncEventuallyConverges.
func runSyncThroughTransientFailures(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	args ...string,
) (string, string) {
	t.Helper()

	return runSyncThroughTransientFailuresWith(t, syncRunnerForDrive(cfgPath, env, ""), args...)
}

// runSyncThroughTransientFailuresForDrive is runSyncThroughTransientFailures
// against one named drive.
func runSyncThroughTransientFailuresForDrive(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	driveID string,
	args ...string,
) (string, string) {
	t.Helper()

	return runSyncThroughTransientFailuresWith(t, syncRunnerForDrive(cfgPath, env, driveID), args...)
}

// runSyncThroughTransientFailuresAllDrives is runSyncThroughTransientFailures
// with every configured drive in each pass; one drive's left work repeats
// the pass for all of them.
func runSyncThroughTransientFailuresAllDrives(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	args ...string,
) (string, string) {
	t.Helper()

	return runSyncThroughTransientFailuresWith(t, syncRunnerAllDrives(cfgPath, env), args...)
}

func runSyncThroughTransientFailuresWith(t *testing.T, runner syncRunner, args ...string) (string, string) {
	t.Helper()

	var stderrAll strings.Builder
	syncArgs := append([]string{"sync"}, args...)
	startedAt := time.Now()
	deadline := startedAt.Add(transientGraphRetryTimeout)
	description := "sync completes its work through transient failures"

	for attempt := 0; ; attempt++ {
		stdout, stderr, err := runner.run(t, syncArgs...)
		leftWork := requireSyncExitMatchesSummary(t, runner, syncArgs, stdout, stderr, err)
		stderrAll.WriteString(stderr)

		if !leftWork {
			if attempt > 0 {
				recordTimingEvent(t, timingKindSyncConvergence, description, runner.driveID, syncArgs,
					transientGraphRetryTimeout, time.Since(startedAt), attempt+1, timingOutcomeSuccess)
			}
			return stdout, stderrAll.String()
		}

		if time.Now().After(deadline) {
			recordTimingEvent(t, timingKindSyncConvergence, description, runner.driveID, syncArgs,
				transientGraphRetryTimeout, time.Since(startedAt), attempt+1, timingOutcomeTimeout)
			require.Failf(t, "runSyncThroughTransientFailures: timed out",
				"%v still left work after %v and %d passes\nlast stdout: %s\nlast stderr: %s",
				syncArgs, transientGraphRetryTimeout, attempt+1, outputTail(stdout), outputTail(stderr))
		}

		sleepForLiveTestPropagation(pollBackoff(attempt))
	}
}
