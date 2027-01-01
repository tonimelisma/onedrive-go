package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// runCurrentPlan observes both sides and plans on what they hold.
func (rt *engineFlow) runCurrentPlan(
	ctx context.Context,
	mode syncdomain.SyncMode,
	opts RunOptions,
) (*runtimePlan, error) {
	observeStart := rt.deps.now()
	seen, err := rt.observeAndCommitCurrentState(ctx, opts.FullReconcile)
	if err != nil {
		return nil, err
	}
	observation, err := rt.readCurrentObservation(ctx, seen)
	if err != nil {
		return nil, err
	}
	rt.deps.perf.RecordObserve(observation.observedPaths, rt.deps.since(observeStart))

	return rt.buildRuntimePlan(ctx, mode, opts, observation)
}

// runDryRunCurrentPlan looks and plans as a pass does, the placement of the shared folders
// included, on the copy of the store (lookOnCopy), and publishes the shared folders for their
// own dry runs.
func (rt *engineFlow) runDryRunCurrentPlan(
	ctx context.Context,
	mode syncdomain.SyncMode,
	opts RunOptions,
) (*runtimePlan, error) {
	observeStart := rt.deps.now()
	seen, err := rt.observeAndCommitCurrentState(ctx, opts.FullReconcile)
	if err != nil {
		return nil, err
	}
	if seen.isUnsettled {
		rt.deps.logger.Warn("The sync folder changed all the time while it was read, " +
			"so this preview leaves out what may have been deleted there")
	}
	observation, err := rt.readCurrentObservation(ctx, seen)
	if err != nil {
		return nil, err
	}
	rt.deps.perf.RecordObserve(observation.observedPaths, rt.deps.since(observeStart))

	runtime, err := rt.buildPlan(ctx, mode, opts, observation)
	if err != nil {
		return nil, err
	}

	return runtime, rt.previewSharedFolders(ctx, runtime)
}

// previewSharedFolders places the shared folders after the plan of a dry run, hands them over
// and reads what is left unsaid of them.
func (rt *engineFlow) previewSharedFolders(ctx context.Context, runtime *runtimePlan) error {
	if err := rt.recordHeldDeletes(ctx, runtime.Plan); err != nil {
		return err
	}
	if err := rt.placeDeletedSharedFolders(ctx, runtime); err != nil {
		return err
	}
	if _, err := rt.shortcuts.publishChildWork(ctx); err != nil {
		return err
	}
	left, err := rt.shortcuts.notPreviewed(ctx)
	runtime.Report.NotPreviewed = left

	return err
}

// runWatchCurrentPlan plans on the local truth the replan just
// refreshed and the remote truth the observers committed before it: this pass
// observed the local tree only, and seen is what it found there.
func (rt *engineFlow) runWatchCurrentPlan(
	ctx context.Context,
	mode syncdomain.SyncMode,
	seen *localLook,
) (*runtimePlan, error) {
	observation, err := rt.readCurrentObservation(ctx, seen)
	if err != nil {
		return nil, err
	}

	return rt.buildRuntimePlan(ctx, mode, RunOptions{}, observation)
}

type currentObservation struct {
	// items is the look the decision is made from.
	items         *itemLook
	observedPaths int
	// shortcuts is what the placement of the shared folders is to know of the look,
	// and deletedShortcuts the shortcuts whose shared folder's folder the user
	// deleted, of the sharedFolders that had one here.
	shortcuts        placementScan
	deletedShortcuts []syncdomain.HeldDelete
	sharedFolders    int
	// partials are the partial files of downloads the look met.
	partials []string
}

// localLook is what a look at the sync folder found that is not in the store:
// the shared folders whose folder it found nowhere, by record ID, the paths where it
// met a shared folder's folder that no record has there, the partial files of downloads
// it met, and what it cannot say anything of (syncdecide.Listing).
type localLook struct {
	goneFolders     map[string]bool
	sharedFoldersAt []string
	partials        []string
	isUnsettled     bool
	lost            []synctree.FileIdentity
	unsure          map[string]bool
	away            map[int64]syncdomain.Sighting
	notRead         []syncdomain.UnreadFolder
}

func lookedAt(scan *syncobserve.ScanResult, gone map[string]bool) *localLook {
	return &localLook{
		goneFolders: gone, sharedFoldersAt: scan.SharedFoldersAt, partials: scan.Partials,
		isUnsettled: scan.IsUnsettled, lost: scan.Lost, unsure: scan.Unsure, away: scan.Away, notRead: scan.NotRead,
	}
}

// heldShortcut is the held delete of one of the deleted shortcuts.
func (o *currentObservation) heldShortcut(held *syncdecide.HeldDelete) syncdomain.HeldDelete {
	at := slices.IndexFunc(o.deletedShortcuts, func(d syncdomain.HeldDelete) bool { return d.ItemID == held.ID })
	shortcut := o.deletedShortcuts[at]
	shortcut.Reason = held.Reason

	return shortcut
}

type localCurrentRefreshStep string

const (
	localCurrentRefreshStepObservation    localCurrentRefreshStep = "local_observation"
	localCurrentRefreshStepSnapshotCommit localCurrentRefreshStep = "local_snapshot_commit"
)

type localCurrentRefreshError struct {
	step localCurrentRefreshStep
	err  error
}

func (e localCurrentRefreshError) Error() string {
	if e.err == nil {
		return ""
	}

	return e.err.Error()
}

func (e localCurrentRefreshError) Unwrap() error {
	return e.err
}

func localCurrentRefreshFailure(step localCurrentRefreshStep, err error) error {
	if err == nil {
		return nil
	}

	return localCurrentRefreshError{step: step, err: err}
}

func currentLocalRefreshStep(err error) (localCurrentRefreshStep, bool) {
	var refreshErr localCurrentRefreshError
	if !errors.As(err, &refreshErr) {
		return "", false
	}

	return refreshErr.step, true
}

// runtimePlan is a decision as the engine carries it out.
type runtimePlan struct {
	Plan   *stepPlan
	Report *Report
	// Steps carries out the decision the plan lists.
	Steps *stepWork
	// Progress is what the plan transfers.
	Progress Progress
	// Gaps is what another look may settle.
	Gaps lookGaps
	// Leftovers are the partial files no download of the plan goes on from.
	Leftovers []string
	// Shortcuts is what the delete-safety hold said of the shortcuts whose shared
	// folders' folders the user deleted.
	Shortcuts placementScan
	// RetryRows and BlockScopes are the saved retry state the plan left. A dry
	// run has none.
	RetryRows   []syncstore.RetryWorkRow
	BlockScopes []*syncdomain.BlockScope
	WaitingWork []syncstore.WaitingWork
}

func (flow *engineFlow) observeAndCommitCurrentState(
	ctx context.Context,
	fullReconcile bool,
) (*localLook, error) {
	flow.deps.progress(Progress{Kind: ProgressCheckingRemote})
	if err := flow.observeAndCommitRemoteCurrentState(ctx, fullReconcile); err != nil {
		return nil, err
	}

	flow.deps.progress(Progress{Kind: ProgressCheckingLocal})
	result, gone, err := flow.refreshAndCommitLocalCurrentState(ctx)
	if err != nil {
		return nil, err
	}

	flow.deps.progress(Progress{Kind: ProgressPlanning})

	return lookedAt(&result, gone), nil
}

func (flow *engineFlow) observeAndCommitRemoteCurrentState(ctx context.Context, fullReconcile bool) error {
	start := flow.deps.now()
	batch, err := flow.observeCurrentRoot(ctx, fullReconcile)
	if err != nil {
		return err
	}
	if _, _, err := flow.saveObservation(ctx, &batch); err != nil {
		return err
	}
	flow.noteListing(start)
	flow.deps.logger.Debug("OneDrive state observed and saved",
		slog.String("run_id", flow.runID),
		slog.Int("items", len(batch.Observed)),
		slog.Duration("duration", flow.deps.since(start)),
	)

	return nil
}

// saveObservation saves one listing of the synced root: the only way what
// OneDrive holds gets into the store. What it says of the shortcuts comes first,
// and the position with the items: a run that ends before either is saved reads
// the same window again, and one that ends after decides from what is saved.
// shortcuts reports whether there was anything to record of them.
func (flow *engineFlow) saveObservation(
	ctx context.Context, batch *syncobserve.RemoteObservationBatch,
) (did syncstore.ObservedWindow, shortcuts bool, err error) {
	if shortcuts, err = flow.recordShortcutTopology(ctx, batch); err != nil {
		return did, false, fmt.Errorf("sync: recording shortcuts: %w", err)
	}
	fullCheck := batch.Covers != syncdomain.ExtentChanges
	if len(batch.Observed) > 0 || fullCheck || batch.CursorToken != "" {
		if did, err = flow.deps.store.CommitObservationWindow(ctx, flow.window(batch)); err != nil {
			return did, shortcuts, fmt.Errorf("sync: committing observations: %w", err)
		}
	}
	if err := flow.saveRootFindings(ctx, &batch.Findings); err != nil {
		return did, shortcuts, err
	}
	// An idle poll leaves no record.
	if len(batch.Observed) > 0 || did.Changed || len(batch.Findings.Issues) > 0 {
		flow.deps.logger.Debug("OneDrive changes saved",
			slog.String("run_id", flow.runID),
			slog.String("observation_mode", string(batch.ObservationMode)),
			slog.Bool("full_check", fullCheck),
			slog.Int("items", len(batch.Observed)),
			slog.Int("issues", len(batch.Findings.Issues)),
			slog.Bool("changed", did.Changed),
		)
	}

	return did, shortcuts, nil
}

// noteListing records that everything a listing of OneDrive begun at began
// had is in the store (remoteBegan). It is the last listing, not the latest
// date: the clock can be set back between two.
func (flow *engineFlow) noteListing(began time.Time) {
	if !began.IsZero() {
		flow.remoteBegan = syncdomain.StoredTimeNano(began)
	}
}

// recordShortcutTopology records what OneDrive says of the shortcuts, before the
// observation that says it is saved: a stop in between has it said again. It
// reports whether there was anything to record.
func (flow *engineFlow) recordShortcutTopology(ctx context.Context, batch *syncobserve.RemoteObservationBatch) (bool, error) {
	topology := batch.ShortcutTopology
	if topology.NamespaceID == "" {
		topology.NamespaceID = flow.cfg.shortcutNamespaceID
	}
	undecided, err := flow.shortcuts.confirmUnreportedShortcuts(ctx, &topology, batch.Observed)
	if err != nil {
		return false, err
	}
	if undecided {
		batch.AskAgain()
	}
	if !topology.ShouldApply() {
		return false, nil
	}
	if _, err := flow.deps.store.ApplyShortcutTopology(ctx, &topology); err != nil {
		return false, fmt.Errorf("sync: persist parent shortcut root state: %w", err)
	}
	flow.deps.logger.Debug("shared-folder shortcuts observed",
		slog.String("run_id", flow.runID),
		slog.Int("shortcuts", len(topology.Facts)),
	)

	return true, nil
}

// placeSharedFolders puts the shared folders where they belong and publishes
// their work when that changed a record, or when publish says that something
// before it did.
func (flow *engineFlow) placeSharedFolders(ctx context.Context, scan placementScan, publish bool) (placed, error) {
	scan.transfers = flow.sched.RunningCount() > 0
	did, err := flow.shortcuts.place(ctx, scan)
	for _, activity := range did.did {
		activity.Success, activity.Planned = flow.shortcuts.preview == nil, flow.shortcuts.preview != nil
		flow.tell(activity)
	}
	if err != nil || !did.changed && !publish {
		return did, err
	}
	if !did.changed {
		if err = flow.roots.refresh(ctx); err != nil {
			return did, fmt.Errorf("sync: refresh shortcut protected roots: %w", err)
		}
	}
	_, err = flow.shortcuts.publishChildWork(ctx)

	return did, err
}

// decideAsLookedAt makes the decision that the plan will be made of, to be asked: only
// what OneDrive answered for it is saved, and none of it is carried out. seen is what the
// scan before it found.
func (flow *engineFlow) decideAsLookedAt(seen *localLook) func(context.Context) (*ownDecision, error) {
	return func(ctx context.Context) (*ownDecision, error) {
		start := flow.deps.now()
		if err := flow.roots.refresh(ctx); err != nil {
			return nil, fmt.Errorf("sync: refresh shortcut protected roots: %w", err)
		}
		observation, err := flow.readCurrentObservation(ctx, seen)
		if err != nil {
			return nil, err
		}
		policy, err := flow.itemPolicy(ctx, observation)
		if err != nil {
			return nil, err
		}
		decision, err := syncdecide.Decide(observation.items.seen, policy)
		if err != nil {
			return nil, fmt.Errorf("sync: deciding what is at the shared folders' places: %w", err)
		}

		var running []*syncdecide.Step
		for _, transfer := range flow.sched.RunningSteps() {
			running = append(running, &transfer.Step)
		}
		own := &ownDecision{
			Foresight: syncdecide.Foresee(decision, running),
			vanishedHere: slices.ContainsFunc(decision.Held, func(held syncdecide.HeldDelete) bool {
				return held.From == syncdecide.OneDrive && held.Reason == syncdomain.DeleteSafetyReasonSideVanished
			}),
		}

		flow.deps.logger.Debug("asked what becomes of the items at the shared folders' places",
			slog.String("run_id", flow.runID),
			slog.Int("held_deletes", len(decision.Held)),
			slog.Int("transfers", len(running)),
			slog.Duration("duration", flow.deps.since(start)))

		return own, nil
	}
}

// isOwn is the question of the scan and the watch whether what stands at a name kept for
// a shared folder is the drive's own. What cannot be read is not known to be.
func (flow *engineFlow) isOwn(ctx context.Context) func(synctree.FileIdentity, bool) bool {
	return func(identity synctree.FileIdentity, isFolder bool) bool {
		own, err := flow.deps.store.IsProvenOwn(ctx, identity, isFolder)
		if err != nil && ctx.Err() == nil {
			flow.deps.logger.Warn("Could not read whether an item at a shared folder's name is the drive's own; it is left alone",
				slog.Any("error", err))
		}

		return own
	}
}

func (flow *engineFlow) observeLocalCurrentState(ctx context.Context) (syncobserve.ScanResult, error) {
	localResult, err := flow.observeLocal(ctx)
	if err != nil {
		return syncobserve.ScanResult{}, localCurrentRefreshFailure(localCurrentRefreshStepObservation, err)
	}

	return localResult, nil
}

// refreshAndCommitLocalCurrentState scans the sync folder, saves what it found
// and puts the shared folders where they belong. When that changed one, the
// folders the drive's own sync leaves alone are others than the scan knew, so
// it scans once more. gone is the shared folders whose folder the last scan found
// nowhere, by record ID.
func (flow *engineFlow) refreshAndCommitLocalCurrentState(
	ctx context.Context,
) (result syncobserve.ScanResult, gone map[string]bool, err error) {
	localResult, seen, err := flow.scanAndCommitLocal(ctx)
	if err != nil {
		return syncobserve.ScanResult{}, nil, err
	}
	scan := scanned(&seen)
	scan.decide = flow.decideAsLookedAt(lookedAt(&localResult, seen.Gone))
	shared, err := flow.placeSharedFolders(ctx, scan, seen.Changed)
	if err != nil {
		return syncobserve.ScanResult{}, nil, err
	}
	if shared.changed {
		if localResult, seen, err = flow.scanAndCommitLocal(ctx); err != nil {
			return syncobserve.ScanResult{}, nil, err
		}
	}

	return localResult, seen.Gone, flow.shortcuts.unfound(ctx)
}

func (flow *engineFlow) scanAndCommitLocal(
	ctx context.Context,
) (syncobserve.ScanResult, syncshortcut.SightingOutcome, error) {
	start := flow.deps.now()
	localResult, err := flow.observeLocalCurrentState(ctx)
	if err != nil {
		return syncobserve.ScanResult{}, syncshortcut.SightingOutcome{}, err
	}
	committed, err := flow.commitLocalScan(ctx, &localResult)
	if err != nil {
		return syncobserve.ScanResult{}, syncshortcut.SightingOutcome{},
			localCurrentRefreshFailure(localCurrentRefreshStepSnapshotCommit, err)
	}
	if flow.resources.localObs != nil {
		flow.resources.localObs.WatchRead(localResult.Folders)
	}
	flow.deps.logger.Debug("sync folder observed and saved",
		slog.String("run_id", flow.runID),
		slog.Int("rows", len(localResult.Rows)),
		slog.Int("skipped", len(localResult.Skipped)),
		slog.Bool("rows_changed", committed.RowsChanged),
		slog.Bool("issues_changed", committed.FindingsChanged),
		slog.Bool("shared_folders_changed", committed.SharedFolders.Changed),
		slog.Int("shared_folders_gone", len(committed.SharedFolders.Gone)),
		slog.Duration("duration", flow.deps.since(start)),
	)

	return localResult, committed.SharedFolders, nil
}

// observeLocal scans the local filesystem for changes and collects skipped
// items (invalid names, path too long, file too large) for failure recording.
// The observer also receives platform-derived naming rules from the engine so
// SharePoint-specific validation stays aligned across one-shot, watch, and
// retry/trial observation paths.
func (flow *engineFlow) observeLocal(ctx context.Context) (syncobserve.ScanResult, error) {
	if err := flow.roots.refresh(ctx); err != nil {
		return syncobserve.ScanResult{}, fmt.Errorf("sync: refresh shortcut protected roots: %w", err)
	}

	cache, err := flow.deps.store.NewLocalHashCache(ctx)
	if err != nil {
		return syncobserve.ScanResult{}, err
	}
	obs := flow.local.observer(&syncobserve.LocalObserverInputs{
		Synced: flow.deps.store,
		Logger: flow.deps.logger,
		// This scan runs no timers. Its racily-clean window is measured on
		// the run's clock, the one every other time decision of the run
		// reads.
		Clock:            flow.deps.clock,
		HashCache:        cache,
		ContentFilter:    flow.cfg.contentFilter,
		ProtectedRoots:   flow.roots.current,
		IsOwn:            flow.isOwn(ctx),
		ObservationRules: flow.cfg.localRules,
	})

	result, err := obs.FullScan(ctx, flow.cfg.syncTree)
	if err != nil {
		return syncobserve.ScanResult{}, fmt.Errorf("sync: local scan: %w", err)
	}

	return result, nil
}

// errReadingPlanningState is the one wrap of a planning-state load error,
// the same in a one-shot pass, a dry run and every watch replan: the store's
// own error under it names the read that failed.
const errReadingPlanningState = "sync: reading sync state: %w"

// lookOnCopy has flow, a dry run that has yet to look, look and plan on a copy of its
// store, which done removes: the look and the plan are those of a sync, and leave
// nothing behind. The shared folders are placed in the copy, and not on the disk or
// OneDrive. The folder it scans is checked, but not marked as this drive's.
func (flow *engineFlow) lookOnCopy(ctx context.Context) (done func(context.Context) error, err error) {
	scratch, done, err := flow.deps.store.CreateScratchPlanningStore(ctx)
	if err != nil {
		return nil, err
	}
	flow.deps.store = scratch
	flow.roots = newProtectedRootSet(scratch, flow.roots.namespaceID, flow.roots.syncRoot, flow.roots.others)
	flow.shortcuts.store, flow.shortcuts.roots, flow.shortcuts.preview = scratch, flow.roots, newPlacementPreview()
	flow.local.store, flow.local.identity = scratch, flow.local.identity.Unbound()

	return done, nil
}

// readCurrentObservation reads from the store what a plan is made from, after
// the look at the sync folder that found seen.
func (flow *engineFlow) readCurrentObservation(ctx context.Context, seen *localLook) (*currentObservation, error) {
	shortcuts := placementScan{gone: seen.goneFolders, planned: true}
	deletedShortcuts, sharedFolders, err := flow.shortcuts.deletedHere(ctx, shortcuts)
	if err != nil {
		return nil, err
	}
	flow.roots.letGoOnline(deletedShortcuts)
	items, err := flow.readItemLook(ctx, flow.deps.store, seen)
	if err != nil {
		return nil, err
	}

	return &currentObservation{
		items: items, observedPaths: len(items.known.Items),
		shortcuts: shortcuts, deletedShortcuts: deletedShortcuts, sharedFolders: sharedFolders, partials: seen.partials,
	}, nil
}

// buildRuntimePlan decides what the look shows, matches the saved retry state to
// it, removes the shortcuts the delete-safety hold let go, before the folders they
// are in, and loads what is left of the retry state for the run.
func (flow *engineFlow) buildRuntimePlan(
	ctx context.Context,
	mode syncdomain.SyncMode,
	opts RunOptions,
	observation *currentObservation,
) (*runtimePlan, error) {
	runtime, err := flow.buildPlan(ctx, mode, opts, observation)
	if err != nil {
		return nil, err
	}
	if clockErr := flow.deps.store.TakeFutureTriesAsNow(ctx, flow.deps.now()); clockErr != nil {
		return nil, clockErr
	}
	if reconcileErr := flow.reconcileRuntimeState(ctx, runtime.Plan); reconcileErr != nil {
		return nil, reconcileErr
	}
	flow.upkeep.removePartials(runtime.Leftovers)
	if placeErr := flow.placeDeletedSharedFolders(ctx, runtime); placeErr != nil {
		return nil, placeErr
	}
	if loadErr := flow.loadRuntimeState(ctx, runtime); loadErr != nil {
		return nil, loadErr
	}
	flow.deps.logger.Debug("saved retry state matched to the plan",
		slog.String("run_id", flow.runID),
		slog.Int("retry_rows", len(runtime.RetryRows)),
		slog.Int("block_scopes", len(runtime.BlockScopes)),
		slog.Int("waiting", len(runtime.WaitingWork)),
		slog.Int("held_deletes", len(runtime.Plan.HeldDeletes)),
	)
	// Said here, not where the plan starts: one with no steps never does.
	flow.deps.progress(runtime.Progress)

	return runtime, nil
}

// placeDeletedSharedFolders places the shared folders once more when the user deleted the
// folder of one: runtime's plan says whether its shortcut may go.
func (flow *engineFlow) placeDeletedSharedFolders(ctx context.Context, runtime *runtimePlan) error {
	if len(runtime.Shortcuts.deletes) == 0 {
		return nil
	}
	_, err := flow.placeSharedFolders(ctx, runtime.Shortcuts, true)

	return err
}

func (flow *engineFlow) recordHeldDeletes(ctx context.Context, plan *stepPlan) error {
	if err := flow.deps.store.ReplaceHeldDeletes(ctx, plan.HeldDeletes); err != nil {
		return fmt.Errorf("sync: recording held deletes: %w", err)
	}

	return nil
}

func (flow *engineFlow) reconcileRuntimeState(ctx context.Context, plan *stepPlan) error {
	if err := flow.recordHeldDeletes(ctx, plan); err != nil {
		return err
	}
	prunedUploads, err := flow.retryWork.prune(ctx, flow.deps.store, allRetryWorkOf(plan.Steps))
	if err != nil {
		return fmt.Errorf("sync: pruning retry_work to current steps: %w", err)
	}
	for _, path := range prunedUploads {
		flow.deps.logger.Debug("forgot the retry of an upload the plan no longer holds", slog.String("path", path))
	}
	flow.dropGivenUpUploadSessions(ctx, plan, prunedUploads)

	if _, err := flow.deps.store.PruneBlockScopesWithoutWork(ctx, flow.deps.now()); err != nil {
		return fmt.Errorf("sync: pruning block scopes nothing waits for: %w", err)
	}

	return nil
}

// dropGivenUpUploadSessions ends the upload sessions of the uploads whose
// retry rows the prune just deleted: no current step names them, so sync
// gave them up (a conflict took the path, the file moved or was deleted), and
// a session record kept for a resume would only hold the server session until
// it expired (R-5.6.13). It runs after the prune's transaction, never under
// it, since a cancel is a Graph call. A plan that deferred uploads by its mode
// (download-only) still wants them on the next run in both directions, so it
// drops nothing. An upload still in the plan keeps its row and its record, so
// its retry resumes. A failure to read the session store is logged and costs
// only the server session's quota until it expires: it is no reason to fail
// the pass.
func (flow *engineFlow) dropGivenUpUploadSessions(ctx context.Context, plan *stepPlan, prunedUploads []string) {
	if len(prunedUploads) == 0 || plan.DeferredByMode.Uploads > 0 {
		return
	}
	dropped, err := flow.exec.DropUploadSessions(ctx, prunedUploads)
	if err != nil {
		flow.deps.logger.Warn("could not end the upload sessions of uploads sync gave up; they expire on their own",
			slog.Int("uploads", len(prunedUploads)),
			slog.Any("error", err),
		)
	}
	if dropped > 0 {
		flow.deps.logger.Debug("ended the upload sessions of uploads sync gave up",
			slog.Int("sessions", dropped),
		)
	}
}

// loadRuntimeState reads what the saved retry state holds for runtime's plan.
func (flow *engineFlow) loadRuntimeState(ctx context.Context, runtime *runtimePlan) (err error) {
	if runtime.RetryRows, err = flow.deps.store.ListRetryWork(ctx); err != nil {
		return fmt.Errorf("sync: listing retry_work for runtime-state handoff: %w", err)
	}
	if runtime.BlockScopes, err = flow.deps.store.ListBlockScopes(ctx); err != nil {
		return fmt.Errorf("sync: listing block_scopes for runtime-state handoff: %w", err)
	}
	if runtime.WaitingWork, err = flow.deps.store.ListWaitingWork(ctx); err != nil {
		return fmt.Errorf("sync: listing waiting_work for runtime-state handoff: %w", err)
	}

	return nil
}

// retryWorkOf is a step as the retry records know it.
func retryWorkOf(work *syncexec.StepWork) syncstore.RetryWork {
	return syncstore.RetryWork{Task: work.Step.Task(), Path: work.Path, OldPath: work.OldPath}
}

func allRetryWorkOf(steps []*syncexec.StepWork) []syncstore.RetryWork {
	all := make([]syncstore.RetryWork, 0, len(steps))
	for _, work := range steps {
		all = append(all, retryWorkOf(work))
	}

	return all
}

// logDeleteSafetyHold reports a pass whose deletes were held. Info, not Warn:
// watch mode replans on every batch while the hold stands, and the durable
// condition (status, the watch condition summary, the one-shot summary line)
// is the user-facing report.
func logDeleteSafetyHold(logger *slog.Logger, held []syncdomain.HeldDelete) {
	if len(held) == 0 {
		return
	}
	local, remote := countHeldDeletesBySide(held)
	logger.Info("deletes held for confirmation; run 'onedrive-go sync --confirm-deletes' to apply them",
		slog.Int("held_local_deletes", local),
		slog.Int("held_remote_deletes", remote),
		slog.String("reason", string(held[0].Reason)),
	)
	for i := range held {
		logger.Debug("delete held for confirmation",
			slog.String("path", held[i].Path),
			slog.String("item_id", held[i].ItemID),
			slog.String("item_type", held[i].ItemType.String()),
			slog.String("side", string(held[i].Side)),
			slog.String("reason", string(held[i].Reason)),
		)
	}
}

// countHeldDeletesBySide splits held deletes into the side each would remove
// content from, for the pass report.
func countHeldDeletesBySide(held []syncdomain.HeldDelete) (local int, remote int) {
	for i := range held {
		if held[i].Side == syncdomain.DeleteSafetySideLocal {
			local++
			continue
		}
		remote++
	}
	return local, remote
}

// heldDeleteSides lists the distinct sides of held, in order of first
// appearance.
func heldDeleteSides(held []syncdomain.HeldDelete) []syncdomain.DeleteSafetySide {
	var sides []syncdomain.DeleteSafetySide
	for i := range held {
		seen := false
		for _, side := range sides {
			if side == held[i].Side {
				seen = true
				break
			}
		}
		if !seen {
			sides = append(sides, held[i].Side)
		}
	}
	return sides
}
