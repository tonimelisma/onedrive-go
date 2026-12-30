package devtool

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.1.7, R-6.1.8
//
// The scenario and the engine's test agree on the phases, the variables and
// the printed line: a small tree goes through the real binary.
func TestBenchScaleScenario_MeasuresThroughTheEnginesTest(t *testing.T) {
	scenario := benchScaleScenario{phase: benchScalePhaseQuiet, files: 200}
	prepared, err := scenario.prepare(t.Context(), benchScenarioPrepareRequest{RepoRoot: repoRootForTest(t)})
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, prepared.cleanup()) })

	sample := prepared.run(t.Context(), preparedBenchSubject{}, benchSamplePhaseMeasured, 1)
	require.Equal(t, BenchSampleSuccess, sample.Status, sample.FailureExcerpt)
	assert.Positive(t, sample.ElapsedMicros)
	// The kernel shares a run this short out between the two by its ticks, so one alone can be 0.
	assert.Positive(t, sample.UserCPUMicros+sample.SystemCPUMicros)
	assert.Positive(t, sample.PeakRSSBytes)
	require.NotNil(t, sample.PerfSummary)
	assert.InDelta(t, 1, sample.PerfSummary["plan_run_count"], 0)
	assert.NotContains(t, sample.PerfSummary, "download_count")
}

// Validates: R-6.1.8
func TestBenchScaleRun_AnEngineThatDoesNotMeasureFailsTheSample(t *testing.T) {
	t.Parallel()

	run := &benchScaleRun{
		scenario: benchScaleScenario{phase: benchScalePhaseQuiet, files: 200},
		binary:   filepath.Join(t.TempDir(), "missing"), syncedDir: t.TempDir(),
	}
	sample := run.sample(t.Context(), preparedBenchSubject{}, benchSamplePhaseMeasured, 1)
	assert.Equal(t, BenchSampleSubjectFailed, sample.Status)
	assert.NotEmpty(t, sample.FailureExcerpt)

	_, err := parseBenchScaleResult([]byte("PASS\n"))
	require.ErrorContains(t, err, "printed no result")
	_, err = parseBenchScaleResult([]byte(benchScaleResultPrefix + "{\n"))
	require.ErrorContains(t, err, "decode the phase's result")
}

// A first sync's sample whose folder cannot be removed says so.
//
// Validates: R-6.1.8
func TestBenchScaleRun_ASampleFolderItCannotRemoveFailsTheSample(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("the superuser ignores folder modes")
	}

	workRoot := t.TempDir()
	t.Cleanup(func() {
		//nolint:gosec // directories need execute bits; 0700 restores the private test directory.
		assert.NoError(t, os.Chmod(workRoot, 0o700))
	})
	engine := filepath.Join(t.TempDir(), "engine")
	//nolint:gosec // the test runs this script.
	require.NoError(t, os.WriteFile(engine, []byte("#!/bin/sh\nchmod 500 ..\necho '"+benchScaleResultPrefix+
		`{"phase":"`+benchScalePhaseFirst+`","files":200}`+"'\n"), 0o700))
	run := &benchScaleRun{
		scenario: benchScaleScenario{phase: benchScalePhaseFirst, files: 200}, binary: engine, workRoot: workRoot,
	}

	sample := run.sample(t.Context(), preparedBenchSubject{}, benchSamplePhaseMeasured, 1)
	assert.Equal(t, BenchSampleFixtureFailed, sample.Status)
	assert.Contains(t, sample.FailureExcerpt, "remove all")
}
