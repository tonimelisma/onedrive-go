package devtool

import (
	"bytes"
	"context"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const benchTestSyncCommand = "sync"

// Validates: R-6.10.14
func TestResetRemoteSlotForBaselineCopiesGoldenEverySample(t *testing.T) {
	t.Parallel()

	state := &benchBidirectionalScenarioState{
		fixture: benchBidirectionalFixturePlan{
			Manifest: benchBidirectionalFixtureManifest{
				GoldenRemoteScopePath: "/onedrive-go-e2e-bench/golden/test-fixture",
			},
		},
		fixtureSlot: "slot-00",
	}
	runtime := &benchBidirectionalRuntime{
		benchLiveCommandRuntime: benchLiveCommandRuntime{
			configPath: "config.toml", driveID: "personal:user-example-com",
		},
		remoteScopePath: "/onedrive-go-e2e-bench/work/test/slot-00",
	}

	calls := make([]string, 0, 8)
	subject := preparedBenchSubject{
		measure: func(_ context.Context, spec benchCommandSpec) (benchMeasuredProcess, error) {
			calls = append(calls, strings.Join(spec.Arg[4:], " "))
			return benchMeasuredProcess{}, nil
		},
	}

	require.NoError(t, state.resetRemoteSlotForBaseline(t.Context(), subject, runtime))
	require.NoError(t, state.resetRemoteSlotForBaseline(t.Context(), subject, runtime))

	assert.Equal(t, []string{
		"stat --json /onedrive-go-e2e-bench/golden/test-fixture",
		"rm -r /onedrive-go-e2e-bench/work/test/slot-00",
		"cp /onedrive-go-e2e-bench/golden/test-fixture /onedrive-go-e2e-bench/work/test/slot-00",
		"stat --json /onedrive-go-e2e-bench/work/test/slot-00",
		"stat --json /onedrive-go-e2e-bench/golden/test-fixture",
		"rm -r /onedrive-go-e2e-bench/work/test/slot-00",
		"cp /onedrive-go-e2e-bench/golden/test-fixture /onedrive-go-e2e-bench/work/test/slot-00",
		"stat --json /onedrive-go-e2e-bench/work/test/slot-00",
	}, calls)
}

// Validates: R-6.10.14
func TestLoadSyncBidirectionalCatchup100MFixturePlanIsDeterministicAndSized(t *testing.T) {
	t.Parallel()

	planA, err := loadSyncBidirectionalCatchup100MFixturePlan(benchDefaultFixtureSlot)
	require.NoError(t, err)

	planB, err := loadSyncBidirectionalCatchup100MFixturePlan(benchDefaultFixtureSlot)
	require.NoError(t, err)

	assert.Equal(t, planA, planB)
	assert.Equal(t, syncBidirectionalCatchup100MID, planA.Manifest.ScenarioID)
	assert.Equal(t, "sync-bidirectional-catchup-100m-v1", planA.Manifest.FixtureID)
	assert.Equal(t, "/onedrive-go-e2e-bench/work/sync-bidirectional-catchup-100m-v1/slot-00", planA.RemoteScopePath)
	assert.Equal(t, "onedrive-go-e2e-bench/work/sync-bidirectional-catchup-100m-v1/slot-00", planA.ScopeRootRelativePath)
	assert.Equal(t, 2668, planA.Denominators.FileCount)
	assert.Equal(t, 113, planA.Denominators.DirectoryCount)
	assert.Equal(t, int64(100<<20), sumBenchLiveFixtureBytes(planA.Files))
	assert.Len(t, planA.ExpectedFiles, 2668)
	assert.Equal(t, 192, planA.Denominators.ChangedItemCount)
	assert.Equal(t, 96, planA.Denominators.LocalChangedItemCount)
	assert.Equal(t, 96, planA.Denominators.RemoteChangedItemCount)
	assert.Equal(t, 80, planA.Denominators.ExpectedUploads)
	assert.Equal(t, 80, planA.Denominators.ExpectedDownloads)
	assert.Equal(t, 16, planA.Denominators.ExpectedLocalDeletes)
	assert.Equal(t, 16, planA.Denominators.ExpectedRemoteDeletes)
	assert.Zero(t, planA.Denominators.ExpectedConflicts)
}

// Validates: R-6.10.14
func TestSyncBidirectionalCatchupMutationSelectionIsDisjoint(t *testing.T) {
	t.Parallel()

	plan, err := loadSyncBidirectionalCatchup100MFixturePlan(benchDefaultFixtureSlot)
	require.NoError(t, err)

	assert.Len(t, plan.Mutations.Remote.Deletes, 16)
	assert.Len(t, plan.Mutations.Remote.Modifies, 64)
	assert.Len(t, plan.Mutations.Remote.Creates, 16)
	assert.Len(t, plan.Mutations.Local.Deletes, 16)
	assert.Len(t, plan.Mutations.Local.Modifies, 64)
	assert.Len(t, plan.Mutations.Local.Creates, 16)

	seen := map[string]string{}
	record := func(side string, entries []benchLiveMutationEntry) {
		for _, entry := range entries {
			if previous, ok := seen[entry.File.RelativePath]; ok {
				assert.Failf(t, "mutation overlap", "%s overlaps %s at %s", side, previous, entry.File.RelativePath)
			}
			seen[entry.File.RelativePath] = side
		}
	}
	record("remote delete", plan.Mutations.Remote.Deletes)
	record("remote modify", plan.Mutations.Remote.Modifies)
	record("local delete", plan.Mutations.Local.Deletes)
	record("local modify", plan.Mutations.Local.Modifies)

	assert.Equal(t, "assets/tier-00/set-00/assets-00003.bin", plan.Mutations.Remote.Deletes[0].File.RelativePath)
	assert.Equal(t, "assets/tier-00/set-00/assets-00005.bin", plan.Mutations.Remote.Modifies[0].File.RelativePath)
	assert.Equal(t, "assets/tier-00/set-00/assets-00007.bin", plan.Mutations.Local.Deletes[0].File.RelativePath)
	assert.Equal(t, "assets/tier-00/set-01/assets-00011.bin", plan.Mutations.Local.Modifies[0].File.RelativePath)
}

// Validates: R-6.10.14
func TestCreateBenchBidirectionalRuntimeWritesScopedIncludedDirs(t *testing.T) {
	t.Parallel()

	workRoot := t.TempDir()
	credentialDir := t.TempDir()
	require.NoError(t, writeFile(
		filepath.Join(credentialDir, "token_personal_user-example-com.json"),
		[]byte(`{"token":"x"}`),
	))

	runtime, err := createBenchBidirectionalRuntime(
		workRoot,
		credentialDir,
		"personal:user-example-com",
		"onedrive-go-e2e-bench/work/sync-bidirectional-catchup-100m-v1/slot-00",
		"/onedrive-go-e2e-bench/work/sync-bidirectional-catchup-100m-v1/slot-00",
	)
	require.NoError(t, err)

	configBody, err := readFile(runtime.configPath)
	require.NoError(t, err)
	assert.Contains(t, string(configBody), `["personal:user-example-com"]`)
	assert.Contains(t, string(configBody), `included_dirs = ["onedrive-go-e2e-bench/work/sync-bidirectional-catchup-100m-v1/slot-00"]`)
	dataDir := filepath.Join(benchRuntimeEnvValue(runtime.env, "XDG_DATA_HOME"), "onedrive-go")
	copiedToken, err := readFile(filepath.Join(dataDir, "token_personal_user-example-com.json"))
	require.NoError(t, err, "the sign-in file is copied into the runtime's data dir")
	assert.JSONEq(t, `{"token":"x"}`, string(copiedToken))
	assert.NoFileExists(t, filepath.Join(dataDir, benchCatalogFileName), "a bundle without a catalog copies none")

	// A bundle with the inventory catalog copies it beside the token, as the
	// live suites do.
	require.NoError(t, writeFile(filepath.Join(credentialDir, benchCatalogFileName), []byte(`{"schema_version":1}`)))
	withCatalog, err := createBenchBidirectionalRuntime(workRoot, credentialDir, "personal:user-example-com",
		"onedrive-go-e2e-bench/work/x/slot-00", "/onedrive-go-e2e-bench/work/x/slot-00")
	require.NoError(t, err)
	copiedCatalog, err := readFile(filepath.Join(benchRuntimeEnvValue(withCatalog.env, "XDG_DATA_HOME"), "onedrive-go", benchCatalogFileName))
	require.NoError(t, err)
	assert.JSONEq(t, `{"schema_version":1}`, string(copiedCatalog))
}

// Validates: R-6.10.14
//
// A live sample whose drive is not configured is a fixture failure, not a
// failure of the subject, and the scenario still cleans up after it.
func TestBidirectionalCatchupScenarioMissingPrerequisitesReturnsFixtureFailure(t *testing.T) {
	t.Setenv(benchPrimaryDriveEnvVar, "")
	t.Setenv("ONEDRIVE_ALLOWED_TEST_ACCOUNTS", "")
	t.Setenv("ONEDRIVE_TEST_DRIVE_2", "")

	scenario, err := lookupSyncBidirectionalCatchup100MScenario()
	require.NoError(t, err)

	prepared, err := prepareBenchScenario(t.Context(), &scenario, t.TempDir(), preparedBenchSubject{
		measure: func(context.Context, benchCommandSpec) (benchMeasuredProcess, error) {
			return benchMeasuredProcess{}, nil
		},
	}, "")
	require.NoError(t, err)

	sample := prepared.run(t.Context(), preparedBenchSubject{}, benchSamplePhaseMeasured, 1)
	assert.Equal(t, BenchSampleFixtureFailed, sample.Status)
	assert.Contains(t, sample.FailureExcerpt, benchPrimaryDriveEnvVar+" not set")

	var stderr bytes.Buffer
	warnBenchCleanup(&stderr, "scenario", prepared.cleanup)
	assert.Empty(t, stderr.String())
}

// Validates: R-6.10.14
func TestApplyBenchLocalMutationsProducesExpectedTree(t *testing.T) {
	t.Parallel()

	plan, err := loadSyncBidirectionalCatchup100MFixturePlan(benchDefaultFixtureSlot)
	require.NoError(t, err)

	scopeRoot := t.TempDir()
	require.NoError(t, materializeBenchLiveFixture(scopeRoot, plan.Files))

	require.NoError(t, applyBenchLocalMutations(scopeRoot, plan.Mutations.Local))

	expectedAfterLocal, expectedDirs := buildBenchBidirectionalExpectedTree(
		plan.Files,
		plan.Directories,
		&benchBidirectionalMutationPlan{Local: plan.Mutations.Local},
	)
	require.NoError(t, verifyBenchLiveFixture(scopeRoot, &benchLiveFixturePlan{
		Files:       expectedAfterLocal,
		Directories: expectedDirs,
	}))
}

// Validates: R-6.10.14
func TestWaitForBenchRemoteDeltaReadyReturnsOnceThePlanHoldsTheRemoteChanges(t *testing.T) {
	t.Parallel()

	expected := benchBidirectionalSideMutations{
		Deletes: []benchLiveMutationEntry{
			{File: benchLiveFileEntry{RelativePath: "docs/deleted.txt", SizeBytes: 1}},
		},
		Modifies: []benchLiveMutationEntry{
			{File: benchLiveFileEntry{RelativePath: "docs/modified.txt", SizeBytes: 1}},
		},
		Creates: []benchLiveFileEntry{
			{RelativePath: "remote-created/new.bin", SizeBytes: 1},
		},
	}

	subject := preparedBenchSubject{
		measure: func(context.Context, benchCommandSpec) (benchMeasuredProcess, error) {
			return benchMeasuredProcess{Stdout: []byte(benchDryRunRemoteDeltaReady)}, nil
		},
	}

	runtime := benchBidirectionalRuntime{}
	result, err := waitForBenchRemoteDeltaReady(t.Context(), subject, &runtime, expected)
	require.NoError(t, err)
	assert.Equal(t, 1, result.Attempts)
	assert.GreaterOrEqual(t, result.WaitMicros, int64(0))

	// A plan that is not ready yet is polled again after a wait on the
	// injected clock, and the wait it reports is that clock's.
	calls := 0
	clock := &recordedBenchClock{}
	pending := preparedBenchSubject{
		measure: func(context.Context, benchCommandSpec) (benchMeasuredProcess, error) {
			calls++
			if calls == 1 {
				return benchMeasuredProcess{}, nil
			}

			return benchMeasuredProcess{Stdout: []byte(benchDryRunRemoteDeltaReady)}, nil
		},
		retry: clock.clock(),
	}
	result, err = waitForBenchRemoteDeltaReady(t.Context(), pending, &runtime, expected)
	require.NoError(t, err)
	assert.Equal(t, 2, result.Attempts)
	assert.Equal(t, []time.Duration{benchPollBackoff(0)}, clock.waits)
	assert.Equal(t, benchPollBackoff(0).Microseconds(), result.WaitMicros)
}

// Validates: R-6.10.14
func TestRunBidirectionalSampleCommandOrderAndPerfSummary(t *testing.T) {
	state, fixture := newScriptedBidirectionalSampleState(t)
	subject, script := newScriptedBidirectionalSampleSubject(t, fixture)

	sample := state.runSample(t.Context(), subject, benchSamplePhaseMeasured, 1)
	assert.Equal(t, BenchSampleSuccess, sample.Status)
	require.NotNil(t, sample.PerfSummary)
	require.NotNil(t, sample.Setup)
	assert.EqualValues(t, 42, sample.PerfSummary.DurationMS)
	assert.Equal(t, 1, sample.Setup.DeltaProbeAttempts)
	assert.Contains(t, script.calls[0], "stat --json /onedrive-go-e2e-bench/golden/test-fixture")
	assert.Contains(t, script.calls[1], "rm -r /onedrive-go-e2e-bench/work/test/slot-00")
	assert.Contains(t, script.calls[2], "cp /onedrive-go-e2e-bench/golden/test-fixture /onedrive-go-e2e-bench/work/test/slot-00")
	assert.Contains(t, script.calls[5], "sync --dry-run")
	assert.Contains(t, script.calls[6], "sync]")
}

// Validates: R-6.10.14
//
// A measured sync that leaves the tree short of the expected merged fixture
// is an invalid sample. A readiness probe that had consumed the remote
// changes would leave the measured sync nothing to download, and this is how
// the sample says so.
func TestRunBidirectionalSampleIsInvalidWhenTheMeasuredSyncMissesTheRemoteChanges(t *testing.T) {
	state, fixture := newScriptedBidirectionalSampleState(t)
	subject, script := newScriptedBidirectionalSampleSubject(t, fixture)
	script.measuredSyncChangesNothing = true

	sample := state.runSample(t.Context(), subject, benchSamplePhaseMeasured, 1)
	assert.Equal(t, BenchSampleInvalid, sample.Status)
	assert.Contains(t, sample.FailureExcerpt, "docs/a.txt", "the remotely deleted file is still on disk")
	require.NotNil(t, sample.PerfSummary, "the run itself was measured")
}

// newScriptedBidirectionalSampleState is a bidirectional scenario over a
// four-file fixture with one delete, one modify and one create on each side,
// on a configured test drive whose sign-in file is a placeholder.
func newScriptedBidirectionalSampleState(t *testing.T) (*benchBidirectionalScenarioState, *benchBidirectionalFixturePlan) {
	t.Helper()

	workRoot := t.TempDir()
	credentialDir := filepath.Join(workRoot, ".testdata")
	require.NoError(t, mkdirAll(credentialDir))
	require.NoError(t, writeFile(
		filepath.Join(credentialDir, "token_personal_user-example-com.json"),
		[]byte(`{"token":"x"}`),
	))
	t.Setenv("ONEDRIVE_TEST_DRIVE", "personal:user-example-com")
	t.Setenv("ONEDRIVE_ALLOWED_TEST_ACCOUNTS", "personal:user-example-com")
	t.Setenv("ONEDRIVE_TEST_DRIVE_2", "")

	fixture := benchBidirectionalFixturePlan{
		Manifest: benchBidirectionalFixtureManifest{
			Version:               1,
			FixtureID:             "test-fixture",
			GoldenRemoteScopePath: "/onedrive-go-e2e-bench/golden/test-fixture",
		},
		RemoteScopePath:       "/onedrive-go-e2e-bench/work/test/slot-00",
		ScopeRootRelativePath: "onedrive-go-e2e-bench/work/test/slot-00",
		Files: []benchLiveFileEntry{
			{RelativePath: "docs/a.txt", SizeBytes: 64},
			{RelativePath: "docs/b.txt", SizeBytes: 64},
			{RelativePath: "docs/c.txt", SizeBytes: 64},
			{RelativePath: "docs/d.txt", SizeBytes: 64},
		},
		Directories: []string{"docs"},
		Mutations: benchBidirectionalMutationPlan{
			Remote: benchBidirectionalSideMutations{
				Deletes:  []benchLiveMutationEntry{{File: benchLiveFileEntry{RelativePath: "docs/a.txt", SizeBytes: 64}}},
				Modifies: []benchLiveMutationEntry{{File: benchLiveFileEntry{RelativePath: "docs/b.txt", SizeBytes: 64}, TruncateToBytes: 0}},
				Creates:  []benchLiveFileEntry{{RelativePath: "remote-created/r.bin", SizeBytes: 8}},
			},
			Local: benchBidirectionalSideMutations{
				Deletes:  []benchLiveMutationEntry{{File: benchLiveFileEntry{RelativePath: "docs/c.txt", SizeBytes: 64}}},
				Modifies: []benchLiveMutationEntry{{File: benchLiveFileEntry{RelativePath: "docs/d.txt", SizeBytes: 64}, TruncateToBytes: 0}},
				Creates:  []benchLiveFileEntry{{RelativePath: "local-created/l.bin", SizeBytes: 8}},
			},
		},
	}
	fixture.ExpectedFiles, fixture.ExpectedDirectories = buildBenchBidirectionalExpectedTree(
		fixture.Files,
		fixture.Directories,
		&fixture.Mutations,
	)

	state := &benchBidirectionalScenarioState{
		repoRoot:    workRoot,
		fixture:     fixture,
		workRoot:    t.TempDir(),
		fixtureSlot: "slot-00",
	}

	return state, &state.fixture
}

// scriptedBidirectionalSampleSubject answers the sample's commands. Its
// second sync, the measured one, leaves the expected merged tree and a
// performance summary, or only the summary when measuredSyncChangesNothing.
type scriptedBidirectionalSampleSubject struct {
	t                          *testing.T
	fixture                    *benchBidirectionalFixturePlan
	calls                      []string
	syncRuns                   int
	dryRuns                    int
	measuredSyncChangesNothing bool
}

func newScriptedBidirectionalSampleSubject(
	t *testing.T,
	fixture *benchBidirectionalFixturePlan,
) (preparedBenchSubject, *scriptedBidirectionalSampleSubject) {
	t.Helper()

	script := &scriptedBidirectionalSampleSubject{
		t:       t,
		fixture: fixture,
		calls:   make([]string, 0, 10),
	}

	return preparedBenchSubject{measure: script.measure}, script
}

func (s *scriptedBidirectionalSampleSubject) measure(
	_ context.Context,
	spec benchCommandSpec,
) (benchMeasuredProcess, error) {
	s.calls = append(s.calls, fmt.Sprint(spec.Arg))
	switch benchCommandName(spec) {
	case benchTestSyncCommand:
		return s.measureSync(spec)
	case "stat", "rm", "mkdir", benchTestPutCommand, "cp":
		return benchMeasuredProcess{}, nil
	default:
		return benchMeasuredProcess{}, nil
	}
}

func (s *scriptedBidirectionalSampleSubject) measureSync(spec benchCommandSpec) (benchMeasuredProcess, error) {
	if isBenchDryRunCommand(spec) {
		return s.measureDryRun(), nil
	}

	s.syncRuns++
	if s.syncRuns == 2 {
		scopeRoot := filepath.Join(spec.CWD, "sync-root", filepath.FromSlash(s.fixture.ScopeRootRelativePath))
		logPath := filepath.Join(spec.CWD, "bench.log")
		if !s.measuredSyncChangesNothing {
			require.NoError(s.t, removeAll(scopeRoot))
			require.NoError(s.t, materializeBenchLiveFixture(scopeRoot, s.fixture.ExpectedFiles))
		}
		require.NoError(s.t, writeBenchLivePerfLog(logPath, &benchPerfSummary{
			DurationMS:    42,
			Result:        "success",
			DownloadCount: 2,
			UploadCount:   2,
		}))
	}

	return benchMeasuredProcess{ElapsedMicros: 1234, PeakRSSBytes: 4096}, nil
}

func (s *scriptedBidirectionalSampleSubject) measureDryRun() benchMeasuredProcess {
	s.dryRuns++
	if s.dryRuns == 1 {
		return benchMeasuredProcess{Stdout: []byte("Dry run: nothing to do.\n")}
	}

	return benchMeasuredProcess{Stdout: []byte(benchDryRunRemoteDeltaReady)}
}

// benchDryRunRemoteDeltaReady is what a dry run prints once the remote
// mutations are visible: two downloads and one local delete.
const benchDryRunRemoteDeltaReady = "Checking (dry run) ~/OneDrive...\n" +
	"Would download docs/modified.txt\n" +
	"Would download remote-created/new.bin\n" +
	"Would delete locally docs/deleted.txt\n" +
	"Dry run, nothing was changed. Would download 2 files, delete 1 file locally.\n"

func benchCommandName(spec benchCommandSpec) string {
	if len(spec.Arg) < 5 {
		return ""
	}
	return spec.Arg[4]
}

func isBenchDryRunCommand(spec benchCommandSpec) bool {
	return len(spec.Arg) == 6 && spec.Arg[5] == "--dry-run"
}

// Validates: R-6.10.14, R-6.6.18
func TestParseBenchSyncPlanOutput_CountsOneWouldLinePerAction(t *testing.T) {
	t.Parallel()

	plan := parseBenchSyncPlanOutput([]byte(
		"Checking (dry run) ~/OneDrive with user@example.com...\n"+
			"Would download a.txt\n"+
			"Would download b.txt\n"+
			"Would delete locally c.txt\n"+
			"Would upload d.txt\n"+
			"Would create folder e\n"+
			"Would keep both versions of f.txt\n"+
			"Dry run, nothing was changed. Would download 2 files, delete 1 file locally, upload 1 file.\n",
	), []byte("Would delete on OneDrive g.txt\n"))
	assert.Equal(t, benchSyncPlanCounts{
		FolderCreates:  1,
		Downloads:      2,
		Uploads:        1,
		LocalDeletes:   1,
		RemoteDeletes:  1,
		ConflictCopies: 1,
	}, plan)
}
