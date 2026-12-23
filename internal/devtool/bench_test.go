package devtool

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.14
func TestRunBenchRequiresRepoRootAndScenario(t *testing.T) {
	t.Parallel()

	err := RunBench(t.Context(), BenchOptions{})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing repo root")

	err = RunBench(t.Context(), BenchOptions{RepoRoot: t.TempDir()})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing scenario")
}

// Validates: R-6.10.14
func TestBenchRegistriesAreSortedAndIncludeBuiltins(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{DefaultBenchSubjectID}, BenchSubjectIDs())
	assert.Equal(t, []string{
		"engine-first-sync-100k", "engine-first-sync-10k",
		"engine-idle-watch-100k", "engine-idle-watch-10k",
		"engine-quiet-sync-100k", "engine-quiet-sync-10k",
		startupEmptyConfigScenarioID,
		syncBidirectionalCatchup100MID,
	}, BenchScenarioIDs())
	assert.IsIncreasing(t, BenchScenarioIDs())
	for _, id := range BenchScenarioIDs() {
		def, lookupErr := lookupBenchScenarioDefinition(id)
		require.NoError(t, lookupErr)
		assert.Equal(t, id, def.Spec.ID)
	}

	subjectDef, err := lookupBenchSubjectDefinition(DefaultBenchSubjectID)
	require.NoError(t, err)
	subject := subjectDef.Spec
	assert.Equal(t, DefaultBenchSubjectID, subject.ID)
	assert.Equal(t, benchSubjectKindRepoCLI, subject.Kind)

	scenarioDef, err := lookupBenchScenarioDefinition(startupEmptyConfigScenarioID)
	require.NoError(t, err)
	scenario := scenarioDef.Spec
	assert.Equal(t, startupEmptyConfigScenarioID, scenario.ID)
	assert.Equal(t, startupEmptyConfigDefaultRuns, scenario.DefaultRuns)
	assert.Equal(t, startupEmptyConfigDefaultWarmups, scenario.DefaultWarmup)

	liveScenarioDef, err := lookupBenchScenarioDefinition(syncBidirectionalCatchup100MID)
	require.NoError(t, err)
	liveScenario := liveScenarioDef.Spec
	assert.Equal(t, syncBidirectionalCatchup100MID, liveScenario.ID)
	assert.Equal(t, syncBidirectionalCatchup100MRuns, liveScenario.DefaultRuns)
	assert.Equal(t, syncBidirectionalCatchup100MWarm, liveScenario.DefaultWarmup)
	assert.Equal(t, "live", liveScenario.Class)
	assert.Equal(t, "default-safe", liveScenario.ConfigProfile)
	assert.Positive(t, liveScenario.Denominators.FileCount)
	assert.Positive(t, liveScenario.Denominators.DirectoryCount)
	assert.Positive(t, liveScenario.Denominators.ChangedItemCount)
	assert.Positive(t, liveScenario.Denominators.ChangedByteCount)
	assert.Positive(t, liveScenario.Denominators.ExpectedTransfers)
	assert.Positive(t, liveScenario.Denominators.ExpectedDeletes)
	assert.Positive(t, liveScenario.Denominators.LocalChangedItemCount)
	assert.Positive(t, liveScenario.Denominators.RemoteChangedItemCount)
	assert.Positive(t, liveScenario.Denominators.ExpectedUploads)
	assert.Positive(t, liveScenario.Denominators.ExpectedDownloads)
	assert.Positive(t, liveScenario.Denominators.ExpectedLocalDeletes)
	assert.Positive(t, liveScenario.Denominators.ExpectedRemoteDeletes)
	assert.Zero(t, liveScenario.Denominators.ExpectedConflicts)
}

// Validates: R-6.10.14
func TestBenchDefinitionLookupsRejectUnknownIDs(t *testing.T) {
	t.Parallel()

	_, err := lookupBenchSubjectDefinition("unknown")
	require.Error(t, err)
	assert.Contains(t, err.Error(), DefaultBenchSubjectID)

	_, err = lookupBenchScenarioDefinition("unknown")
	require.Error(t, err)
	assert.Contains(t, err.Error(), startupEmptyConfigScenarioID)
	assert.Contains(t, err.Error(), syncBidirectionalCatchup100MID)
}

// Validates: R-6.10.14
func TestSummarizeBenchSamplesComputesExpectedStats(t *testing.T) {
	t.Parallel()

	summary := summarizeBenchSamples([]benchSample{
		{Phase: benchSamplePhaseWarmup, Status: BenchSampleSuccess},
		{Phase: benchSamplePhaseMeasured, Status: BenchSampleSuccess, ElapsedMicros: 10, PeakRSSBytes: 100, UserCPUMicros: 6, SystemCPUMicros: 2},
		{Phase: benchSamplePhaseMeasured, Status: BenchSampleSuccess, ElapsedMicros: 20, PeakRSSBytes: 300, UserCPUMicros: 8, SystemCPUMicros: 4},
		{Phase: benchSamplePhaseMeasured, Status: BenchSampleSuccess, ElapsedMicros: 30, PeakRSSBytes: 200, UserCPUMicros: 10, SystemCPUMicros: 6},
	})

	assert.Equal(t, BenchSampleSuccess, summary.Status)
	assert.Equal(t, 3, summary.SampleCount)
	assert.Equal(t, 3, summary.SuccessfulSampleCount)
	assert.Equal(t, 1, summary.WarmupCount)
	assert.EqualValues(t, 20, summary.ElapsedMicros.Mean)
	assert.EqualValues(t, 20, summary.ElapsedMicros.Median)
	assert.EqualValues(t, 10, summary.ElapsedMicros.Min)
	assert.EqualValues(t, 30, summary.ElapsedMicros.Max)
	assert.EqualValues(t, 200, summary.PeakRSSBytes.Median)
	assert.EqualValues(t, 300, summary.PeakRSSBytes.Max)
	assert.EqualValues(t, 8, summary.UserCPUMicros.Mean)
	assert.EqualValues(t, 4, summary.SystemCPUMicros.Mean)
}

// Validates: R-6.10.14
func TestWriteBenchResultJSONWritesExactPayload(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "nested", "bench-result.json")
	payload := []byte("{\"result_version\":1}\n")

	require.NoError(t, writeBenchResultJSON(path, payload))

	data, err := readFile(path)
	require.NoError(t, err)
	assert.Equal(t, payload, data)
}

// Validates: R-6.10.14
func TestBenchSampleFailureClassificationHelpers(t *testing.T) {
	t.Parallel()

	base := benchSample{Phase: benchSamplePhaseMeasured, Iteration: 1}

	fixture := benchFixtureFailureSample(base, assert.AnError)
	assert.Equal(t, BenchSampleFixtureFailed, fixture.Status)
	assert.Contains(t, fixture.FailureExcerpt, assert.AnError.Error())

	subject := benchSubjectFailureSample(base, assert.AnError, []byte(""), []byte("stderr failure"))
	assert.Equal(t, BenchSampleSubjectFailed, subject.Status)
	assert.Contains(t, subject.FailureExcerpt, "stderr failure")

	invalid := benchInvalidSample(base, assert.AnError)
	assert.Equal(t, BenchSampleInvalid, invalid.Status)

	aborted := benchAbortedSample(base, assert.AnError)
	assert.Equal(t, BenchSampleAborted, aborted.Status)
}

// Validates: R-6.10.14
//
// A fixture upload that fails wraps the end of put's output in its own error.
// Cut at the end again, the record lost why the one file failed (bench run
// 51452759910).
func TestFailureExcerptKeepsTheStepAndTheReasonOfALongError(t *testing.T) {
	t.Parallel()

	const (
		step   = "prepare the remote fixture: upload the golden fixture"
		reason = "Failed: documents/a.txt: uploading: why it failed"
	)
	waits := strings.Repeat("Warning: waiting before retrying\n", benchFailureExcerptLimit)
	excerpt := failureExcerpt(errors.New(step+": "+waits+reason), nil, nil)

	assert.True(t, strings.HasPrefix(excerpt, step), excerpt)
	assert.True(t, strings.HasSuffix(excerpt, reason), excerpt)
	assert.LessOrEqual(t, len(excerpt), benchFailureExcerptLimit)
}

// Validates: R-6.10.14
func TestFailureExcerptPrefersTailOfLongStructuredStreams(t *testing.T) {
	t.Parallel()

	startMarker := "start-of-stream-marker:"
	stderr := []byte(startMarker + strings.Repeat("prefix-", 96) + "terminal failure detail")

	excerpt := failureExcerpt(assert.AnError, nil, stderr)

	assert.Len(t, excerpt, benchFailureExcerptLimit)
	assert.True(t, strings.HasPrefix(excerpt, "..."))
	assert.Contains(t, excerpt, "terminal failure detail")
	assert.NotContains(t, excerpt, startMarker)
}

// Validates: R-6.10.14
func TestRunBenchStartupEmptyConfigSucceeds(t *testing.T) {
	var stdout bytes.Buffer

	err := RunBench(t.Context(), BenchOptions{
		RepoRoot: repoRootForTest(t),
		Scenario: startupEmptyConfigScenarioID,
		Runs:     1,
		Warmup:   0,
		JSON:     true,
		Stdout:   &stdout,
	})
	require.NoError(t, err)

	var result benchResult
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &result))
	assert.Equal(t, benchSchemaVersion, result.ResultVersion)
	assert.Equal(t, DefaultBenchSubjectID, result.Subject.ID)
	assert.Equal(t, startupEmptyConfigScenarioID, result.Scenario.ID)
	assert.Equal(t, 1, result.Summary.SampleCount)
	require.Len(t, result.Samples, 1)
	assert.Equal(t, BenchSampleSuccess, result.Samples[0].Status)
	require.NotNil(t, result.Samples[0].PerfSummary)
	assert.Zero(t, result.Scenario.Denominators.FileCount)
	assert.Zero(t, result.Scenario.Denominators.DirectoryCount)
	assert.Zero(t, result.Scenario.Denominators.ChangedItemCount)
	assert.Zero(t, result.Scenario.Denominators.ChangedByteCount)
	assert.Zero(t, result.Scenario.Denominators.ExpectedTransfers)
	assert.Zero(t, result.Scenario.Denominators.ExpectedDeletes)
	assert.Zero(t, result.Scenario.Denominators.ExpectedUploads)
	assert.Zero(t, result.Scenario.Denominators.ExpectedDownloads)
}

// Validates: R-6.10.2, R-6.10.14
//
// The benchmark built its subject with the host's Go, so on a host whose Go is
// newer than go.mod's pin it measured a binary that CI never builds. It builds
// with the pinned toolchain, like every command a verify profile starts.
func TestPrepareBenchSubject_BuildsWithThePinnedToolchain(t *testing.T) {
	// The test's own environment may carry the pin already; an empty value
	// counts as unset, so the pin has to come from the subject's go.mod.
	t.Setenv(goToolchainEnvVar, "")

	repoRoot := t.TempDir()
	require.NoError(t, writeFile(
		filepath.Join(repoRoot, goModFileName),
		[]byte("module example.com/bench\n\ngo 1.26.0\n\ntoolchain go1.26.7\n"),
	))
	runner := &fakeRunner{outputs: map[string][]byte{"git rev-parse HEAD": []byte("0123abcd\n")}}

	subject, err := prepareOnedriveGoBenchSubject(t.Context(), runner, repoRoot)
	require.NoError(t, err)
	t.Cleanup(func() {
		require.NoError(t, subject.cleanup())
	})

	require.Len(t, runner.combinedCommands, 1)
	build := runner.combinedCommands[0]
	assert.Equal(t, []string{"build", "-o", subject.metadata.ExecutablePath, "./"}, build.args)
	assert.Equal(t, "go1.26.7", envValue(build.env, goToolchainEnvVar))
}

// The benchmark decodes the client's counters into a type of its own, since
// devtool imports no product package. A counter it names otherwise reads as
// zero in every result: the log named them all differently for a while, and
// nothing failed.
//
// Validates: R-6.10.2
func TestBenchPerfSummary_NamesEachCounterAsTheClientDoes(t *testing.T) {
	t.Parallel()

	source, err := readFile(filepath.Join(repoRootForTest(t), "internal", "perf", "collector.go"))
	require.NoError(t, err)
	client := string(source)

	summary := reflect.TypeFor[benchPerfSummary]()
	for i := range summary.NumField() {
		field := summary.Field(i)
		assert.Regexp(t, `\b`+field.Name+`\s+\w+\s+`+regexp.QuoteMeta("`json:\""+field.Tag.Get("json")+"\"`"), client, field.Name)
	}
}

// Validates: R-6.10.2
func TestReadPerformanceSummary_ReadsTheRecordAmongOthers(t *testing.T) {
	t.Parallel()

	logPath := filepath.Join(t.TempDir(), "bench.log")
	require.NoError(t, os.WriteFile(logPath, []byte(
		`{"msg":"sync started"}`+"\nnot a record\n"+
			`{"msg":"performance summary","duration_ms":7,"result":"success","http_request_count":3,"download_bytes":25}`+"\n"), 0o600))

	summary, err := readPerformanceSummary(logPath)

	require.NoError(t, err)
	assert.Equal(t, &benchPerfSummary{DurationMS: 7, Result: "success", HTTPRequestCount: 3, DownloadBytes: 25}, summary)

	require.NoError(t, os.WriteFile(logPath, []byte(`{"msg":"sync started"}`+"\n"), 0o600))
	_, err = readPerformanceSummary(logPath)
	assert.ErrorContains(t, err, "the log file holds none")
}
