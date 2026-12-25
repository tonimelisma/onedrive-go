//go:build e2e

package e2e

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	_ "modernc.org/sqlite"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/testutil"
)

type statIDJSON struct {
	ID string `json:"id"`
}

// ---------------------------------------------------------------------------
// Sync test helpers (available under the base e2e tag for both fast and full)
// ---------------------------------------------------------------------------

// writeSyncConfig creates a minimal TOML config file pointing to the given
// syncDir for the test drive. Each test gets per-test state DB isolation via
// XDG_DATA_HOME override. The token file is copied from TestMain's isolated
// data dir (testDataDir). Returns the config path and environment overrides
// that must be passed to CLI child processes (not set in process env).
func writeSyncConfig(t *testing.T, syncDir string) (string, map[string]string) {
	t.Helper()

	return writeSyncConfigWithOptions(t, syncDir, "")
}

// driveSection is the config section that syncs a test drive's own files with
// syncDir: the drive's shortcuts are left out. A test of shared folders
// writes its section without this.
func driveSection(driveID, syncDir string) string {
	ignored := make([]string, 0, len(suiteShortcuts[driveID]))
	for _, shortcut := range suiteShortcuts[driveID] {
		ignored = append(ignored, strconv.Quote(shortcut))
	}

	return fmt.Sprintf("[%q]\nsync_dir = %q\nignored_dirs = [%s]\n", driveID, syncDir, strings.Join(ignored, ", "))
}

// writeIsolatedSharedRootSyncConfig creates a per-test sync config that targets
// a freshly created remote folder via a shared-root canonical ID. Nightly
// bidirectional sync/watch coverage uses this to keep provider-owned drive-root
// churn outside the test's authority boundary while still exercising the real
// shared-root sync path.
func writeIsolatedSharedRootSyncConfig(t *testing.T, syncDir string) (string, map[string]string) {
	t.Helper()

	return writeIsolatedSharedRootSyncConfigWithOptions(t, syncDir, "")
}

func writeIsolatedSharedRootSyncConfigWithOptions(
	t *testing.T,
	syncDir string,
	extraTOML string,
) (string, map[string]string) {
	t.Helper()

	cfgPath, env, _ := writeIsolatedSharedRootWriterConfig(t, syncDir, extraTOML, nil)

	return cfgPath, env
}

// isolatedSharedRoot is a fresh remote folder synced as a shared root: its
// canonical drive ID and owning remote drive.
type isolatedSharedRoot struct {
	canonicalID   string
	remoteDriveID string
}

// writeIsolatedSharedRootWriterConfig writes a per-writer config (its own
// data dir, state and home) syncing syncDir with an isolated shared root:
// root, or a fresh one when root is nil. A second call with the first's root
// is a second client on the same folder (the two-writer tests).
func writeIsolatedSharedRootWriterConfig(
	t *testing.T,
	syncDir string,
	extraTOML string,
	root *isolatedSharedRoot,
) (string, map[string]string, *isolatedSharedRoot) {
	t.Helper()

	env := isolatedClient(t, drive)
	dataDir := filepath.Join(env["XDG_DATA_HOME"], "onedrive-go")

	if root == nil {
		root = createIsolatedSharedRoot(t, dataDir)
	}

	require.NoError(t, config.UpdateCatalogForDataDir(t.Context(), dataDir, func(catalog *config.Catalog) error {
		catalog.UpsertDrive(&config.CatalogDrive{
			CanonicalID:   root.canonicalID,
			DriveType:     driveid.DriveTypeShared,
			RemoteDriveID: root.remoteDriveID,
		})
		return nil
	}))

	content := fmt.Sprintf(`%s["%s"]
sync_dir = %q
`, extraTOML, root.canonicalID, syncDir)

	cfgPath := writeConfigFile(t, content)

	env["ONEDRIVE_GO_DRIVE"] = root.canonicalID

	waitForSharedRootListingVisible(t, cfgPath, env, root.canonicalID)

	return cfgPath, env, root
}

// createIsolatedSharedRoot makes a fresh remote folder, removed when the
// test ends, and resolves its shared-root identity through the catalog in
// dataDir.
func createIsolatedSharedRoot(t *testing.T, dataDir string) *isolatedSharedRoot {
	t.Helper()

	rootFolder := fmt.Sprintf("e2e-sync-root-%d", time.Now().UnixNano())
	t.Cleanup(func() { cleanupRemoteFolder(t, rootFolder) })

	opsCfgPath := writeMinimalConfig(t)
	mkdirRemoteFolderForDrive(t, opsCfgPath, nil, drive, "/"+rootFolder)
	stdout, _ := runCLIWithConfig(t, opsCfgPath, nil, "stat", "--json", "/"+rootFolder)

	var stat statIDJSON
	require.NoError(t, json.Unmarshal([]byte(stdout), &stat))
	require.NotEmpty(t, stat.ID, "isolated shared-root setup should resolve the remote folder item ID")

	ownerCID, err := driveid.NewCanonicalID(drive)
	require.NoError(t, err)

	catalog, err := config.LoadCatalogForDataDir(dataDir)
	require.NoError(t, err)

	ownerDrive, found := catalog.DriveByCanonicalID(ownerCID)
	require.Truef(t, found, "missing catalog drive record for %s", drive)
	require.NotEmpty(t, ownerDrive.RemoteDriveID, "catalog drive record for %s should include remote drive ID", drive)

	sharedCID, err := driveid.ConstructShared(ownerCID.AccountID(), ownerDrive.RemoteDriveID, stat.ID)
	require.NoError(t, err)

	return &isolatedSharedRoot{
		canonicalID:   sharedCID.String(),
		remoteDriveID: ownerDrive.RemoteDriveID,
	}
}

// compareWithBaseline hashes every file the state database holds a synced hash
// of. It returns how many hold what the database says, and, by its path in the
// database, how each other one differs.
func compareWithBaseline(t *testing.T, cfgPath string, env map[string]string) (int, map[string]string) {
	t.Helper()

	logger := slog.New(slog.DiscardHandler)
	cfg, err := config.LoadOrDefault(cfgPath, logger)
	require.NoError(t, err)

	catalog, err := config.LoadCatalogForDataDir(filepath.Join(env["XDG_DATA_HOME"], "onedrive-go"))
	require.NoError(t, err)

	canonicalID, driveCfg, err := config.MatchDrive(cfg, catalog, resolveDriveSelection(env, ""), logger)
	require.NoError(t, err)

	store, err := syncstore.NewSyncStore(t.Context(), stateDBPathForEnv(canonicalID, env), logger)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, store.Close(t.Context()))
	}()

	baseline, err := store.Load(t.Context())
	require.NoError(t, err)

	tree, err := synctree.Open(driveCfg.SyncDir)
	require.NoError(t, err)

	same, differing := 0, map[string]string{}
	baseline.ForEachPath(func(path string, entry syncdomain.BaselineEntry) {
		if entry.ItemType != syncdomain.ItemTypeFile {
			return
		}

		// The database holds NFC names, the disk may hold another form.
		local, err := tree.Abs(tree.Spelling(path))
		require.NoError(t, err)
		info, err := os.Stat(local)
		if errors.Is(err, fs.ErrNotExist) {
			differing[path] = "missing"
			return
		}
		require.NoError(t, err)
		if entry.LocalSizeKnown && info.Size() != entry.LocalSize {
			differing[path] = "other size"
			return
		}
		if entry.LocalHash == "" {
			return
		}

		hash, err := driveops.ComputeQuickXorHashContext(t.Context(), local)
		require.NoError(t, err)
		if hash != entry.LocalHash {
			differing[path] = "other content"
			return
		}
		same++
	})

	return same, differing
}

func stateDBPathForEnv(canonicalID driveid.CanonicalID, env map[string]string) string {
	if canonicalID.IsZero() {
		return ""
	}

	dataDir := env["XDG_DATA_HOME"]
	if dataDir != "" {
		dataDir = filepath.Join(dataDir, "onedrive-go")
	} else {
		home := env["HOME"]
		switch runtime.GOOS {
		case "darwin":
			dataDir = filepath.Join(home, "Library", "Application Support", "onedrive-go")
		default:
			dataDir = filepath.Join(home, ".local", "share", "onedrive-go")
		}
	}

	sanitized := strings.ReplaceAll(canonicalID.String(), ":", "_")
	return filepath.Join(dataDir, "state_"+sanitized+".db")
}

// snapshotLocalTree captures a deterministic view of a test-owned local
// subtree. Full-suite sync tests share one live drive account, so unrelated
// remote churn can legitimately produce global delta activity between two sync
// passes. Comparing the owned subtree before and after a follow-up sync lets
// tests assert their own convergence without depending on the rest of the
// shared drive staying perfectly still.
func snapshotLocalTree(t *testing.T, root string) map[string]string {
	t.Helper()

	_, err := os.Stat(root)
	if os.IsNotExist(err) {
		return map[string]string{
			".": "missing",
		}
	}
	require.NoError(t, err, "stat the local tree's root")

	snapshot := map[string]string{}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		rel, relErr := filepath.Rel(root, path)
		if relErr != nil {
			return fmt.Errorf("relativize %s: %w", path, relErr)
		}

		key := filepath.ToSlash(rel)
		if d.IsDir() {
			snapshot[key] = "dir"
			return nil
		}

		data, readErr := os.ReadFile(path) //nolint:gosec // walking the test-owned local tree
		if readErr != nil {
			return fmt.Errorf("read %s: %w", path, readErr)
		}

		info, infoErr := d.Info()
		if infoErr != nil {
			return fmt.Errorf("stat %s: %w", path, infoErr)
		}

		sum := sha256.Sum256(data)
		snapshot[key] = fmt.Sprintf(
			"file:%o:%d:%x",
			info.Mode().Perm(),
			len(data),
			sum,
		)

		return nil
	})
	require.NoError(t, err, "snapshot the local tree")

	return snapshot
}

func assertConflictCopyContains(t *testing.T, localDir string, stem string, expected string) {
	t.Helper()

	matches, err := filepath.Glob(filepath.Join(localDir, stem+".conflict-*"))
	require.NoError(t, err)
	require.NotEmpty(t, matches, "conflict copy should exist for %s", stem)
	assert.Equal(t, expected, string(mustReadFile(t, matches[0])))
}

// assertSyncLeavesLocalTreeStable proves that a follow-up sync did not mutate
// the caller-owned subtree, even if unrelated live-drive activity caused other
// delta events elsewhere in the shared test account. The pass may leave work
// a transient failure causes (it then exits 1 and says so); the tree is the
// proof. args are the CLI arguments, "sync" included.
func assertSyncLeavesLocalTreeStable(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	root string,
	args ...string,
) string {
	t.Helper()

	runner := syncRunnerForDrive(cfgPath, env, "")
	before := snapshotLocalTree(t, root)
	out, stderr, err := runner.run(t, args...)
	requireSyncExitMatchesSummary(t, runner, args, out, stderr, err)
	after := snapshotLocalTree(t, root)
	assert.Equal(t, before, after, "sync should not mutate the test-owned local tree")

	return out
}

// assertSyncLeavesLocalTreeStableLeavingConditions is
// assertSyncLeavesLocalTreeStable for a drive that holds a condition the test
// made on purpose (a name OneDrive refuses): the pass must not mutate the
// subtree, and it exits 1, because the condition keeps a file unsynced
// (R-6.6.28).
func assertSyncLeavesLocalTreeStableLeavingConditions(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	root string,
	args ...string,
) string {
	t.Helper()

	before := snapshotLocalTree(t, root)
	out, stderr, err := runCLIWithConfigAllowError(t, cfgPath, env, args...)
	requireSyncLeftWork(t, out, stderr, err)
	after := snapshotLocalTree(t, root)
	assert.Equal(t, before, after, "sync should not mutate the test-owned local tree")

	return out
}

const (
	remoteFixtureMkdirMaxAttempts = 3
	remoteFixturePutMaxAttempts   = 3
)

func mkdirRemoteFolder(t *testing.T, cfgPath string, env map[string]string, remotePath string) {
	t.Helper()

	mkdirRemoteFolderForDrive(t, cfgPath, env, resolveDriveSelection(env, ""), remotePath)
}

func mkdirRemoteFolderForDrive(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	driveID string,
	remotePath string,
) {
	t.Helper()

	for attempt := 0; ; attempt++ {
		stdout, stderr, mkdirErr := runCLIWithConfigAllowErrorForDrive(
			t,
			cfgPath,
			env,
			driveID,
			"mkdir",
			remotePath,
		)
		if mkdirErr == nil {
			break
		}

		decision := classifyFixtureMkdirCommandFailure(stderr)
		if attempt >= remoteFixtureMkdirMaxAttempts-1 || !decision.Retry {
			require.NoErrorf(t, mkdirErr, "CLI command %v failed\nstdout: %s\nstderr: %s",
				[]string{"mkdir", remotePath}, outputTail(stdout), outputTail(stderr))
		}
		recordLiveProviderRecurrenceEvent(
			t,
			fmt.Sprintf("mkdir %s", remotePath),
			decision,
			quirkOutcomeRetried,
			mkdirErr.Error(),
		)

		sleepForLiveTestPropagation(pollBackoff(attempt))
	}

	waitForRemoteExactStatVisible(t, cfgPath, env, driveID, remotePath)
}

// putRemoteFile uploads string content to a remote path via a temp file.
// cfgPath must point to a valid config with the drive section; env overrides
// (if non-nil) are forwarded to the CLI child process. The helper deliberately
// retries only the command-window fresh-parent convergence families when the
// file is only fixture setup for another test. That keeps unrelated tests from
// depending on a single CLI invocation being the one where Graph finally makes
// a freshly created parent path writable again.
func putRemoteFile(t *testing.T, cfgPath string, env map[string]string, remotePath, content string) {
	t.Helper()

	putRemoteFileForDrive(t, cfgPath, env, resolveDriveSelection(env, ""), remotePath, content)
}

func putRemoteFileForDrive(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	driveID string,
	remotePath string,
	content string,
) {
	t.Helper()

	tmpFile, err := os.CreateTemp("", "e2e-put-*")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())

	_, err = tmpFile.WriteString(content)
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	for attempt := 0; ; attempt++ {
		stdout, stderr, putErr := runCLIWithConfigAllowErrorForDrive(
			t,
			cfgPath,
			env,
			driveID,
			"put",
			tmpFile.Name(),
			remotePath,
		)
		if putErr == nil {
			break
		}

		decision := classifyFixturePutCommandFailure(stderr)
		if attempt >= remoteFixturePutMaxAttempts-1 || !decision.Retry {
			require.NoErrorf(t, putErr, "CLI command %v failed\nstdout: %s\nstderr: %s",
				[]string{"put", tmpFile.Name(), remotePath}, outputTail(stdout), outputTail(stderr))
		}
		recordLiveProviderRecurrenceEvent(
			t,
			fmt.Sprintf("put %s", remotePath),
			decision,
			quirkOutcomeRetried,
			putErr.Error(),
		)

		sleepForLiveTestPropagation(pollBackoff(attempt))
	}

	waitForRemoteFixtureSeedVisible(t, cfgPath, env, driveID, remotePath)
}

// getRemoteFile downloads a remote file and returns its content as a string.
// cfgPath must point to a valid config with the drive section; env overrides
// (if non-nil) are forwarded to the CLI child process.
// cleanupRemoteFolder is a best-effort remote cleanup for use in t.Cleanup.
func cleanupRemoteFolder(t *testing.T, folder string) {
	t.Helper()
	cleanupRemoteFolderForDrive(t, drive, folder)
}

// ---------------------------------------------------------------------------
// Fast sync tests (run on every CI push under the "e2e" tag)
// ---------------------------------------------------------------------------
//
// These tests intentionally run sequentially. Sync currently observes the
// whole drive, so concurrent remote mutations from sibling tests can pollute
// the delta feed and make fixture expectations nondeterministic.

func TestE2E_Sync_UploadOnly(t *testing.T) {
	registerLogDump(t)

	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfig(t, syncDir)

	// Create unique test folder and files.
	testFolder := fmt.Sprintf("e2e-sync-up-%d", time.Now().UnixNano())
	localDir := filepath.Join(syncDir, testFolder)
	require.NoError(t, os.MkdirAll(localDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(localDir, "upload-test.txt"), []byte("sync upload test\n"), 0o600))

	// Cleanup remote after test.
	t.Cleanup(func() { cleanupRemoteFolder(t, testFolder) })

	// Run sync --upload-only.
	// Single pass by design: this one pass must name each file it uploads; it
	// may leave work a transient failure causes.
	out, _ := runSyncPass(t, cfgPath, env, "--upload-only")
	assert.Contains(t, out, "(upload only)")
	assert.Contains(t, out, "Uploaded "+testFolder+"/upload-test.txt", "each uploaded file is named")

	// Upload-only success is persisted in the durable baseline immediately even
	// when follow-on remote path reads still lag Graph visibility convergence.
	relPath := filepath.ToSlash(filepath.Join(testFolder, "upload-test.txt"))
	requireBaselinePathPresent(t, env, relPath)
}

func TestE2E_Sync_DownloadOnly(t *testing.T) {
	registerLogDump(t)

	syncDir := t.TempDir()
	cfgPath, env := writeSyncConfig(t, syncDir)
	opsCfgPath := writeMinimalConfig(t)

	// Create a unique folder + file remotely via put.
	testFolder := fmt.Sprintf("e2e-sync-dl-%d", time.Now().UnixNano())
	remotePath := "/" + testFolder + "/download-test.txt"
	content := []byte("sync download test\n")

	// Create remote folder + file.
	mkdirRemoteFolderForDrive(t, opsCfgPath, nil, drive, "/"+testFolder)

	tmpFile, err := os.CreateTemp("", "e2e-sync-dl-*")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())

	_, err = tmpFile.Write(content)
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	runCLIWithConfig(t, opsCfgPath, nil, "put", tmpFile.Name(), remotePath)
	waitForRemoteFixtureSeedVisible(t, opsCfgPath, nil, drive, remotePath)

	// Cleanup remote after test.
	t.Cleanup(func() { cleanupRemoteFolder(t, testFolder) })

	// Run sync --download-only.
	localPath := filepath.Join(syncDir, testFolder, "download-test.txt")
	var downloaded []byte
	syncOut := requireSyncEventuallyConverges(
		t,
		cfgPath,
		env,
		90*time.Second,
		"download-only sync should eventually materialize the remote file after delta catches up",
		func(result syncAttemptResult) bool {
			if result.Err != nil {
				return false
			}

			data, readErr := os.ReadFile(localPath) //nolint:gosec // a file inside the test's own sync dir
			if readErr != nil {
				return false
			}

			downloaded = data
			return bytes.Equal(downloaded, content)
		},
		"--download-only",
	)
	assert.Contains(t, syncOut, "(download only)")
	assert.Equal(t, content, downloaded)
}

// isolatedClient gives a client its own data and home folders, signed in to
// the accounts of driveIDs, and returns the environment its CLI child
// processes run with.
func isolatedClient(t *testing.T, driveIDs ...string) map[string]string {
	t.Helper()

	dataHome := t.TempDir()
	dataDir := filepath.Join(dataHome, "onedrive-go")
	require.NoError(t, os.MkdirAll(dataDir, 0o700))
	for _, id := range driveIDs {
		copyTokenFileForDrive(t, testDataDir, dataDir, id)
	}

	return map[string]string{"XDG_DATA_HOME": dataHome, "HOME": t.TempDir()}
}

// writeConfigFile writes content as a config file of its own.
func writeConfigFile(t *testing.T, content string) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	return path
}

// ---------------------------------------------------------------------------
// Polling helpers for daemon watch tests
// ---------------------------------------------------------------------------

// pollLocalFileContent polls until the file at path has the expected content.
func pollLocalFileContent(t *testing.T, path, expected string, timeout time.Duration) {
	t.Helper()

	deadline := time.Now().Add(timeout)

	for attempt := 0; ; attempt++ {
		data, err := os.ReadFile(path) //nolint:gosec // a file inside the test's own sync dir
		if err == nil && string(data) == expected {
			return
		}

		if time.Now().After(deadline) {
			var last string
			if err != nil {
				last = fmt.Sprintf("error: %v", err)
			} else {
				last = fmt.Sprintf("content: %q", string(data))
			}

			require.Failf(t, "pollLocalFileContent: timed out",
				"after %v waiting for %s to contain %q\nlast: %s",
				timeout, path, expected, last)
		}

		sleepForLiveTestPropagation(pollBackoff(attempt))
	}
}

// ---------------------------------------------------------------------------
// Config helpers for extended test scenarios
// ---------------------------------------------------------------------------

// writeSyncConfigWithOptions creates a TOML config like writeSyncConfig but
// appends extra TOML key-value pairs before the drive section. The extraTOML
// string contains global-level config keys (e.g., "transfer_workers = 2\n").
func writeSyncConfigWithOptions(t *testing.T, syncDir string, extraTOML string) (string, map[string]string) {
	t.Helper()

	env := isolatedClient(t, drive)

	cfgPath := writeConfigFile(t, extraTOML+"\n"+driveSection(drive, syncDir))

	return cfgPath, env
}

// ---------------------------------------------------------------------------
// Multi-drive helpers (used by orchestrator_e2e_test.go)
// ---------------------------------------------------------------------------

// writeMultiDriveConfig creates a TOML config file with both test drives,
// each pointing to its own sync directory. Both token files are copied to
// the per-test data directory. Returns config path and environment overrides.
func writeMultiDriveConfig(t *testing.T, syncDir1, syncDir2 string) (string, map[string]string) {
	t.Helper()
	require.NotEmpty(t, drive2, "drive2 must be set for multi-drive tests")

	env := isolatedClient(t, drive, drive2)

	cfgPath := writeConfigFile(t, driveSection(drive, syncDir1)+"\n"+driveSection(drive2, syncDir2))

	return cfgPath, env
}

// copyTokenFileForDrive copies the token file for a specific drive ID.
func copyTokenFileForDrive(t *testing.T, srcDir, dstDir, driveID string) {
	t.Helper()

	name := testutil.TokenFileName(driveID)
	srcPath := filepath.Join(srcDir, name)

	data, err := os.ReadFile(srcPath) //nolint:gosec // token file in the suite's isolated data dir
	require.NoError(t, err, "read the token file of "+driveID)

	//nolint:gosec // destination is the test's own per-test data dir
	require.NoError(t, os.WriteFile(filepath.Join(dstDir, name), data, 0o600), "copy the token file of "+driveID)

	// Copy the managed inventory catalog.
	testutil.CopyCatalogFile(srcDir, dstDir)
}

// cleanupRemoteFolderAttempts is how many times a teardown runs its delete
// before it logs the failure and gives up.
const cleanupRemoteFolderAttempts = 4

// cleanupRemoteFolderForDrive is like cleanupRemoteFolder but for a specific
// drive. Cleanup is best-effort: the suite preflight already scrubs old E2E
// artifacts, so teardown should not fail a passing test because Graph lies
// during a late cleanup read. A folder the CLI says is missing is already
// cleaned up.
func cleanupRemoteFolderForDrive(t *testing.T, driveID, folder string) {
	t.Helper()

	if err := removeRemoteFolder(t, "", nil, driveID, folder); err != nil {
		t.Logf("warning: %v", err)
	}
}

// removeRemoteFolder removes a folder and all that is in it from the drive, trying as often
// as a teardown does, and says why it could not. One that is not there is removed.
func removeRemoteFolder(t *testing.T, cfgPath string, env map[string]string, driveID, folder string) error {
	t.Helper()

	var last error
	for attempt := range cleanupRemoteFolderAttempts {
		stdout, stderr, err := runCLICore(t, cfgPath, env, driveID, "rm", "-r", "/"+folder)
		if err == nil || cliReportsRemoteItemMissing(stderr) {
			return nil
		}
		last = fmt.Errorf("remove folder %s: %w\nstdout: %s\nstderr: %s", folder, err, outputTail(stdout), outputTail(stderr))

		sleepForLiveTestPropagation(pollBackoff(attempt))
	}

	return last
}

func openDriveStateDBForSyncTest(t *testing.T, env map[string]string) *sql.DB {
	t.Helper()

	dataHome := env["XDG_DATA_HOME"]
	require.NotEmpty(t, dataHome)

	sanitizedDrive := strings.ReplaceAll(resolveDriveSelection(env, ""), ":", "_")
	dbPath := filepath.Join(dataHome, "onedrive-go", "state_"+sanitizedDrive+".db")
	if !assert.FileExists(t, dbPath) {
		t.FailNow()
	}

	db, err := sql.Open("sqlite", synctest.SQLiteFileURI(dbPath, nil))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Close()) })

	return db
}

func requireBaselinePathPresent(t *testing.T, env map[string]string, relPath string) {
	t.Helper()

	db := openDriveStateDBForSyncTest(t, env)

	var count int
	err := db.QueryRowContext(
		t.Context(),
		`SELECT COUNT(*) FROM baseline WHERE path = ?`,
		relPath,
	).Scan(&count)
	require.NoError(t, err)
	require.Equalf(t, 1, count, "expected baseline row for %s", relPath)
}
