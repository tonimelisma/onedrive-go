package sync

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The engine scale scenarios of `devtool bench` (internal/devtool/bench_scale.go)
// each run one phase of TestScale_EnginePhase in a process of its own, so a
// phase's peak memory is that phase's alone, in the directory that holds or
// gets the synced tree. Without the variables the test runs the phases over a
// small tree.
const (
	scalePhaseEnv = "ONEDRIVE_GO_SCALE_PHASE"
	scaleFilesEnv = "ONEDRIVE_GO_SCALE_FILES"
	scaleIdleEnv  = "ONEDRIVE_GO_SCALE_IDLE"

	scalePhaseFirst = "first-sync"
	scalePhaseQuiet = "quiet-sync"
	scalePhaseIdle  = "idle-watch"
	scalePhaseOne   = "one-delete"

	// scaleResultPrefix starts the line the benchmark reads a phase from.
	scaleResultPrefix = "scale-result: "

	scaleFilesPerFolder = 100
	scaleDeltaPageItems = 200
)

// scalePhaseResult is one phase's measurement, printed as JSON.
type scalePhaseResult struct {
	Phase           string `json:"phase"`
	Files           int    `json:"files"`
	ElapsedMicros   int64  `json:"elapsed_micros"`
	UserCPUMicros   int64  `json:"user_cpu_micros"`
	SystemCPUMicros int64  `json:"system_cpu_micros"`
	// Perf is what the engine counted, which says where the time went.
	Perf perf.Snapshot `json:"perf"`
}

// scaleRemote is a OneDrive of files in folders of scaleFilesPerFolder that
// holds nothing in memory: every item follows from its number, so the peak
// memory of a phase is the engine's own.
type scaleRemote struct {
	driveID driveid.ID
	files   int
}

func (r *scaleRemote) folders() int {
	return (r.files + scaleFilesPerFolder - 1) / scaleFilesPerFolder
}

func (r *scaleRemote) content(file int) string {
	return fmt.Sprintf("the content of file %d\n", file)
}

// item is the drive's item number n in delta order: the root, the folders,
// then the files.
func (r *scaleRemote) item(n int) graph.Item {
	modified := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if n == 0 {
		return graph.Item{ID: syncdomain.StrRoot, IsRoot: true, IsFolder: true, DriveID: r.driveID}
	}
	if n <= r.folders() {
		return graph.Item{
			ID: fmt.Sprintf("folder-%d", n-1), Name: fmt.Sprintf("folder-%05d", n-1), ParentID: syncdomain.StrRoot,
			IsFolder: true, DriveID: r.driveID, ETag: fmt.Sprintf("folder-etag-%d", n), ModifiedAt: modified,
		}
	}
	file := n - 1 - r.folders()
	content := r.content(file)

	return graph.Item{
		ID: fmt.Sprintf("file-%d", file), Name: fmt.Sprintf("file-%07d.txt", file),
		ParentID: fmt.Sprintf("folder-%d", file/scaleFilesPerFolder), DriveID: r.driveID,
		Size: int64(len(content)), QuickXorHash: syncfixture.TestQuickXor(content),
		ETag: fmt.Sprintf("file-etag-%d", file), ModifiedAt: modified,
	}
}

func (r *scaleRemote) delta(_ context.Context, _ driveid.ID, token string) (*graph.DeltaPage, error) {
	const done = "scale-delta-done"
	if token == done {
		return &graph.DeltaPage{DeltaLink: done}, nil
	}
	start := 0
	if token != "" {
		var err error
		if start, err = strconv.Atoi(strings.TrimPrefix(token, "scale-delta-")); err != nil {
			return nil, fmt.Errorf("scale remote: delta token %q: %w", token, err)
		}
	}
	total := 1 + r.folders() + r.files
	end := min(start+scaleDeltaPageItems, total)
	page := &graph.DeltaPage{Items: make([]graph.Item, 0, end-start), Path: token}
	for n := start; n < end; n++ {
		page.Items = append(page.Items, r.item(n))
	}
	if end == total {
		page.DeltaLink = done
	} else {
		page.NextLink = fmt.Sprintf("scale-delta-%d", end)
		page.NextPath = page.NextLink
	}

	return page, nil
}

func (r *scaleRemote) client() *syncfixture.EngineMockClient {
	return &syncfixture.EngineMockClient{
		DeltaFn: r.delta,
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			kind, number, _ := strings.Cut(itemID, "-")
			n, err := strconv.Atoi(number)
			if err != nil {
				return nil, fmt.Errorf("scale remote: item %q: %w", itemID, graph.ErrNotFound)
			}
			n++
			if kind == "file" {
				n += r.folders()
			}
			item := r.item(n)

			return &item, nil
		},
		DeleteItemFn: func(context.Context, driveid.ID, string) error { return nil },
		DownloadFn: func(_ context.Context, _ driveid.ID, itemID string, w io.Writer) (int64, error) {
			file, err := strconv.Atoi(strings.TrimPrefix(itemID, "file-"))
			if err != nil {
				return 0, fmt.Errorf("scale remote: download of %q: %w", itemID, graph.ErrNotFound)
			}
			written, err := io.WriteString(w, r.content(file))

			return int64(written), err
		},
	}
}

// newScaleEngine opens the engine of dir as production runs it: it waits for
// the disk on every commit, checks no test invariant and logs nothing.
func newScaleEngine(t *testing.T, remote *scaleRemote, dir string) *testEngine {
	t.Helper()

	eng, _ := newTestEngineInDirWith(t, t.Context(), remote.client(), dir, func(inputs *engineInputs) {
		inputs.Logger = slog.New(slog.DiscardHandler)
		inputs.PerfCollector = perf.NewCollector(nil)
	})
	eng.hooks.assertInvariants = false

	return eng
}

// Validates: R-6.1.7
//
// A first sync brings down a whole drive and the next pass finds nothing to
// do, at whatever size the scale scenarios ask for.
func TestScale_EnginePhase(t *testing.T) {
	keepRealFsync(t)

	remote := &scaleRemote{driveID: driveid.New(syncfixture.EngineTestDriveID), files: 250}
	phase := os.Getenv(scalePhaseEnv)
	if phase == "" {
		dir := t.TempDir()
		// A phase is a subtest: its engine closes, and frees the sync folder,
		// before the next phase opens one.
		for _, each := range []string{scalePhaseFirst, scalePhaseQuiet} {
			t.Run(each, func(t *testing.T) { runScaleSyncPhase(t, remote, dir, each) })
		}

		return
	}

	files, err := strconv.Atoi(os.Getenv(scaleFilesEnv))
	require.NoError(t, err, scaleFilesEnv)
	remote.files = files
	dir, err := os.Getwd()
	require.NoError(t, err)

	switch phase {
	case scalePhaseOne:
		require.NoError(t, os.Remove(oneScaleFile(t, dir)))
		runScaleSyncPhase(t, remote, dir, phase)
	case scalePhaseFirst, scalePhaseQuiet:
		runScaleSyncPhase(t, remote, dir, phase)
	case scalePhaseIdle:
		idle, parseErr := time.ParseDuration(os.Getenv(scaleIdleEnv))
		require.NoError(t, parseErr, scaleIdleEnv)
		runScaleIdlePhase(t, remote, dir, idle)
	default:
		require.Failf(t, "unknown phase", "%s=%q", scalePhaseEnv, phase)
	}
}

func runScaleSyncPhase(t *testing.T, remote *scaleRemote, dir, phase string) {
	t.Helper()

	eng := newScaleEngine(t, remote, dir)
	started, cpu := time.Now(), processCPU(t)
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	result := scalePhaseSince(t, eng, started, cpu)
	require.NoError(t, err)

	wantDownloads, wantFolders := remote.files, remote.folders()
	if phase != scalePhaseFirst {
		wantDownloads, wantFolders = 0, 0
	}
	if phase == scalePhaseOne {
		assert.Equal(t, 1, report.RemoteDeletes)
	}
	assert.Equal(t, wantDownloads, report.Downloads)
	assert.Equal(t, wantFolders, report.FolderCreates)
	assert.Zero(t, report.Failed)
	assert.Zero(t, report.Uploads)
	result.Phase, result.Files = phase, remote.files
	printScaleResult(t, &result)
}

// oneScaleFile is a synced file of the drive in dir.
func oneScaleFile(t *testing.T, dir string) string {
	t.Helper()

	files, err := filepath.Glob(filepath.Join(dir, "sync", "folder-00000", "file-*.txt"))
	require.NoError(t, err)
	require.NotEmpty(t, files)

	return files[0]
}

// runScaleIdlePhase watches the synced tree with the production intervals and
// measures the processor time the watch uses over idle once it is ready.
func runScaleIdlePhase(t *testing.T, remote *scaleRemote, dir string, idle time.Duration) {
	t.Helper()

	eng := newScaleEngine(t, remote, dir)
	ready := make(chan struct{}, 1)
	eng.listeners.DebugEvent = func(event syncdomain.EngineDebugEvent) {
		if event.Type == engineDebugEventObserverStarted && event.Observer == engineDebugObserverLocal {
			select {
			case ready <- struct{}{}:
			default:
			}
		}
	}
	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, WatchOptions{})
	select {
	case <-ready:
	case err := <-done:
		require.NoError(t, err, "the watch ended before it was ready")
	}

	started, cpu := time.Now(), processCPU(t)
	measured := time.NewTimer(idle)
	defer measured.Stop()
	select {
	case <-measured.C:
	case err := <-done:
		require.NoError(t, err, "the watch ended while it was measured")
	}
	result := scalePhaseSince(t, eng, started, cpu)
	result.Phase, result.Files = scalePhaseIdle, remote.files
	printScaleResult(t, &result)
	cancel()
	require.NoError(t, <-done)
}

// scalePhaseSince measures from the time and the processor time a phase
// started at.
func scalePhaseSince(t *testing.T, eng *testEngine, started time.Time, cpu cpuTime) scalePhaseResult {
	t.Helper()

	elapsed, now := time.Since(started), processCPU(t)

	return scalePhaseResult{
		ElapsedMicros: elapsed.Microseconds(),
		UserCPUMicros: (now.user - cpu.user).Microseconds(), SystemCPUMicros: (now.system - cpu.system).Microseconds(),
		Perf: eng.perfCollector.Snapshot(),
	}
}

func printScaleResult(t *testing.T, result *scalePhaseResult) {
	t.Helper()

	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	fmt.Println(scaleResultPrefix + string(encoded))
}

// cpuTime is the processor time this process has used.
type cpuTime struct{ user, system time.Duration }

func processCPU(t *testing.T) cpuTime {
	t.Helper()

	var usage syscall.Rusage
	require.NoError(t, syscall.Getrusage(syscall.RUSAGE_SELF, &usage))

	return cpuTime{user: time.Duration(usage.Utime.Nano()), system: time.Duration(usage.Stime.Nano())}
}
