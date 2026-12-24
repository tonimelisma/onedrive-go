package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func (r *oneShotRunner) runLiveCurrentPlan(
	ctx context.Context,
	bl syncdomain.BaselineView,
	mode syncdomain.SyncMode,
	opts RunOptions,
) (*runtimePlan, error) {
	observeStart := r.deps.now()
	pendingRemoteObservation, err := r.observeAndCommitCurrentState(ctx, bl, opts.FullReconcile)
	if err != nil {
		return nil, err
	}
	observation, err := r.loadCommittedCurrentObservation(ctx, pendingRemoteObservation)
	if err != nil {
		return nil, err
	}
	r.deps.perf.RecordObserve(observation.observedPaths, r.deps.since(observeStart))

	build, err := r.buildCurrentPlanStage(ctx, mode, opts, observation)
	if err != nil {
		return nil, err
	}

	return r.reconcileRuntimeStateStage(ctx, build)
}

func (r *oneShotRunner) runDryRunCurrentPlan(
	ctx context.Context,
	bl syncdomain.BaselineView,
	mode syncdomain.SyncMode,
	opts RunOptions,
) (*runtimePlan, error) {
	observeStart := r.deps.now()
	observation, err := r.loadDryRunCurrentObservation(ctx, bl, opts.FullReconcile)
	if err != nil {
		return nil, err
	}
	r.deps.perf.RecordObserve(observation.observedPaths, r.deps.since(observeStart))

	build, err := r.buildCurrentPlanStage(ctx, mode, opts, observation)
	if err != nil {
		return nil, err
	}

	return r.keepBuiltCurrentPlan(build), nil
}

func (rt *watchRuntime) runBootstrapCurrentPlan(
	ctx context.Context,
	bl syncdomain.BaselineView,
	mode syncdomain.SyncMode,
) (*runtimePlan, error) {
	fullRefresh, err := rt.shouldRunFullRemoteRefresh(ctx, false)
	if err != nil {
		return nil, fmt.Errorf("sync: deciding whether to rescan OneDrive: %w", err)
	}

	observeStart := rt.deps.now()
	pendingRemoteObservation, err := rt.observeAndCommitCurrentState(ctx, bl, fullRefresh)
	if err != nil {
		return nil, fmt.Errorf("checking for changes: %w", err)
	}
	observation, err := rt.loadCommittedCurrentObservation(ctx, pendingRemoteObservation)
	if err != nil {
		return nil, err
	}
	rt.deps.perf.RecordObserve(observation.observedPaths, rt.deps.since(observeStart))

	build, err := rt.buildCurrentPlanStage(ctx, mode, RunOptions{}, observation)
	if err != nil {
		return nil, err
	}

	return rt.reconcileRuntimeStateStage(ctx, build)
}

// runSteadyStateCurrentPlan plans on the local truth the replan just
// refreshed and the remote truth the observers committed before it: this pass
// observed the local tree only.
func (rt *watchRuntime) runSteadyStateCurrentPlan(
	ctx context.Context,
	mode syncdomain.SyncMode,
) (*runtimePlan, error) {
	observation, err := rt.loadCommittedCurrentObservation(ctx, nil)
	if err != nil {
		return nil, err
	}

	build, err := rt.buildCurrentPlanStage(ctx, mode, RunOptions{}, observation)
	if err != nil {
		return nil, err
	}

	return rt.reconcileRuntimeStateStage(ctx, build)
}

type currentObservation struct {
	// items is the look the decision is made from.
	items                    *itemLook
	observedPaths            int
	pendingRemoteObservation *syncobserve.RemoteObservationBatch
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

type builtCurrentPlan struct {
	Plan                     *syncdomain.ActionPlan
	Report                   *Report
	PendingRemoteObservation *syncobserve.RemoteObservationBatch
	// Steps carries out the decision the plan lists.
	Steps *stepWork
	// Progress is what the plan transfers.
	Progress Progress
	// Covered is as in itemLook: a watch looks again by itself, and a one-shot
	// run makes another pass.
	Covered bool
}

type runtimePlan struct {
	builtCurrentPlan
	RetryRows   []syncdomain.RetryWorkRow
	BlockScopes []*syncdomain.BlockScope
}

func (flow *engineFlow) observeAndCommitCurrentState(
	ctx context.Context,
	bl syncdomain.BaselineView,
	fullReconcile bool,
) (*syncobserve.RemoteObservationBatch, error) {
	flow.deps.progress(Progress{Kind: ProgressCheckingRemote})
	pendingRemoteObservation, err := flow.observeAndCommitRemoteCurrentState(ctx, bl, fullReconcile)
	if err != nil {
		return nil, err
	}

	flow.deps.progress(Progress{Kind: ProgressCheckingLocal})
	if _, err := flow.refreshAndCommitLocalCurrentState(ctx, bl); err != nil {
		return nil, err
	}

	flow.deps.progress(Progress{Kind: ProgressPlanning})

	return pendingRemoteObservation, nil
}

func (flow *engineFlow) observeAndCommitRemoteCurrentState(
	ctx context.Context,
	bl syncdomain.BaselineView,
	fullReconcile bool,
) (*syncobserve.RemoteObservationBatch, error) {
	start := flow.deps.now()
	observationBatch, err := flow.executePrimaryRootObservation(ctx, bl, fullReconcile)
	if err != nil {
		return nil, err
	}

	if err := flow.applyShortcutObservationBatch(ctx, &observationBatch); err != nil {
		return nil, err
	}

	if len(observationBatch.Observed) > 0 {
		if err := flow.commitObservedItems(ctx, &observationBatch, ""); err != nil {
			return nil, err
		}
	}
	flow.noteListing(start)
	if err := flow.applyObservationFindingsBatch(
		ctx,
		&observationBatch.Findings,
		recordSkippedOneDriveItems,
		engineDebugNoteRemoteCurrent,
	); err != nil {
		return nil, err
	}

	flow.deps.logger.Debug("OneDrive state observed and saved",
		slog.String("run_id", flow.runID),
		slog.String("observation_mode", string(observationBatch.ObservationMode)),
		slog.Bool("full_check", observationBatch.MarkFullRemoteRefresh),
		slog.Int("items", len(observationBatch.Observed)),
		slog.Int("changes", len(observationBatch.Changes)),
		slog.Int("issues", len(observationBatch.Findings.Issues)),
		slog.Duration("duration", flow.deps.since(start)),
	)

	return observationBatch.DeferredProgress(), nil
}

// noteListing records that everything a listing of OneDrive begun at began
// had is in the store (remoteBegan).
func (flow *engineFlow) noteListing(began time.Time) {
	if !began.IsZero() {
		flow.remoteBegan = max(flow.remoteBegan, syncdomain.StoredTimeNano(began))
	}
}

func (flow *engineFlow) applyShortcutObservationBatch(ctx context.Context, batch *syncobserve.RemoteObservationBatch) error {
	if flow.shortcuts == nil {
		return nil
	}

	topology := batch.ShortcutTopology
	if topology.NamespaceID == "" {
		topology.NamespaceID = flow.cfg.shortcutNamespaceID
	}
	if err := flow.shortcuts.confirmShortcutCompleteOmissions(ctx, &topology); err != nil {
		return err
	}
	remoteChanged := topology.ShouldApply()
	if remoteChanged {
		if _, err := flow.deps.store.ApplyShortcutTopology(ctx, topology); err != nil {
			return fmt.Errorf("sync: persist parent shortcut root state: %w", err)
		}
	}
	localChanged, err := flow.shortcuts.reconcileShortcutRootLocalState(ctx)
	if err != nil {
		return fmt.Errorf("sync: reconcile parent shortcut root local state: %w", err)
	}
	if !remoteChanged && !localChanged {
		return nil
	}
	flow.deps.logger.Debug("shared-folder shortcuts changed",
		slog.String("run_id", flow.runID),
		slog.Bool("changed_on_onedrive", remoteChanged),
		slog.Bool("changed_here", localChanged),
		slog.Int("upserts", len(topology.Upserts)),
		slog.Int("deletes", len(topology.Deletes)),
		slog.Int("unavailable", len(topology.Unavailable)),
	)
	if refreshErr := flow.roots.refresh(ctx); refreshErr != nil {
		return fmt.Errorf("sync: refresh shortcut protected roots: %w", refreshErr)
	}
	_, err = flow.shortcuts.publishChildWork(ctx)

	return err
}

func (flow *engineFlow) observeLocalCurrentState(
	ctx context.Context,
	bl syncdomain.BaselineView,
	recordHashes bool,
) (syncobserve.ScanResult, error) {
	localResult, err := flow.observeLocal(ctx, bl, recordHashes)
	if err != nil {
		return syncobserve.ScanResult{}, localCurrentRefreshFailure(localCurrentRefreshStepObservation, err)
	}

	return localResult, nil
}

func (flow *engineFlow) refreshAndCommitLocalCurrentState(
	ctx context.Context,
	bl syncdomain.BaselineView,
) (syncobserve.ScanResult, error) {
	start := flow.deps.now()
	localResult, err := flow.observeLocalCurrentState(ctx, bl, true)
	if err != nil {
		return syncobserve.ScanResult{}, err
	}
	committed, err := flow.commitLocalScan(
		ctx, localResult.Rows, localResult.Skipped, localResult.CrossedMounts,
	)
	if err != nil {
		return syncobserve.ScanResult{}, localCurrentRefreshFailure(localCurrentRefreshStepSnapshotCommit, err)
	}
	flow.scanRaced, flow.scanJustRaced = localResult.Raced, localResult.Raced
	flow.deps.logger.Debug("sync folder observed and saved",
		slog.String("run_id", flow.runID),
		slog.Int("rows", len(localResult.Rows)),
		slog.Int("skipped", len(localResult.Skipped)),
		slog.Int("crossed_mounts", len(localResult.CrossedMounts)),
		slog.Bool("rows_changed", committed.RowsChanged),
		slog.Bool("issues_changed", committed.FindingsChanged),
		slog.Duration("duration", flow.deps.since(start)),
	)

	return localResult, nil
}

func (flow *observation) observeRemoteWithShortcutTopology(
	ctx context.Context,
	bl syncdomain.BaselineView,
) ([]syncdomain.RemoteItem, string, syncshortcut.ShortcutTopologyBatch, error) {
	state, err := flow.deps.store.ReadObservationState(ctx)
	if err != nil {
		return nil, "", syncshortcut.ShortcutTopologyBatch{}, fmt.Errorf("sync: reading observation state: %w", err)
	}
	savedToken := state.Cursor

	if refreshErr := flow.roots.refresh(ctx); refreshErr != nil {
		return nil, "", syncshortcut.ShortcutTopologyBatch{}, fmt.Errorf("sync: refresh shortcut protected roots: %w", refreshErr)
	}
	obs := flow.remote.observer(ctx, &syncobserve.RemoteObserverInputs{
		Baseline:            bl,
		Logger:              flow.deps.logger,
		ShortcutNamespaceID: flow.cfg.shortcutNamespaceID,
		ProtectedRoots:      flow.roots.current(),
	})

	events, token, topology, err := obs.FullDeltaWithShortcutTopology(ctx, savedToken)
	if err != nil {
		if errors.Is(err, syncdomain.ErrDeltaExpired) {
			// The caller recovers through the full refresh with orphan
			// detection (R-2.15.3); keep the resync flavor in the chain.
			return nil, "", syncshortcut.ShortcutTopologyBatch{}, err
		}
		return nil, "", syncshortcut.ShortcutTopologyBatch{}, fmt.Errorf("sync: observing remote delta: %w", err)
	}

	return events, token, topology, nil
}

// observeLocal scans the local filesystem for changes and collects skipped
// items (invalid names, path too long, file too large) for failure recording.
// The observer also receives platform-derived naming rules from the engine so
// SharePoint-specific validation stays aligned across one-shot, watch, and
// retry/trial observation paths.
//
// recordHashes installs the durable hash cache (R-2.2.8); a dry run passes
// false, since it must leave the store as it found it.
func (flow *engineFlow) observeLocal(
	ctx context.Context,
	bl syncdomain.BaselineView,
	recordHashes bool,
) (syncobserve.ScanResult, error) {
	if err := flow.roots.refresh(ctx); err != nil {
		return syncobserve.ScanResult{}, fmt.Errorf("sync: refresh shortcut protected roots: %w", err)
	}

	var cache syncdomain.LocalHashCache
	if recordHashes {
		var cacheErr error
		cache, cacheErr = flow.deps.store.NewLocalHashCache(ctx)
		if cacheErr != nil {
			return syncobserve.ScanResult{}, cacheErr
		}
	}
	mountFlags, err := flow.deps.store.ListMountBoundaries(ctx)
	if err != nil {
		return syncobserve.ScanResult{}, err
	}
	obs := flow.local.observer(&syncobserve.LocalObserverInputs{
		Baseline: bl,
		Logger:   flow.deps.logger,
		// This scan runs no timers. Its racily-clean window is measured on
		// the run's clock, the one every other time decision of the run
		// reads.
		Clock:              flow.deps.clock,
		HashCache:          cache,
		ContentFilter:      flow.cfg.contentFilter,
		ProtectedRoots:     flow.roots.current(),
		ObservationRules:   flow.cfg.localRules,
		MountBoundaryFlags: mountFlags,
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

func (flow *engineFlow) loadDryRunCurrentObservation(
	ctx context.Context,
	bl syncdomain.BaselineView,
	fullReconcile bool,
) (result *currentObservation, err error) {
	flow.deps.progress(Progress{Kind: ProgressCheckingRemote})
	flow.noteListing(flow.deps.now())
	observationBatch, err := flow.executePrimaryRootObservation(ctx, bl, fullReconcile)
	if err != nil {
		return nil, err
	}

	flow.deps.progress(Progress{Kind: ProgressCheckingLocal})
	localResult, err := flow.observeLocalCurrentState(ctx, bl, false)
	if err != nil {
		return nil, err
	}

	flow.deps.progress(Progress{Kind: ProgressPlanning})
	scratchStore, cleanup, err := flow.deps.store.CreateScratchPlanningStore(ctx)
	if err != nil {
		return nil, err
	}
	defer func() {
		// The scratch store's close runs its checkpoint detached under its
		// own bound, so a canceled ctx does not skip the cleanup.
		if cleanupErr := cleanup(ctx); cleanupErr != nil {
			err = errors.Join(err, cleanupErr)
		}
	}()

	commitErr := scratchStore.CommitObservation(ctx, observationBatch.Observed, "", flow.cfg.driveID)
	if commitErr != nil {
		return nil, fmt.Errorf("sync: committing dry-run remote snapshot to scratch store: %w", commitErr)
	}
	if reconcileErr := scratchStore.ReconcileObservationFindings(ctx, &observationBatch.Findings); reconcileErr != nil {
		return nil, fmt.Errorf("sync: reconciling dry-run remote observation findings in scratch store: %w", reconcileErr)
	}
	flow.logSkippedObservationFindings(localResult.Skipped, flow.knownObservationIssues(ctx))
	localFindings := localObservationFindingsBatchFromSkippedItems(flow.cfg.driveID, localResult.Skipped)
	if _, commitErr := scratchStore.CommitLocalSnapshot(ctx, &syncstore.LocalSnapshotCommit{
		Rows:          localResult.Rows,
		Findings:      &localFindings,
		CrossedMounts: localResult.CrossedMounts,
	}); commitErr != nil {
		return nil, fmt.Errorf("sync: committing dry-run local snapshot to scratch store: %w", commitErr)
	}

	return flow.readCurrentObservation(ctx, scratchStore, nil)
}

func (flow *engineFlow) loadCommittedCurrentObservation(
	ctx context.Context,
	pendingRemoteObservation *syncobserve.RemoteObservationBatch,
) (*currentObservation, error) {
	return flow.readCurrentObservation(ctx, flow.deps.store, pendingRemoteObservation)
}

// readCurrentObservation reads from store what a plan is made from.
func (flow *engineFlow) readCurrentObservation(
	ctx context.Context, store *syncstore.SyncStore, pendingRemoteObservation *syncobserve.RemoteObservationBatch,
) (*currentObservation, error) {
	items, err := flow.readItemLook(ctx, store)
	if err != nil {
		return nil, err
	}
	if items.unread && pendingRemoteObservation != nil {
		pendingRemoteObservation.OrphansUndecided = true
	}

	return &currentObservation{
		items: items, observedPaths: len(items.known.Items), pendingRemoteObservation: pendingRemoteObservation,
	}, nil
}

// buildCurrentPlanStage is the shared planning stage after an entrypoint has
// already observed current truth. It builds the current plan and report but
// does not touch durable retry/scope state.
func (flow *engineFlow) buildCurrentPlanStage(
	ctx context.Context,
	mode syncdomain.SyncMode,
	opts RunOptions,
	observation *currentObservation,
) (*builtCurrentPlan, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("sync: building current plan from observed state: %w", err)
	}

	return flow.buildPlan(ctx, mode, opts, observation)
}

// reconcileRuntimeStateStage turns a built current plan into the runtime-start
// handoff by reconciling durable held-work state and loading the surviving
// retry/block-scope rows the runtime owns.
func (flow *engineFlow) reconcileRuntimeStateStage(
	ctx context.Context,
	build *builtCurrentPlan,
) (*runtimePlan, error) {
	if err := flow.reconcileRuntimeState(ctx, build.Plan); err != nil {
		return nil, err
	}

	retryRows, blockScopes, err := flow.loadRuntimeState(ctx)
	if err != nil {
		return nil, err
	}
	flow.deps.logger.Debug("saved retry state matched to the plan",
		slog.String("run_id", flow.runID),
		slog.Int("retry_rows", len(retryRows)),
		slog.Int("block_scopes", len(blockScopes)),
		slog.Int("held_deletes", len(build.Plan.HeldDeletes)),
	)
	// Said here, not where the plan starts: one with no actions never does.
	flow.deps.progress(build.Progress)

	return &runtimePlan{
		builtCurrentPlan: *build,
		RetryRows:        retryRows,
		BlockScopes:      blockScopes,
	}, nil
}

// keepBuiltCurrentPlan preserves the build-stage handoff without reconciling or
// loading durable runtime state.
func (flow *engineFlow) keepBuiltCurrentPlan(build *builtCurrentPlan) *runtimePlan {
	return &runtimePlan{builtCurrentPlan: *build}
}

func (flow *engineFlow) reconcileRuntimeState(ctx context.Context, plan *syncdomain.ActionPlan) error {
	if err := flow.deps.store.ReplaceHeldDeletes(ctx, plan.HeldDeletes); err != nil {
		return fmt.Errorf("sync: recording held deletes: %w", err)
	}
	prunedUploads, err := flow.retryWork.prune(ctx, flow.deps.store, retryWorkKeysForActions(plan.Actions))
	if err != nil {
		return fmt.Errorf("sync: pruning retry_work to current actions: %w", err)
	}
	for _, path := range prunedUploads {
		flow.deps.logger.Debug("forgot the retry of an upload the plan no longer holds", slog.String("path", path))
	}
	flow.dropGivenUpUploadSessions(ctx, plan, prunedUploads)

	if _, err := flow.deps.store.PruneBlockScopesWithoutBlockedWork(ctx); err != nil {
		return fmt.Errorf("sync: pruning block scopes without blocked work: %w", err)
	}

	return nil
}

// dropGivenUpUploadSessions ends the upload sessions of the uploads whose
// retry rows the prune just deleted: no current action names them, so sync
// gave them up (a conflict took the path, the file moved or was deleted), and
// a session record kept for a resume would only hold the server session until
// it expired (R-5.6.13). It runs after the prune's transaction, never under
// it, since a cancel is a Graph call. A plan that deferred uploads by its mode
// (download-only) still wants them on the next run in both directions, so it
// drops nothing. An upload still in the plan keeps its row and its record, so
// its retry resumes. A failure to read the session store is logged and costs
// only the server session's quota until it expires: it is no reason to fail
// the pass.
func (flow *engineFlow) dropGivenUpUploadSessions(ctx context.Context, plan *syncdomain.ActionPlan, prunedUploads []string) {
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

func (flow *engineFlow) loadRuntimeState(ctx context.Context) ([]syncdomain.RetryWorkRow, []*syncdomain.BlockScope, error) {
	retryRows, err := flow.deps.store.ListRetryWork(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("sync: listing retry_work for runtime-state handoff: %w", err)
	}

	blockScopes, err := flow.deps.store.ListBlockScopes(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("sync: listing block_scopes for runtime-state handoff: %w", err)
	}

	return retryRows, blockScopes, nil
}

func retryWorkKeysForActions(actions []syncdomain.Action) []syncdomain.RetryWorkKey {
	keys := make([]syncdomain.RetryWorkKey, 0, len(actions))
	seen := make(map[syncdomain.RetryWorkID]struct{}, len(actions))

	for i := range actions {
		key := syncdomain.RetryWorkKeyForAction(&actions[i])
		if _, ok := seen[key.ID()]; ok {
			continue
		}
		seen[key.ID()] = struct{}{}
		keys = append(keys, key)
	}

	return keys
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
