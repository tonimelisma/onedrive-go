package sync

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// The watch model: the engine model's batches synced by a running watch
// instead of one-shot passes. Each batch's random edits are made, a watch
// starts over them, and while it runs a second wave arrives (a new local file
// the watcher sees, and a write to a OneDrive file while actions are in
// flight). The batch ends when the watch alone has converged: the two trees
// equal and unchanged over modelWatchStableTicks. The watch then stops and
// the batch takes every check the one-shot model takes, the invariant library
// (assertSyncInvariants) with its cache-consistency check included.
//
// Every run goes through the chaos Graph layer under one seeded fault plan
// (watchFaultPlan): some batches begin in a storm that lasts a few poll
// intervals, and the watch must converge once it passes. Waits the engine
// arms on the model's clock between modelWatchCompressFrom and
// modelWatchCompressUpTo (the executor's retry backoff) end in their delay
// divided by modelWatchClockRate of real time, at least
// modelWatchCompressedWait, the clock moving to their due instant, so a
// batch's failures are retried as a long watch would retry them. The
// observers run on the wall clock: their delta retries and poll interval take
// real time, so a storm can end before a watch's bootstrap does
// (batchStorm), and the clock moves no further between two polls than a
// real watch's clock could. A poll is dated by the model's clock, like all that
// sync does.
//
// A watch is not replayed exactly: its interleavings follow real time. A
// failing seed still logs its replay line, and rerunning it reruns the same
// edits and the same fault plan.

const (
	modelWatchSeedCountEnv = "ONEDRIVE_GO_WATCH_SEEDS"
	modelWatchSeedStartEnv = "ONEDRIVE_GO_WATCH_SEED_START"
	// modelWatchDefaultSeeds is the plain run's seed count.
	modelWatchDefaultSeeds = 4
	modelWatchBatches      = 4
	// modelWatchPollInterval and modelWatchDebounce pace the watch.
	modelWatchPollInterval = 100 * time.Millisecond
	modelWatchDebounce     = 20 * time.Millisecond
	// modelWatchSettle is how often convergence is checked, and
	// modelWatchStableTicks how many checks in a row must find the same
	// converged trees: several poll intervals and debounce windows, so work
	// still queued has had its chance to show.
	modelWatchSettle      = 100 * time.Millisecond
	modelWatchStableTicks = 8
	// modelWatchCollisionTicks is how many unconverged checks pass before
	// the model's user renames what collides, as syncUntilQuiet's user does.
	modelWatchCollisionTicks = 20
	// modelWatchConvergeWithin bounds one batch's wait.
	modelWatchConvergeWithin = 90 * time.Second
	// modelWatchInFlightWait bounds the wait for the watch's first dispatch
	// before the second wave arrives.
	modelWatchInFlightWait = 2 * time.Second
	// The compressed waits: retry and observer backoff from one second to an
	// hour; the full remote refresh (a day) and the watch's own bounds stay
	// real.
	modelWatchCompressFrom   = time.Second
	modelWatchCompressUpTo   = 2 * time.Hour
	modelWatchCompressedWait = 20 * time.Millisecond
	// modelWatchClockRate is how much faster than real time a shortened wait
	// moves the clock: an hour a second, so a 30-second poll interval is at
	// most 30 hours, inside a create intent's 72.
	modelWatchClockRate = 3600
	// modelWatchStormOdds is the chance, one in it, that a batch begins in a
	// storm, and modelWatchMaxStormPolls the most poll intervals it lasts.
	modelWatchStormOdds     = 2
	modelWatchMaxStormPolls = 4
	modelWatchNewFilePrefix = "watch-"
)

// Validates: R-6.10.25
//
// The engine's waits run on the model's clock and its polls of OneDrive on the
// wall clock, at least MinPollInterval apart. Between two polls the clock may
// move no further than a create intent lives, or a create whose answer was
// lost is past its intent when the poll shows the empty item it made, and
// the model takes that item for someone else's (watch seed 3800012). Each
// shortened wait keeps the share of its delay that holds the clock to
// modelWatchClockRate, so a poll interval of real time moves it at most
// MinPollInterval*modelWatchClockRate.
func TestModelClock_APollIntervalNeverOutlastsACreateIntent(t *testing.T) {
	t.Parallel()

	clock := newModelClock(1)
	clock.compressed.Store(true)
	fastest := 0.0
	for delay := modelWatchCompressFrom; delay <= modelWatchCompressUpTo; delay += time.Second {
		fastest = max(fastest, float64(delay)/float64(clock.realDelay(delay)))
	}
	perPoll := time.Duration(fastest * float64(syncdomain.MinPollInterval))
	assert.Less(t, perPoll, syncdomain.PendingCreateIntentTTL/2,
		"one poll interval of real time moves the clock %s", perPoll)
}

// Validates: R-2.3.1, R-2.8.20
//
// The primary model test: watch mode converges on every seed, with the
// model's checks and every invariant holding after each batch. The nightly
// seeds profile searches new seeds of it every night;
// ONEDRIVE_GO_WATCH_SEEDS widens the search, from
// ONEDRIVE_GO_WATCH_SEED_START (or name one seed with
// ONEDRIVE_GO_MODEL_SEED).
func TestModel_WatchModeConverges(t *testing.T) {
	syncfixture.SkipInShort(t)
	t.Parallel()

	for _, seed := range watchModelSeeds(t) {
		t.Run("seed="+strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			syncfixture.LogSeedReplayOnFailure(t, modelSeedEnv, seed)
			runModelScenarioWith(t, seed, watchModelOptions())
		})
	}
}

// Validates: R-6.10.25
//
// A storm ends when it is due while the watch is still starting: its
// bootstrap answers the storm's faults on the wall clock, and gets its first
// page only once the storm is over.
func TestBatchStorm_EndsWhileTheWatchIsStillStarting(t *testing.T) {
	t.Parallel()

	chaos := newChaosGraph(1)
	chaos.startStep(true)
	weather := &batchStorm{chaos: chaos, on: true, ends: time.Now().Add(20 * time.Millisecond)}
	started := make(chan struct{})
	stop := make(chan struct{})
	defer close(stop)
	go func() {
		tick := time.NewTicker(time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
			}
			chaos.mu.Lock()
			storm := chaos.storm
			chaos.mu.Unlock()
			if !storm {
				close(started)
				return
			}
		}
	}()

	how, err := weather.awaitStart(started, nil, 5*time.Second)
	require.NoError(t, err)
	assert.Equal(t, watchStarted, how, "the watch starts once the storm has ended")
	assert.False(t, weather.on)
}

// Validates: R-6.10.25
//
// An edit of a watch run never deletes the last that a side has: those deletes
// would wait for a confirmation that a watch cannot give.
func TestModelRun_AWatchRunDeletesNotAllOfASide(t *testing.T) {
	t.Parallel()

	folder := syncfixture.ModelFolderSentinel
	for _, watch := range []bool{true, false} {
		run := &modelRun{t: t, rng: rand.New(rand.NewPCG(1, 1)), noWipe: watch} //nolint:gosec // deterministic test RNG
		picked := map[string]bool{}
		for range 100 {
			picked[run.pickDelete(map[string]string{"docs": folder, "docs/a.txt": "a"})] = true
		}
		assert.True(t, picked["docs/a.txt"])
		assert.Equal(t, !watch, picked["docs"])
		if watch {
			assert.Contains(t, []string{"docs", "b.txt"}, run.pickDelete(map[string]string{"docs": folder, "b.txt": "b"}))
		}
	}
}

// watchModelOptions are the options of every watch model run.
func watchModelOptions() modelOptions {
	batches := modelWatchBatches
	if syncfixture.RaceDetectorEnabled {
		batches = modelRaceBatches
	}

	return modelOptions{watch: true, chaos: true, batches: batches}
}

// watchModelSeedVars are the watch run's variables; its one named seed is
// the engine run's variable.
func watchModelSeedVars() syncfixture.SeedVars {
	return syncfixture.SeedVars{Single: modelSeedEnv, Count: modelWatchSeedCountEnv, Start: modelWatchSeedStartEnv}
}

// watchModelSeeds is the watch run's seeds: the ones the environment names,
// else the first modelWatchDefaultSeeds (one under -race).
func watchModelSeeds(t *testing.T) []uint64 {
	t.Helper()

	count := modelWatchDefaultSeeds
	if syncfixture.RaceDetectorEnabled {
		count = 1
	}

	return syncfixture.SeedsFromEnv(t, watchModelSeedVars(), count)
}

// watchFaultPlan is a watch run's seeded fault plan: for each batch, how long
// it begins in a storm of the chaos layer's faults, zero for a calm batch.
type watchFaultPlan struct {
	storms []time.Duration
}

func newWatchFaultPlan(seed uint64, batches int, chaos bool) watchFaultPlan {
	plan := watchFaultPlan{storms: make([]time.Duration, batches+1)}
	if !chaos {
		return plan
	}
	rng := rand.New(rand.NewPCG(seed^0x510e527fade682d1, seed)) //nolint:gosec // deterministic test RNG
	for batch := 1; batch <= batches; batch++ {
		if rng.IntN(modelWatchStormOdds) == 0 {
			plan.storms[batch] = time.Duration(1+rng.IntN(modelWatchMaxStormPolls)) * modelWatchPollInterval
		}
	}

	return plan
}

// storm is how long batch begins in a storm.
func (p watchFaultPlan) storm(batch int) time.Duration {
	if batch < 0 || batch >= len(p.storms) {
		return 0
	}

	return p.storms[batch]
}

// watchBatch makes one batch's edits and syncs them with a watch, returning
// every edit made, the second wave's and the chaos layer's other client's
// included.
func (r *modelRun) watchBatch(label string, storm time.Duration) []syncfixture.ModelEdit {
	edits := r.applyBatchEdits(label)
	if storm > 0 {
		r.logf("%s: the watch starts in a storm of %s", label, storm)
	}
	if r.chaos != nil {
		r.chaos.startStep(storm > 0)
	}

	localStarted := make(chan struct{}, 1)
	r.eng.listeners.DebugEvent = func(event syncdomain.EngineDebugEvent) {
		if event.Type == engineDebugEventObserverStarted && event.Observer == engineDebugObserverLocal {
			select {
			case localStarted <- struct{}{}:
			default:
			}
		}
	}
	defer func() { r.eng.listeners.DebugEvent = nil }()

	r.clock.compressed.Store(true)
	weather := &batchStorm{chaos: r.chaos, on: r.chaos != nil && storm > 0, ends: time.Now().Add(storm)}
	cancel, done := r.startWatch(label, weather, localStarted)

	r.awaitDispatch()
	edits = append(edits, r.inFlightEdits(label)...)
	if r.slow {
		edits = r.longFileEdits(label, edits)
	}
	edits = append(edits, r.awaitWatchConverged(label, weather, done)...)

	// The watch's own bounds run on real time while it stops.
	r.clock.compressed.Store(false)
	synctest.StopWatch(r.t, cancel, done)

	return append(edits, r.takeConcurrentEdits()...)
}

// batchStorm is one batch's storm: on from the batch's start until ends,
// when the first check that finds it due ends it (passing) and every call
// after is calm. It is read and ended on the test goroutine alone, also while
// the watch is still starting (awaitStart).
type batchStorm struct {
	chaos *chaosGraph
	on    bool
	ends  time.Time
}

// passing reports whether the storm is still on, ending it first when it is
// due. The check is the one place a storm ends.
func (s *batchStorm) passing() bool {
	if s.on && !time.Now().Before(s.ends) {
		s.chaos.startStep(false)
		s.on = false
	}

	return s.on
}

// watchStart is how the wait for a watch's start ended.
type watchStart int

const (
	watchStarted watchStart = iota
	watchReturned
	watchNeverStarted
)

// awaitStart waits, for at most within, until the watch's local observer
// starts or the watch returns, whose error it hands back, and ends the storm
// when it is due. The bootstrap lists OneDrive before the local observer
// starts and waits out each fault of a page on the wall clock, so a storm
// left on until the watch had started went on faulting every page of a storm
// planned for milliseconds, longer than the wait itself (watch seed 3850025).
func (s *batchStorm) awaitStart(started <-chan struct{}, done <-chan error, within time.Duration) (watchStart, error) {
	timeout := time.NewTimer(within)
	defer timeout.Stop()
	var due <-chan time.Time
	if s.on {
		ends := time.NewTimer(time.Until(s.ends))
		defer ends.Stop()
		due = ends.C
	}
	for {
		select {
		case <-started:
			return watchStarted, nil
		case err := <-done:
			return watchReturned, err
		case <-due:
			s.passing()
			due = nil
		case <-timeout.C:
			return watchNeverStarted, nil
		}
	}
}

// startWatch starts the batch's watch and waits for its local observer. A
// watch whose bootstrap the storm broke returns its error, and the control
// plane restarts a runner that exits with an error (sync-control-plane.md);
// the model restarts it the same way, at once, ending the storm first when
// it is due. A watch that returns before its observer starts in a calm batch,
// or returns nil, fails the batch, so the restarts end once the storm does.
func (r *modelRun) startWatch(
	label string, weather *batchStorm, localStarted <-chan struct{},
) (context.CancelFunc, <-chan error) {
	for {
		inStorm := weather.on
		cancel, done := runWatchInBackground(r.t, r.eng, syncdomain.SyncBidirectional,
			WatchOptions{PollInterval: modelWatchPollInterval, Debounce: modelWatchDebounce})
		how, err := weather.awaitStart(localStarted, done, synctest.EventWait)
		switch how {
		case watchStarted:
			return cancel, done
		case watchReturned:
			cancel()
			require.Error(r.t, err, "%s: the watch returned before its local observer started; %s", label, r.failureContext())
			require.True(r.t, inStorm, "%s: a calm watch returned before its local observer started: %v; %s", label, err, r.failureContext())
			r.logf("%s: the storm ended the watch's bootstrap (%v); restarting it", label, err)
			weather.passing()
		case watchNeverStarted:
			require.FailNow(r.t, "timed out waiting for "+label+": the watch's local observer to start")
		}
	}
}

// awaitDispatch waits for the watch's next dispatch, or modelWatchInFlightWait
// when it has nothing to do.
func (r *modelRun) awaitDispatch() {
	timer := time.NewTimer(modelWatchInFlightWait)
	defer timer.Stop()
	select {
	case <-r.dispatched:
	case <-timer.C:
	}
}

// inFlightEdits is the second wave, made while the watch runs: a new file at
// the top of the sync folder, a name nothing else uses, for the watcher to
// see, and a write to a OneDrive file, when one is still there, while the
// watch's actions are in flight.
func (r *modelRun) inFlightEdits(label string) []syncfixture.ModelEdit {
	var edits []syncfixture.ModelEdit

	content := r.nextContent(syncfixture.ModelLocalSide)
	r.newFiles++
	name := modelWatchNewFilePrefix + strconv.Itoa(r.newFiles) + ".txt"
	file, err := os.OpenFile(filepath.Join(r.syncRoot, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600) //nolint:gosec // test writes into its own temp tree
	require.NoError(r.t, err, "%s: creating %s while the watch runs", label, name)
	_, writeErr := file.WriteString(content)
	require.NoError(r.t, errors.Join(writeErr, file.Close()))
	r.logf("%s: local create %s while the watch runs", label, name)
	edits = append(edits, syncfixture.ModelEdit{Side: syncfixture.ModelLocalSide, Kind: syncfixture.ModelOpCreateFile, Path: name, Content: content})

	files := modelEntriesOf(r.remote.tree(), false)
	if len(files) == 0 {
		return edits
	}
	p := r.pick(files)
	remoteContent := r.nextContent(syncfixture.ModelRemoteSide)
	if r.remote.overwriteIfFile(r.t, p, remoteContent) {
		r.logf("%s: remote edit %s while the watch runs", label, p)
		edits = append(edits, syncfixture.ModelEdit{Side: syncfixture.ModelRemoteSide, Kind: syncfixture.ModelOpEditFile, Path: p, Content: remoteContent})
	}

	return edits
}

// overwriteIfFile writes content to the file at remotePath, in one step
// under the fake's lock, when a file is still there; the engine may have
// moved or removed it since the caller looked.
func (r *moveScenarioRemote) overwriteIfFile(t *testing.T, remotePath, content string) bool {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.itemAt(remotePath)
	if !ok || item.IsFolder {
		return false
	}
	r.setContent(t, item.ID, content)

	return true
}

// awaitWatchConverged waits until the watch alone has converged: both trees
// equal, and unchanged, over modelWatchStableTicks checks after the storm has
// ended. A user renames what collides once the watch has been stuck for
// modelWatchCollisionTicks checks; those renames are returned. A watch that
// returns while it is awaited fails the batch with its error.
func (r *modelRun) awaitWatchConverged(label string, weather *batchStorm, done <-chan error) []syncfixture.ModelEdit {
	deadline := time.NewTimer(modelWatchConvergeWithin)
	defer deadline.Stop()
	tick := time.NewTicker(modelWatchSettle)
	defer tick.Stop()

	var userEdits []syncfixture.ModelEdit
	stable, stuck := 0, 0
	last := ""
	for {
		select {
		case <-deadline.C:
			require.Failf(r.t, modelNotConvergedMessage, "%s: the watch did not converge within %s; %s\ntrees:%s\nstate:%s",
				label, modelWatchConvergeWithin, r.failureContext(), r.liveTreeDifferences(), syncStateDump(r.t, r.eng))
			return userEdits
		case err := <-done:
			require.FailNow(r.t, "the watch returned while it was converging", "%s: %v; %s", label, err, r.failureContext())
			return userEdits
		case <-tick.C:
		}
		if weather.passing() {
			continue
		}

		local, ok := r.liveLocalTree()
		remote := r.remote.tree()
		if !ok || fmt.Sprint(local) != fmt.Sprint(remote) {
			stable, last = 0, ""
			stuck++
			if stuck%modelWatchCollisionTicks == 0 {
				userEdits = append(userEdits, r.resolveNameCollisions()...)
			}
			continue
		}
		stuck = 0
		if snapshot := fmt.Sprint(local); snapshot != last {
			stable, last = 0, snapshot
		}
		stable++
		if stable >= modelWatchStableTicks {
			return userEdits
		}
	}
}

// liveTreeDifferences lists every path the two sides hold differently: what
// a watch that has nothing left to plan does not see.
func (r *modelRun) liveTreeDifferences() string {
	local, err := readModelLocalTree(r.syncRoot)
	if err != nil {
		return "\n  reading the sync folder: " + err.Error()
	}
	remote := r.remote.tree()
	var out strings.Builder
	for _, p := range slices.Sorted(maps.Keys(local)) {
		if content, ok := remote[p]; !ok || content != local[p] {
			fmt.Fprintf(&out, "\n  %s: here %q, OneDrive %q (held there: %t)", p, local[p], content, ok)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(remote)) {
		if _, ok := local[p]; !ok {
			fmt.Fprintf(&out, "\n  %s: only on OneDrive %q", p, remote[p])
		}
	}
	if out.Len() == 0 {
		return " the same now, not yet for long enough"
	}

	return out.String()
}

// liveLocalTree is localTree read while the watch may be changing the
// folder: an entry that goes away while it is read makes the reading not
// ok, for the next check to retry.
func (r *modelRun) liveLocalTree() (map[string]string, bool) {
	out, err := readModelLocalTree(r.syncRoot)

	return out, err == nil
}
