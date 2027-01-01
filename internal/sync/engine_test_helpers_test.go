package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func newSingleOwnerEngine(t *testing.T) *testEngine {
	t.Helper()

	return newSingleOwnerEngineWith(t, nil)
}

// newSingleOwnerEngineWith is newSingleOwnerEngine with a last word on the
// engine's inputs.
func newSingleOwnerEngineWith(t *testing.T, configure func(*engineInputs)) *testEngine {
	t.Helper()

	mock := &syncfixture.EngineMockClient{}
	eng, _ := newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), configure)
	eng.hooks.clock = syncfixture.NewManualClock(time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC))
	setupWatchEngine(t, eng)

	return eng
}

// ---------------------------------------------------------------------------
// Composite mock implementing DeltaFetcher + ItemClient + Downloader + Uploader
//
// Engine requires all 4 interfaces (unlike Executor, which takes them
// individually), so a single mock is pragmatic here. Executor tests split
// mocks by interface because each test exercises only 1-2 interfaces.
// ---------------------------------------------------------------------------

// Compile-time interface satisfaction checks.
var (
	_ DeltaFetcher            = (*syncfixture.EngineMockClient)(nil)
	_ SocketIOEndpointFetcher = (*syncfixture.EngineMockClient)(nil)
	_ ItemClient              = (*syncfixture.EngineMockClient)(nil)
	_ FolderDeltaFetcher      = (*syncfixture.EngineMockClient)(nil)
	_ RecursiveLister         = (*syncfixture.EngineMockClient)(nil)
	_ PermissionChecker       = (*syncfixture.EngineMockClient)(nil)
	_ DriveVerifier           = (*syncfixture.EngineMockClient)(nil)
)

const (
	engineTestAccountID = "enginetestid"
	engineTestEmail     = "sync-user@example.com"
)

func testThrottleDriveID() driveid.ID {
	return driveid.New(syncfixture.EngineTestDriveID)
}

func testThrottleScope() syncdomain.ScopeKey {
	return syncdomain.SKThrottleDrive(testThrottleDriveID())
}

type testEngine struct {
	*Engine
	// runtime is the run a test drives by hand, nil when the engine runs itself.
	runtime *engineFlow
	flow    *engineFlow
	// crash receives the engine's executor and store crash points; nil on
	// an engine the test harness did not build.
	crash *crashSwitch
}

// crashSwitch is a test engine's crash hooks, fixed when the engine is built:
// it forwards the executor's and the store's crash points to the hook the
// test armed last, so a test arms a crash after the engine has synced.
type crashSwitch struct {
	exec  atomic.Pointer[func(point string) error]
	store atomic.Pointer[func(point string) error]
}

func (c *crashSwitch) execAt(point string) error {
	return reachArmedCrash(c.exec.Load(), point)
}

func (c *crashSwitch) storeAt(point string) error {
	return reachArmedCrash(c.store.Load(), point)
}

func reachArmedCrash(hook *func(point string) error, point string) error {
	if hook == nil {
		return nil
	}

	return (*hook)(point)
}

// armCrash makes hook the crash hook of both the executor and the store.
func (te *testEngine) armCrash(hook func(point string) error) {
	te.armExecCrash(hook)
	te.armStoreCrash(hook)
}

// armExecCrash makes hook the executor's crash hook.
func (te *testEngine) armExecCrash(hook func(point string) error) {
	te.crash.exec.Store(&hook)
}

// armStoreCrash makes hook the store's crash hook.
func (te *testEngine) armStoreCrash(hook func(point string) error) {
	te.crash.store.Store(&hook)
}

func newFlowBackedTestEngine(engine *Engine) *testEngine {
	flow := newEngineFlow(engine.flowInputs())

	return &testEngine{
		Engine: engine,
		flow:   flow,
	}
}

// newTestEngine creates an Engine backed by a temp dir with real SQLite
// and the given mock client. Returns the engine and sync root path.
func newTestEngine(t *testing.T, mock *syncfixture.EngineMockClient) (*testEngine, string) {
	t.Helper()

	return newTestEngineWithContext(t, t.Context(), mock)
}

// newTestEngineWithContext is like newTestEngine but lets callers thread a
// specific context through engine construction and cleanup-sensitive helpers.
func newTestEngineWithContext(t *testing.T, ctx context.Context, mock *syncfixture.EngineMockClient) (*testEngine, string) {
	t.Helper()

	return newTestEngineInDir(t, ctx, mock, t.TempDir())
}

// newTestEngineInDir builds a test engine on tmpDir's data, test.db and sync,
// creating whichever are missing: a fresh directory gives a fresh engine, one
// an earlier engine left behind reopens its state (crash recovery tests).
func newTestEngineInDir(t *testing.T, ctx context.Context, mock *syncfixture.EngineMockClient, tmpDir string) (*testEngine, string) {
	t.Helper()

	return newTestEngineInDirWith(t, ctx, mock, tmpDir, nil)
}

// newTestEngineOnFS builds a test engine whose sync tree runs through
// interpose: an emulated filesystem (internal/synctest).
func newTestEngineOnFS(
	t *testing.T, mock *syncfixture.EngineMockClient, interpose func(synctree.Handle) synctree.Handle,
) (*testEngine, string) {
	t.Helper()

	return newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), func(inputs *engineInputs) {
		inputs.hooks.interposeSyncTree = interpose
	})
}

// openTestEngine is newEngine with synctest.FailOnTwins beneath what the inputs interpose.
func openTestEngine(t *testing.T, ctx context.Context, inputs *engineInputs) (*Engine, error) {
	t.Helper()

	checked, over := *inputs, inputs.hooks.interposeSyncTree
	checked.hooks.interposeSyncTree = synctest.FailOnTwins(t)
	if over != nil {
		beneath := checked.hooks.interposeSyncTree
		checked.hooks.interposeSyncTree = func(h synctree.Handle) synctree.Handle { return over(beneath(h)) }
	}

	return newEngine(ctx, &checked)
}

// newTestEngineInDirWith is newTestEngineInDir with a last word on the
// engine's inputs.
func newTestEngineInDirWith(
	t *testing.T, ctx context.Context, mock *syncfixture.EngineMockClient, tmpDir string, configure func(*engineInputs),
) (*testEngine, string) {
	t.Helper()

	inputs := newTestEngineInputs(t, mock, tmpDir)
	crash := &crashSwitch{}
	inputs.hooks.exec.CrashAt = crash.execAt
	inputs.hooks.store.CrashAt = crash.storeAt
	if configure != nil {
		configure(inputs)
	}
	skipOffTheScenarioVolume(t)

	held := &goneIsNowhere{ItemClient: inputs.Items, t: t}
	inputs.Items = held
	eng, err := openTestEngine(t, ctx, inputs)
	require.NoError(t, err, "NewEngine")
	held.eng = eng
	eng.hooks.assertInvariants = true
	applyRegisteredDispatchOrder(t, eng)
	flow := newEngineFlow(eng.flowInputs())
	testEng := &testEngine{
		Engine: eng,
		flow:   flow,
		crash:  crash,
	}
	seedTestEngineAccount(t, ctx, inputs.DataDir, inputs.AccountCanonicalID)

	t.Cleanup(func() {
		assert.NoError(t, testEng.Close(context.WithoutCancel(ctx)), "Engine.Close")
	})

	return testEng, inputs.SyncRoot
}

// testEngineAccountCanonicalID is the personal account a test engine syncs
// with, whose address is engineTestEmail.
func testEngineAccountCanonicalID() driveid.CanonicalID {
	return synctest.CanonicalID(driveid.DriveTypePersonal + ":" + engineTestAccountID)
}

// seedTestEngineAccount records the test engine's account in the catalog of
// dataDir, without a sign-in requirement; an engine with no account records
// none.
func seedTestEngineAccount(t *testing.T, ctx context.Context, dataDir string, account driveid.CanonicalID) {
	t.Helper()

	if account.IsZero() {
		return
	}
	require.NoError(t, config.UpdateCatalogForDataDir(ctx, dataDir, func(catalog *config.Catalog) error {
		record := config.CatalogAccount{
			CanonicalID: account.String(),
			Email:       engineTestEmail,
		}
		catalog.UpsertAccount(&record)
		return nil
	}))
}

// newTestEngineWithLogger is like newTestEngine but accepts a custom logger
// for tests that need to capture or filter log output.
func newTestEngineWithLogger(t *testing.T, mock *syncfixture.EngineMockClient, logger *slog.Logger) (*testEngine, string) {
	t.Helper()

	return newTestEngineWithLoggerContext(t, t.Context(), mock, logger)
}

// newTestEngineWithLoggerContext is like newTestEngineWithContext but accepts a
// custom logger for tests that need to capture or filter log output.
func newTestEngineWithLoggerContext(t *testing.T, ctx context.Context, mock *syncfixture.EngineMockClient, logger *slog.Logger) (*testEngine, string) {
	t.Helper()

	return newTestEngineInDirWith(t, ctx, mock, t.TempDir(), func(inputs *engineInputs) {
		inputs.Logger = logger
	})
}

func newDownloadDeltaMock(driveID driveid.ID, item *graph.Item, token string, content []byte) *syncfixture.EngineMockClient {
	return &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			return syncfixture.DeltaPageWithItems([]graph.Item{
				{ID: "root", IsRoot: true, DriveID: driveID},
				*item,
			}, token), nil
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write(content)
			return int64(n), err
		},
	}
}

// setupWatchEngine gives eng a new run whose loop the test drives, and returns the channel its
// steps are dispatched on.
func setupWatchEngine(t *testing.T, eng *testEngine) <-chan *syncexec.StepWork {
	t.Helper()

	rt := newEngineFlow(eng.flowInputs())
	rt.dispatchCh = make(chan *syncexec.StepWork, 1024)
	rt.sched.ResetWindows()
	eng.runtime = rt
	eng.flow = rt

	return rt.dispatchCh
}

// newTestWatchState initializes watch state on an engine for testing.
// Creates the timers' channels and scope detection state — the
// minimum set needed for watch-mode tests.
func newTestWatchState(t *testing.T, eng *testEngine) {
	t.Helper()

	_ = setupWatchEngine(t, eng)
}

// seedBlockScopeRowForTest writes only key's block_scopes row, which work
// recorded blocked under key references (the database refuses the blocked
// row without it); the run's scope ledger is left alone.
func seedBlockScopeRowForTest(t *testing.T, eng *testEngine, key syncdomain.ScopeKey) {
	t.Helper()

	require.NoError(t, eng.store.UpsertBlockScopeForTest(t.Context(), &syncdomain.BlockScope{
		Key:           key,
		TrialInterval: time.Minute,
		NextTrialAt:   eng.nowFunc().Add(time.Minute),
	}))
}

// activateScopeForTest does what a failure that activates sr's scope does: it
// holds work's step under the scope, closes the scope and saves both.
func activateScopeForTest(t *testing.T, flow *engineFlow, work syncstore.RetryWork, sr syncdomain.ScopeUpdateResult) {
	t.Helper()

	step := &syncexec.StepWork{
		Step: syncdecide.Step{Item: work.Item, Side: work.Side, Kind: work.Kind}, Path: work.Path, OldPath: work.OldPath,
	}
	flow.sched.Hold(step, syncsched.HeldScope, sr.ScopeKey, time.Time{})
	flow.closeScope(&sr)
	require.NoError(t, flow.saveScopes(t.Context()))
}

// installSavedStateForTest gives flow what the store has of the retry state, as
// the start of a plan does.
func installSavedStateForTest(t *testing.T, flow *engineFlow) {
	t.Helper()

	var runtime runtimePlan
	require.NoError(t, flow.loadRuntimeState(t.Context(), &runtime))
	flow.initializeRuntimeState(&runtime)
}

// applyCompletionForTest applies a completion and saves the scopes as the
// completion stage does, without letting anything that waits go on.
func (flow *engineFlow) applyCompletionForTest(
	ctx context.Context, decision *syncdomain.ResultDecision, r *syncexec.Completion,
) ([]*syncexec.StepWork, error) {
	released, err := flow.applyCompletion(ctx, decision, r)
	if err != nil {
		return released, err
	}

	return released, flow.saveScopes(ctx)
}

// seedWaitingForTest records in the store and in flow that work waits for scope,
// whose block scope exists already.
func seedWaitingForTest(t *testing.T, eng *testEngine, work syncstore.RetryWork, scope syncdomain.ScopeKey) {
	t.Helper()

	require.NoError(t, eng.store.SaveWaitingWorkForTest(t.Context(), work, scope))
	testEngineFlow(t, eng).sched.RestoreWaiting([]syncsched.Waiting{
		{Task: work.Task, Path: work.Path, OldPath: work.OldPath, ScopeKey: scope},
	})
}

// waitingForTest is what the store says waits for each scope, by path.
func waitingForTest(t *testing.T, eng *testEngine) map[string]syncdomain.ScopeKey {
	t.Helper()

	waiting, err := eng.store.ListWaitingWork(context.WithoutCancel(t.Context()))
	require.NoError(t, err)
	byPath := make(map[string]syncdomain.ScopeKey, len(waiting))
	for _, work := range waiting {
		byPath[work.Path] = work.ScopeKey
	}

	return byPath
}

func setTestBlockScope(t *testing.T, eng *testEngine, block *syncdomain.BlockScope) {
	t.Helper()

	require.NotNil(t, block)

	if block.TrialInterval <= 0 {
		block.TrialInterval = time.Minute
	}
	if block.NextTrialAt.IsZero() {
		block.NextTrialAt = eng.nowFunc().Add(block.TrialInterval)
	}
	require.NoError(t, eng.store.UpsertBlockScopeForTest(context.Background(), block))
	if eng.runtime != nil {
		active := syncdomain.ActiveScopeFromBlockScopeRow(block)
		eng.runtime.sched.PutScope(&active)
		eng.runtime.savedScopes = append(eng.runtime.savedScopes, *block)
	}
}

func testEngineFlow(t *testing.T, eng *testEngine) *engineFlow {
	t.Helper()

	require.NotNil(t, eng.flow, "engine flow must be initialized for this test")

	return eng.flow
}

func attachDebugEventRecorder(eng *testEngine) *syncfixture.DebugEventRecorder {
	return attachDebugEventRecorderWithHook(eng, nil)
}

func attachDebugEventRecorderWithHook(
	eng *testEngine,
	hook func(syncdomain.EngineDebugEvent),
) *syncfixture.DebugEventRecorder {
	recorder := syncfixture.NewDebugEventRecorder()
	eng.listeners.DebugEvent = func(event syncdomain.EngineDebugEvent) {
		recorder.Record(event)
		if hook != nil {
			hook(event)
		}
	}
	return recorder
}

// installManualClock swaps the engine's clock and refreshes any runtime already
// built from it.
//
// runtimeDeps snapshots the clock when a run starts, which is the right rule
// for production -- a run's capabilities do not change underneath it -- so a
// test that swaps the clock after building the runtime has to say so rather
// than relying on the runtime re-reading the engine.
func installManualClock(eng *Engine, clock *syncfixture.ManualClock) {
	eng.hooks.clock = clock
}

// errManualClockSkipsScopeWait is what the manual-clock harness answers a
// one-shot scope wait with: no wait, no extra pass.
var errManualClockSkipsScopeWait = errors.New("manual clock: scope wait skipped")

// installManualClockForTestEngine is the testEngine-aware form: it also
// refreshes the deps of the runtime and flow the harness already built.
func installManualClockForTestEngine(eng *testEngine, clock *syncfixture.ManualClock) {
	installManualClock(eng.Engine, clock)
	// A one-shot scope wait is wall-clock time; on a manual clock it would
	// pass without making the trial due. A test that wants the wait sets a
	// waitFn of its own that advances its clock.
	if eng.hooks.wait == nil {
		eng.hooks.wait = func(context.Context, time.Duration) error {
			return errManualClockSkipsScopeWait
		}
	}

	if eng.flow != nil {
		eng.flow.deps = newRuntimeDeps(eng.Engine, &eng.hooks)
	}
}

// startFullCheckForTest starts eng's watch of OneDrive while a full check is due. The
// watch ends with ctx, and says so on the second channel.
func startFullCheckForTest(
	t *testing.T, eng *testEngine, ctx context.Context,
) (<-chan syncobserve.RemoteObservationBatch, <-chan error) {
	t.Helper()

	syncstoretest.SaveNextFullCheckForTest(t, eng.store, eng.nowFunc().Add(-time.Minute)) //nolint:contextcheck // it saves in the test's own context
	batches, errs := make(chan syncobserve.RemoteObservationBatch), make(chan error, 1)
	testEngineFlow(t, eng).startPrimaryRootWatch(ctx, batches, errs, time.Hour)

	return batches, errs
}

// runFullCheckForTest has eng's watch make the full check that is due, and applies it
// as the loop does.
func runFullCheckForTest(t *testing.T, eng *testEngine, ctx context.Context) {
	t.Helper()

	watchCtx, stop := context.WithCancel(ctx)
	defer stop()
	batches, errs := startFullCheckForTest(t, eng, watchCtx)
	batch := synctest.ReceiveWithin(t, batches, "the full check's listing")
	require.NotEqual(t, syncdomain.ExtentChanges, batch.Covers)
	require.NoError(t, testEngineFlow(t, eng).applyPoll(ctx, &batch))
	synctest.StopWatch(t, stop, errs)
}

func isTestBlockScopeed(eng *testEngine, key syncdomain.ScopeKey) bool {
	if eng.runtime != nil {
		if eng.runtime.sched.HasScope(key) {
			return true
		}
	}

	blocks, err := eng.store.ListBlockScopes(context.Background())
	if err != nil {
		panic(fmt.Sprintf("ListBlockScopes: %v", err))
	}
	for i := range blocks {
		if blocks[i].Key == key {
			return true
		}
	}
	return false
}

func getTestBlockScope(eng *testEngine, key syncdomain.ScopeKey) (syncdomain.BlockScope, bool) {
	if eng.runtime != nil {
		if block, ok := eng.runtime.sched.Scope(key); ok {
			return blockScopeRowFromActiveScope(&block), true
		}
	}

	blocks, err := eng.store.ListBlockScopes(context.Background())
	if err != nil {
		panic(fmt.Sprintf("ListBlockScopes: %v", err))
	}
	for i := range blocks {
		if blocks[i].Key == key {
			return *blocks[i], true
		}
	}
	return syncdomain.BlockScope{}, false
}

// seededItem is an item both sides hold, for seedSyncedState.
type seededItem struct {
	Path, ItemID, ETag    string
	ItemType              syncdomain.ItemType
	LocalHash, RemoteHash string

	LocalSize, RemoteSize           int64
	LocalSizeKnown, RemoteSizeKnown bool
	LocalMtime, RemoteMtime         int64

	LocalCtime, LocalBirthTime int64
	LocalDevice, LocalInode    uint64
	LocalHasIdentity           bool
}

// seedSyncedState records items as synced (syncstoretest.SeedSynced), with an
// optional delta token.
func seedSyncedState(t *testing.T, mgr *syncstore.SyncStore, ctx context.Context, items []seededItem, deltaToken string) {
	t.Helper()

	for i := range items {
		o := &items[i]
		syncstoretest.SeedSynced(t, mgr, syncstoretest.Synced{ //nolint:contextcheck // it seeds in the test's own context
			Path: o.Path, Type: o.ItemType,
			Here: syncdecide.Facts{
				Hash: o.LocalHash, Size: o.LocalSize, SizeUnknown: !o.LocalSizeKnown, ModTime: o.LocalMtime, ChangeTime: o.LocalCtime,
				HasIdentity: o.LocalHasIdentity,
				Identity:    synctree.FileIdentity{Device: o.LocalDevice, Inode: o.LocalInode, BirthTime: o.LocalBirthTime},
			},
			OneDrive: syncdecide.Facts{
				ID: o.ItemID, ETag: o.ETag, Hash: o.RemoteHash, Size: o.RemoteSize, SizeUnknown: !o.RemoteSizeKnown, ModTime: o.RemoteMtime,
			},
		})
	}

	if deltaToken != "" {
		require.NoError(t, syncstoretest.CommitObservation(ctx, mgr, nil, deltaToken, driveid.New(syncfixture.EngineTestDriveID)), "seed CommitObservationCursor")
	}
}

// observeEngineClock wraps the engine's current clock so callers can attach
// hooks, returning the wrapper for further configuration.
func observeEngineClock(eng *Engine) *syncfixture.ObservingClock {
	if existing, ok := eng.runClock().(*syncfixture.ObservingClock); ok {
		return existing
	}

	wrapped := &syncfixture.ObservingClock{SyncClock: eng.runClock()}
	eng.hooks.clock = wrapped

	return wrapped
}

// newTestEngineInputs is the engine inputs of a test engine on tmpDir's data,
// test.db and sync, creating whichever are missing, with every hook at its
// production zero value.
func newTestEngineInputs(t *testing.T, mock *syncfixture.EngineMockClient, tmpDir string) *engineInputs {
	t.Helper()

	dataDir := filepath.Join(tmpDir, "data")
	dbPath := filepath.Join(tmpDir, "test.db")
	syncRoot := filepath.Join(tmpDir, "sync")

	require.NoError(t, os.MkdirAll(syncRoot, 0o750), "creating sync root")
	require.NoError(t, os.MkdirAll(dataDir, 0o750), "creating test data dir")

	logger := syncfixture.TestLogger(t)
	driveID := driveid.New(syncfixture.EngineTestDriveID)
	accountEmail := engineTestEmail
	accountCID := testEngineAccountCanonicalID()

	inputs := &engineInputs{
		DBPath:             dbPath,
		SyncRoot:           syncRoot,
		DataDir:            dataDir,
		DriveID:            driveID,
		AccountEmail:       accountEmail,
		AccountCanonicalID: accountCID,
		Fetcher:            mock,
		SocketIOFetcher:    mock,
		Items:              mock,
		Downloads:          mock,
		Uploads:            mock,
		FolderDelta:        mock,
		RecursiveLister:    mock,
		PermChecker:        mock,
		Logger:             logger,
	}
	// A test's store skips the waits for the disk unless the test proves
	// durability on the production setting (keepRealFsync).
	inputs.hooks.store = syncstoretest.WithRawDB(t, syncstore.Hooks{SkipFsync: !usesRealFsync(t)})
	return inputs
}

// refreshTestFlowInputs gives the test engine's flow the
// engine's configuration, capabilities and hooks as they are now, for a test
// that changed them on the engine after the flow was built: a run takes its
// copy when it starts, so a live flow would not see the change.
func refreshTestFlowInputs(eng *testEngine) {
	if eng.flow == nil {
		return
	}
	// A flow holds its collaborators by name, each built from the engine's
	// configuration, so a test that changed the engine rebuilds them too.
	flow, in := eng.flow, eng.flowInputs()
	flow.cfg, flow.deps, flow.hooks = in.cfg, in.deps, in.hooks
	flow.roots, flow.remote, flow.local, flow.shortcuts = in.roots, in.remote, in.local, in.shortcuts
}

// withTestShortcutNamespace gives a test engine the test shortcut namespace,
// so it protects the shortcut child roots its store holds.
func withTestShortcutNamespace(inputs *engineInputs) {
	inputs.ShortcutNamespaceID = syncfixture.ShortcutNamespaceTestID
}

// observationOf is the observation a run of eng starts with.
func observationOf(eng *Engine) *observation {
	return &newEngineFlow(eng.flowInputs()).observation
}

// plannedUploads is what flow plans when the sync folder holds new files of
// these names and OneDrive holds nothing.
func plannedUploads(t *testing.T, flow *engineFlow, names ...string) *runtimePlan {
	t.Helper()

	look := &syncdecide.Look{}
	for i, name := range names {
		look[syncdecide.Here].Entries = append(look[syncdecide.Here].Entries, syncdecide.Entry{
			Ref: name, Name: name, Type: syncdomain.ItemTypeFile, Facts: syncdecide.Facts{ID: fmt.Sprintf("1:%d", i+1), Hash: "h-" + name, Size: 1},
		})
	}
	seen, _, err := syncdecide.Recognize(syncdecide.Known{NextKey: 1}, look)
	require.NoError(t, err)
	decision, err := syncdecide.Decide(seen, &syncdecide.Policy{})
	require.NoError(t, err)
	open := func() *stepWork {
		return newStepWork(syncdecide.OpenWork(decision, syncdomain.SyncBidirectional), flow, nil)
	}
	var steps []*syncexec.StepWork
	require.NoError(t, open().forecast(func(work *syncexec.StepWork) { steps = append(steps, work) }))
	require.Len(t, steps, len(names))

	return &runtimePlan{Plan: &stepPlan{Steps: steps}, Report: &Report{}, Steps: open()}
}

// deletesNeverHeld is how many deletes a sync carries out without asking,
// however few files the drive has (R-6.2.5).
const deletesNeverHeld = 50

// endedForTest takes up the step of r, which a worker has just run.
func endedForTest(flow *engineFlow, r *syncexec.Completion) *syncexec.Completion {
	flow.sched.Track(r.StepWork)

	return r
}

// trialForTest is work as the trial of scope.
func trialForTest(work *syncexec.StepWork, scope syncdomain.ScopeKey) *syncexec.StepWork {
	work.Trial = scope

	return work
}

// requireNextDueIsTheTrialForTest checks that the trial of key is due next, and
// no retry: what waits for a scope has no retry time of its own.
func requireNextDueIsTheTrialForTest(t *testing.T, flow *engineFlow, key syncdomain.ScopeKey) {
	t.Helper()

	scope, active := flow.sched.Scope(key)
	require.True(t, active)
	require.Empty(t, flow.sched.DueRetries(flow.deps.now().AddDate(1, 0, 0)))
	require.Equal(t, flow.sched.TrialDueAt(&scope), flow.sched.NextDue())
}

// drainCompletionForTest has a draining run take one completion of p's workers.
func drainCompletionForTest(
	t *testing.T, rt *engineFlow, ctx context.Context, p *runPipeline, completion *syncexec.Completion,
) {
	t.Helper()

	completions := make(chan syncexec.Completion, 1)
	completions <- *completion
	p.completions = completions
	assert.False(t, rt.takeDrainStep(ctx, p))
}

// buildPrimaryWatchBatch is what a poll of the synced root hands the loop.
func buildPrimaryWatchBatch(items []syncdomain.ObservedItem, position string) syncobserve.RemoteObservationBatch {
	batch := syncobserve.RemoteObservationBatch{
		ObservationMode: syncdomain.RemoteObservationModeDelta,
		Observed:        items,
		Findings:        newRemoteObservationFindingsBatch(),
		ApplyAck:        make(chan error, 1),
	}
	if len(items) > 0 {
		batch.CursorToken = position
	}

	return batch
}

// requireStaleTriesForTest checks that the store counts tries refused as stale for
// the step at path, which is due again at once and has no condition: it did not fail
// for anything that the user or a scope could clear.
func requireStaleTriesForTest(t *testing.T, eng *testEngine, path string, tries int) {
	t.Helper()

	rows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, rows, 1)
	assert.Equal(t, path, rows[0].Path)
	assert.Equal(t, tries, rows[0].AttemptCount)
	assert.Empty(t, rows[0].ConditionType)
	assert.False(t, rows[0].Due().After(eng.nowFunc()), "it is due at once")
}
