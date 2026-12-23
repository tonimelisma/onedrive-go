package devtool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// The engine scale scenarios measure one phase of the sync engine over a tree
// of a given size, against a OneDrive that answers from memory at once: what
// they time is the client's own work, its disk and its store, never the
// network. The engine's own test runs the phase (TestScale_EnginePhase in
// internal/sync), since no command of the product can sync without OneDrive;
// each sample is a process of its own, so its peak memory is the phase's.
const (
	benchScalePhaseFirst = "first-sync"
	benchScalePhaseQuiet = "quiet-sync"
	benchScalePhaseIdle  = "idle-watch"

	benchScaleFilesPerFolder = 100
	benchScaleThousand       = 1000
	// benchScaleIdle holds one poll of OneDrive at the default interval of
	// five minutes.
	benchScaleIdle        = 6 * time.Minute
	benchScaleTestTimeout = 4 * time.Hour
	benchScaleRuns        = 3

	benchScaleResultPrefix = "scale-result: "
	benchScaleTestName     = "TestScale_EnginePhase"
)

// benchScaleScenario is one phase at one size.
type benchScaleScenario struct {
	phase string
	files int
}

func (s benchScaleScenario) id() string {
	return fmt.Sprintf("engine-%s-%dk", s.phase, s.files/benchScaleThousand)
}

// benchScaleScenarios lists every phase at each size.
func benchScaleScenarios() []benchScaleScenario {
	var scenarios []benchScaleScenario
	for _, phase := range []string{benchScalePhaseFirst, benchScalePhaseIdle, benchScalePhaseQuiet} {
		for _, files := range []int{100_000, 10_000} {
			scenarios = append(scenarios, benchScaleScenario{phase: phase, files: files})
		}
	}

	return scenarios
}

func benchScaleScenarioIDs() []string {
	scenarios := benchScaleScenarios()
	ids := make([]string, 0, len(scenarios))
	for _, scenario := range scenarios {
		ids = append(ids, scenario.id())
	}

	return ids
}

func lookupBenchScaleScenario(id string) (benchScenarioDefinition, bool) {
	for _, scenario := range benchScaleScenarios() {
		if scenario.id() != id {
			continue
		}
		denominators := BenchDenominator{
			FileCount: scenario.files, DirectoryCount: scenario.files / benchScaleFilesPerFolder,
		}
		if scenario.phase == benchScalePhaseFirst {
			denominators.ChangedItemCount = denominators.FileCount + denominators.DirectoryCount
			denominators.ExpectedTransfers = scenario.files
			denominators.ExpectedDownloads = scenario.files
		}

		return benchScenarioDefinition{
			Spec: BenchScenarioSpec{
				ID: id, Class: "controlled", ConfigProfile: "default-safe",
				DefaultRuns: benchScaleRuns, Denominators: denominators,
			},
			Prepare: scenario.prepare,
		}, true
	}

	return benchScenarioDefinition{}, false
}

// prepare builds the engine's test binary and, for a phase that starts from a
// synced tree, syncs one that every sample then uses.
//
//nolint:gocritic // the signature is every scenario's Prepare.
func (s benchScaleScenario) prepare(ctx context.Context, request benchScenarioPrepareRequest) (preparedBenchScenario, error) {
	toolchain, err := pinnedGoToolchain(request.RepoRoot)
	if err != nil {
		return preparedBenchScenario{}, err
	}
	workRoot, err := mkdirTemp(os.TempDir(), "onedrive-go-bench-scale-*")
	if err != nil {
		return preparedBenchScenario{}, fmt.Errorf("create work root: %w", err)
	}
	cleanup := func() error { return removeAll(workRoot) }
	run := &benchScaleRun{
		scenario: s, binary: filepath.Join(workRoot, "engine.test"),
		syncedDir: filepath.Join(workRoot, "synced"), workRoot: workRoot,
	}
	built, err := ExecRunner{}.CombinedOutput(ctx, request.RepoRoot, withPinnedToolchain(os.Environ(), toolchain),
		"go", "test", "-c", "-o", run.binary, "./internal/sync")
	if err != nil {
		return preparedBenchScenario{}, errors.Join(
			fmt.Errorf("build the engine's test binary: %w: %s", err, strings.TrimSpace(string(built))), cleanup())
	}
	if s.phase != benchScalePhaseFirst {
		if err := os.Mkdir(run.syncedDir, benchScaleDirPerm); err != nil {
			return preparedBenchScenario{}, errors.Join(fmt.Errorf("create synced tree: %w", err), cleanup())
		}
		if _, _, err := run.measurePhase(ctx, benchScalePhaseFirst, run.syncedDir); err != nil {
			return preparedBenchScenario{}, errors.Join(fmt.Errorf("sync the tree to measure: %w", err), cleanup())
		}
	}

	return preparedBenchScenario{
		run: run.sample, cleanup: cleanup,
		setup: &benchResultSetup{FixtureID: "engine-scale", FixtureVersion: 1},
	}, nil
}

const benchScaleDirPerm = 0o700

type benchScaleRun struct {
	scenario  benchScaleScenario
	binary    string
	workRoot  string
	syncedDir string
}

// benchScalePhaseResult is the line the engine's test prints.
type benchScalePhaseResult struct {
	Phase           string            `json:"phase"`
	Files           int               `json:"files"`
	ElapsedMicros   int64             `json:"elapsed_micros"`
	UserCPUMicros   int64             `json:"user_cpu_micros"`
	SystemCPUMicros int64             `json:"system_cpu_micros"`
	Perf            *benchPerfSummary `json:"perf"`
}

// sample measures one run of the phase. Time and processor time are the
// phase's own, without the opening of the engine; peak memory is the
// process's.
func (r *benchScaleRun) sample(
	ctx context.Context, _ preparedBenchSubject, phase benchSamplePhase, iteration int,
) (sample benchSample) {
	sample = benchSample{Iteration: iteration, Phase: phase, Status: BenchSampleSuccess}
	dir := r.syncedDir
	if r.scenario.phase == benchScalePhaseFirst {
		fresh, err := mkdirTemp(r.workRoot, "sample-*")
		if err != nil {
			return benchFixtureFailureSample(sample, err)
		}
		dir = fresh
		defer func() {
			if err := removeAll(fresh); err != nil && sample.Status == BenchSampleSuccess {
				sample = benchFixtureFailureSample(sample, err)
			}
		}()
	}
	result, process, err := r.measurePhase(ctx, r.scenario.phase, dir)
	sample = sampleWithMeasuredProcess(sample, process)
	if err != nil {
		if ctx.Err() != nil {
			return benchAbortedSample(sample, err)
		}
		return benchSubjectFailureSample(sample, err, process.Stdout, process.Stderr)
	}
	sample.ElapsedMicros = result.ElapsedMicros
	sample.UserCPUMicros = result.UserCPUMicros
	sample.SystemCPUMicros = result.SystemCPUMicros
	sample.PerfSummary = result.Perf

	return sample
}

func (r *benchScaleRun) measurePhase(
	ctx context.Context, phase, dir string,
) (benchScalePhaseResult, benchMeasuredProcess, error) {
	env := append(os.Environ(),
		"ONEDRIVE_GO_SCALE_PHASE="+phase,
		"ONEDRIVE_GO_SCALE_FILES="+strconv.Itoa(r.scenario.files),
		"ONEDRIVE_GO_SCALE_IDLE="+benchScaleIdle.String(),
	)
	process, err := runMeasuredCommand(ctx, r.binary, dir, env,
		"-test.count=1", "-test.timeout="+benchScaleTestTimeout.String(), "-test.run=^"+benchScaleTestName+"$")
	if err != nil {
		return benchScalePhaseResult{}, process, err
	}
	result, err := parseBenchScaleResult(process.Stdout)
	if err == nil && (result.Phase != phase || result.Files != r.scenario.files) {
		err = fmt.Errorf("the engine measured %s over %d files, not %s over %d",
			result.Phase, result.Files, phase, r.scenario.files)
	}

	return result, process, err
}

func parseBenchScaleResult(stdout []byte) (benchScalePhaseResult, error) {
	for line := range bytes.Lines(stdout) {
		encoded, found := bytes.CutPrefix(line, []byte(benchScaleResultPrefix))
		if !found {
			continue
		}
		var result benchScalePhaseResult
		if err := json.Unmarshal(encoded, &result); err != nil {
			return benchScalePhaseResult{}, fmt.Errorf("decode the phase's result: %w", err)
		}

		return result, nil
	}

	return benchScalePhaseResult{}, errors.New("the engine's test printed no result")
}
