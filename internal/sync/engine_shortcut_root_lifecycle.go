package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// shortcutRoots owns the shortcut roots below this mount: their rows in the
// store, their local projections in the sync tree, and the child-work
// snapshot it publishes to the multisync orchestrator. The watch loop, a
// one-shot pass and the orchestrator's ack handle (on its own goroutine) all
// enter it, so it touches only the store, the protected-root set (which
// guards itself), the sync tree and values fixed at construction. Each record
// changes in the store by itself, and only from what was read
// (recordRootChange), so neither goroutine undoes the other's change.
type shortcutRoots struct {
	store         *syncstore.SyncStore
	syncTree      *synctree.Root
	syncRoot      string
	roots         *protectedRootSet
	items         ItemClient
	driveID       driveid.ID
	namespaceID   string
	sink          syncshortcut.ShortcutChildWorkSink
	contentFilter syncdomain.ContentFilterConfig
	holdsUnsynced func(bl syncdomain.BaselineView, stored, onDisk string) (bool, error)
	logger        *slog.Logger
}

// shortcutRoots is the engine's shortcut roots as configured now. A run takes
// them once (flowInputs); the ack handle takes them per acknowledgement.
func (e *Engine) shortcutRoots() *shortcutRoots {
	return &shortcutRoots{
		store:         e.baseline,
		syncTree:      e.syncTree,
		syncRoot:      e.syncRoot,
		roots:         e.protectedRoots,
		items:         e.itemsClient,
		driveID:       e.driveID,
		namespaceID:   e.shortcutNamespaceID,
		sink:          e.shortcutChildWorkSink,
		contentFilter: e.contentFilter,
		holdsUnsynced: e.holdsUnsynced,
		logger:        e.logger,
	}
}

// This file is the shortcut-root local lifecycle shell. It gathers filesystem
// and store facts, executes Graph/filesystem effects, and persists planner
// outputs. Durable shortcut policy decisions stay in shortcut_root_planner_*.
func (s *shortcutRoots) reconcileShortcutRootLocalState(ctx context.Context) (bool, error) {
	if s == nil || s.store == nil {
		return false, nil
	}
	records, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return false, fmt.Errorf("sync: read shortcut roots for local lifecycle: %w", err)
	}
	localRows, err := s.store.ListLocalState(ctx)
	if err != nil {
		return false, fmt.Errorf("sync: read local_state for shortcut root local lifecycle: %w", err)
	}
	changed, newlyBlocked, err := s.reconcileRootsInTurn(ctx, records, localRows)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	if err := s.roots.refresh(ctx); err != nil {
		return false, fmt.Errorf("sync: refresh shortcut protected roots: %w", err)
	}
	for i := range newlyBlocked {
		s.logger.Warn("Could not remove the local copy of removed shared folder "+
			newlyBlocked[i].relativeLocalPath+
			"; move or delete what is in the way and the next sync finishes the cleanup",
			slog.Any("error", newlyBlocked[i].err),
		)
	}
	return true, nil
}

// reconcileRootsInTurn reconciles every shared folder's record. One whose path
// is taken by another shared folder's local folder waits its turn: the other
// may be about to follow its own shortcut elsewhere. Removed ones come first,
// so the path one of them leaves is free for the one that waits for it. When a
// round moved nothing on because folders wait for each other (two that swapped
// names), one of them is set aside under a temporary name. What still waits
// then is recorded as waiting.
func (s *shortcutRoots) reconcileRootsInTurn(
	ctx context.Context, records []syncshortcut.ShortcutRootRecord, localRows []syncdomain.LocalStateRow,
) (changed bool, newlyBlocked []shortcutRootCleanupBlockedReport, err error) {
	setAside := make(map[string]bool)
	for pending := syncshortcut.RemovedShortcutRootsFirst(records); len(pending) > 0; {
		var waiting []syncshortcut.ShortcutRootRecord
		waitsFor := make(map[string]string)
		for i := range pending {
			if holder, held := s.rootHoldingPathOf(&pending[i], records); held {
				waiting = append(waiting, pending[i])
				waitsFor[pending[i].BindingItemID] = holder

				continue
			}
			stored, blockedErr, recordErr := s.reconcileAndRecordRoot(ctx, &pending[i], localRows)
			if recordErr != nil {
				return false, nil, recordErr
			}
			changed = changed || stored
			// A blocked cleanup is durable state: it is persisted above, `status`
			// shows it, and it is retried here every pass. It is never returned
			// as an error, because that would fail every one-shot run and end
			// the watch remote observer, stalling unrelated remote sync over a
			// condition only the user can clear. It is reported once, when the
			// record first enters the blocked state (or its reason changes);
			// an unchanged repeat stays at Debug.
			if stored && blockedErr != nil {
				newlyBlocked = append(newlyBlocked, shortcutRootCleanupBlockedReport{
					relativeLocalPath: pending[i].RelativeLocalPath,
					err:               blockedErr,
				})
			}
		}
		if len(waiting) < len(pending) {
			pending = waiting

			continue
		}
		moved, asideErr := s.setAsideOneOfACycle(ctx, waiting, waitsFor, setAside, localRows)
		if asideErr != nil {
			return false, nil, asideErr
		}
		if moved {
			changed = true
			pending = waiting

			continue
		}
		for i := range waiting {
			plan := syncshortcut.PlanShortcutRootPathHeldByAnother(&waiting[i])
			if !plan.Changed {
				continue
			}
			stored, recordErr := s.recordRootChange(ctx, &waiting[i], &plan.Next)
			if recordErr != nil {
				return false, nil, recordErr
			}
			changed = changed || stored
		}

		break
	}

	return changed, newlyBlocked, nil
}

// setAsideOneOfACycle moves the local folder of one shared folder among
// waiting out of the way of the one that waits for it, when they wait for each
// other in a circle, and reports whether it did. waitsFor says which shared
// folder each one waits for; done holds the ones set aside in this pass, and
// none is twice. The record in waiting is brought up to date.
//
// The temporary name is recorded before the folder moves there. Whenever the
// sync is interrupted, the folder is at a path its record remembers, so the
// parent drive never syncs it and the next pass moves it on.
func (s *shortcutRoots) setAsideOneOfACycle(
	ctx context.Context, waiting []syncshortcut.ShortcutRootRecord, waitsFor map[string]string,
	done map[string]bool, localRows []syncdomain.LocalStateRow,
) (bool, error) {
	for i := range waiting {
		record := &waiting[i]
		if done[record.BindingItemID] || !syncshortcut.ShortcutRootWaitsInACycle(record.BindingItemID, waitsFor) {
			continue
		}
		done[record.BindingItemID] = true
		moved, err := s.setAsideRoot(ctx, record, localRows)
		if err != nil || moved {
			return moved, err
		}
	}

	return false, nil
}

// setAsideRoot moves record's own local folder to a temporary name beside it.
// A folder that cannot be moved stays, and its record is shown as blocked.
func (s *shortcutRoots) setAsideRoot(
	ctx context.Context, record *syncshortcut.ShortcutRootRecord, localRows []syncdomain.LocalStateRow,
) (bool, error) {
	if record.LocalRootIdentity == nil {
		return false, nil
	}
	candidates, err := s.shortcutRootIdentityCandidates(record, record.RelativeLocalPath, localRows)
	if err != nil {
		s.logger.Debug("could not find a shared folder's local folder to set it aside",
			slog.String("path", record.RelativeLocalPath), slog.Any("error", err))

		return false, nil
	}
	from, found := syncshortcut.PreviousProtectedProjectionCandidate(record, candidates)
	if !found {
		return false, nil
	}
	for attempt := range syncshortcut.ShortcutRootSetAsideAttempts {
		to := syncshortcut.ShortcutRootSetAsidePath(from, attempt)
		if state, stateErr := s.syncTree.PathStateNoFollow(filepath.FromSlash(to)); stateErr != nil || state.Exists {
			continue
		}
		next := syncshortcut.PlanShortcutRootSetAside(record, to)
		if stored, err := s.recordRootChange(ctx, record, &next); err != nil || !stored {
			return false, err
		}
		*record = next
		moveErr := s.syncTree.RenameNoReplace(s.shortcutRootOnDisk(from), filepath.FromSlash(to))
		if moveErr == nil {
			s.logger.Debug("set a shared folder's local folder aside to swap names",
				slog.String("old_path", from), slog.String("path", to))

			return true, nil
		}
		s.logger.Debug("could not set a shared folder's local folder aside to swap names",
			slog.String("old_path", from), slog.String("path", to), slog.Any("error", moveErr))
		if !errors.Is(moveErr, synctree.ErrTargetExists) {
			return false, nil
		}
	}

	return false, nil
}

// rootHoldingPathOf is the binding of another shared folder whose local folder
// is at record's path, when there is one.
func (s *shortcutRoots) rootHoldingPathOf(
	record *syncshortcut.ShortcutRootRecord, records []syncshortcut.ShortcutRootRecord,
) (string, bool) {
	if syncshortcut.ShortcutRootCompleteOmissionKeepsState(record.State) ||
		syncshortcut.ShortcutRootExcludedByContentFilter(s.contentFilter, record.RelativeLocalPath) {
		return "", false
	}
	atPath := s.observeShortcutRootLocalState(record).Identity
	if atPath == nil || (record.LocalRootIdentity != nil && synctree.SameIdentity(*atPath, *record.LocalRootIdentity)) {
		return "", false
	}
	for i := range records {
		other := &records[i]
		if other.BindingItemID != record.BindingItemID && other.LocalRootIdentity != nil &&
			synctree.SameIdentity(*atPath, *other.LocalRootIdentity) {
			return other.BindingItemID, true
		}
	}

	return "", false
}

// reconcileAndRecordRoot reconciles one shared folder's record and stores what
// it became. It reports whether the stored record changed, and why a removed
// folder's local copy could not be cleaned up.
func (s *shortcutRoots) reconcileAndRecordRoot(
	ctx context.Context, record *syncshortcut.ShortcutRootRecord, localRows []syncdomain.LocalStateRow,
) (stored bool, blockedErr, err error) {
	step, err := s.reconcileShortcutRootLocalStateRecord(ctx, record, localRows)
	if err != nil {
		return false, nil, err
	}
	if !step.changed {
		if step.releaseCleanupErr != nil {
			s.logger.Debug("shortcut root release cleanup still blocked",
				slog.String("path", record.RelativeLocalPath),
				slog.Any("error", step.releaseCleanupErr),
			)
		}

		return false, step.releaseCleanupErr, nil
	}
	stored, err = s.recordRootChange(ctx, record, &step.record)

	return stored, step.releaseCleanupErr, err
}

// shortcutRootCleanupBlockedReport is one record that entered the
// cleanup-blocked state in this pass, reported after the state is persisted.
type shortcutRootCleanupBlockedReport struct {
	relativeLocalPath string
	err               error
}

// recordRootChange stores what one shared folder's record became, once its
// effects on OneDrive or here are done, and reports whether it did: a record
// changed by the other goroutine since before was read stays as that left it,
// and the next pass reconciles it.
func (s *shortcutRoots) recordRootChange(
	ctx context.Context, before, after *syncshortcut.ShortcutRootRecord,
) (bool, error) {
	stored, err := s.store.ReplaceShortcutRoot(ctx, before, after)
	if err != nil {
		return false, fmt.Errorf("sync: persist a shortcut root's change: %w", err)
	}
	if !stored {
		s.logger.Debug("shared folder's record changed while it was reconciled; checking it again next time",
			slog.String("binding_id", before.BindingItemID), slog.String("path", before.RelativeLocalPath))

		return false, nil
	}
	s.logRootChange(before, after)

	return true, nil
}

// logRootChange logs what one shared folder's record became.
func (s *shortcutRoots) logRootChange(before, after *syncshortcut.ShortcutRootRecord) {
	s.logger.Debug("shared folder state changed",
		slog.String("binding_id", after.BindingItemID),
		slog.String("path", after.RelativeLocalPath),
		slog.String("old_path", before.RelativeLocalPath),
		slog.String("from", string(before.State)),
		slog.String("to", string(after.State)),
		slog.String("detail", after.BlockedDetail),
	)
}

type shortcutRootLocalReconcileStep struct {
	record            syncshortcut.ShortcutRootRecord
	changed           bool
	releaseCleanupErr error
}

func (s *shortcutRoots) reconcileShortcutRootLocalStateRecord(
	ctx context.Context,
	record *syncshortcut.ShortcutRootRecord,
	localRows []syncdomain.LocalStateRow,
) (shortcutRootLocalReconcileStep, error) {
	normalized := syncshortcut.NormalizeShortcutRootRecord(record)
	// A removed shortcut the user's filters exclude has no child run to
	// drain it; it is finished here, its folder left as it is.
	if syncshortcut.ShortcutRootExcludedByContentFilter(s.contentFilter, normalized.RelativeLocalPath) {
		if next, changed := syncshortcut.PlanExcludedRetiringShortcutRoot(&normalized); changed {
			return shortcutRootLocalReconcileStep{record: next, changed: true}, nil
		}
	}
	if syncshortcut.ShortcutRootStateAwaitsReleaseCleanup(normalized.State) {
		next, changed, err := s.finalizeShortcutRootReleaseRecord(&normalized)
		return shortcutRootLocalReconcileStep{
			record:            next,
			changed:           changed,
			releaseCleanupErr: err,
		}, nil
	}
	if normalized.State == syncshortcut.ShortcutRootStateRemovedFinalDrain {
		observation := s.observeShortcutRootLocalState(&normalized)
		if normalized.LocalRootIdentity != nil && observation.RelativePathOK &&
			!syncshortcut.ShortcutRootFolderAtItsPath(&normalized, &observation) {
			observation.Candidates, observation.CandidateErr = s.shortcutRootIdentityCandidates(
				&normalized, observation.RelativePath, localRows)
			if observation.CandidateErr != nil {
				s.logger.Warn("could not look for a removed shared folder's local folder; it waits for the next pass",
					slog.String("path", normalized.RelativeLocalPath), slog.Any("error", observation.CandidateErr))
			}
		}
		next, changed := syncshortcut.PlanRetiringShortcutRoot(&normalized, &observation)
		return shortcutRootLocalReconcileStep{record: next, changed: changed}, nil
	}
	next, changed, err := s.reconcileShortcutRootRecord(ctx, record, localRows)
	if err != nil {
		return shortcutRootLocalReconcileStep{}, err
	}
	return shortcutRootLocalReconcileStep{record: next, changed: changed}, nil
}

func (s *shortcutRoots) reconcileShortcutRootRecord(
	ctx context.Context,
	record *syncshortcut.ShortcutRootRecord,
	localRows []syncdomain.LocalStateRow,
) (syncshortcut.ShortcutRootRecord, bool, error) {
	normalized := syncshortcut.NormalizeShortcutRootRecord(record)
	switch normalized.State {
	case "",
		syncshortcut.ShortcutRootStateActive,
		syncshortcut.ShortcutRootStateTargetUnavailable,
		syncshortcut.ShortcutRootStateLocalRootUnavailable,
		syncshortcut.ShortcutRootStateBlockedPath,
		syncshortcut.ShortcutRootStateOwnFolderLeaving,
		syncshortcut.ShortcutRootStateOtherFolderLeaving,
		syncshortcut.ShortcutRootStateRenameAmbiguous,
		syncshortcut.ShortcutRootStateAliasMutationBlocked,
		syncshortcut.ShortcutRootStateDuplicateTarget:
	case syncshortcut.ShortcutRootStateRemovedFinalDrain,
		syncshortcut.ShortcutRootStateRemovedReleasePending,
		syncshortcut.ShortcutRootStateRemovedCleanupBlocked,
		syncshortcut.ShortcutRootStateRemovedChildCleanupPending:
		return normalized, false, nil
	}
	// A shortcut the user's filters exclude is not touched: no folder is
	// made for it, a folder already there is left alone, and its alias is
	// never renamed or deleted on OneDrive from what the local side shows.
	if syncshortcut.ShortcutRootExcludedByContentFilter(s.contentFilter, normalized.RelativeLocalPath) {
		return normalized, false, nil
	}
	observation := s.observeShortcutRootLocalState(&normalized)
	if observation.Identity != nil && !syncshortcut.ShortcutRootFolderAtItsPath(&normalized, &observation) {
		observation.Occupant, observation.IdentityErr = s.occupantAt(ctx, observation.RelativePath, *observation.Identity)
	}
	plan := syncshortcut.PlanShortcutRootLocalObservation(&normalized, &observation)
	switch plan.Action {
	case syncshortcut.ShortcutRootLocalKeepRecord:
		return plan.Next, plan.Changed, nil
	case syncshortcut.ShortcutRootLocalMaterializeRoot:
		return s.materializeShortcutRoot(&normalized, observation.RelativePath)
	case syncshortcut.ShortcutRootLocalDeleteAlias,
		syncshortcut.ShortcutRootLocalRenameAlias,
		syncshortcut.ShortcutRootLocalMoveProjection:
		return plan.Next, plan.Changed, nil
	case syncshortcut.ShortcutRootLocalNoop:
	}
	relativePath := observation.RelativePath
	return s.reconcileMissingMaterializedShortcutRoot(ctx, &normalized, relativePath, localRows)
}

func (s *shortcutRoots) observeShortcutRootLocalState(record *syncshortcut.ShortcutRootRecord) syncshortcut.ShortcutRootLocalObservation {
	relativePath, ok := syncshortcut.CleanShortcutRootRelativePath(record.RelativeLocalPath)
	observation := syncshortcut.ShortcutRootLocalObservation{
		RelativePath:   relativePath,
		RelativePathOK: ok,
	}
	if !ok {
		return observation
	}
	onDisk := s.shortcutRootOnDisk(relativePath)
	if err := s.syncTree.ValidateNoSymlinkAncestors(onDisk); err != nil {
		observation.SymlinkErr = err
		return observation
	}
	state, err := s.syncTree.PathStateNoFollow(onDisk)
	if err != nil {
		observation.PathErr = err
		return observation
	}
	if state.Exists {
		// On a volume that folds case the lstat finds a case variant of the
		// alias, which is another folder, never the alias's (R-2.12.10).
		holds, holdsErr := s.syncTree.HoldsName(onDisk)
		if holdsErr != nil {
			observation.PathErr = holdsErr
			return observation
		}
		if !holds {
			return observation
		}
	}
	observation.PathState = state
	if !state.Exists || !state.IsDir {
		return observation
	}
	identity, identityErr := s.syncTree.IdentityNoFollow(onDisk)
	if identityErr != nil {
		observation.IdentityErr = identityErr
		return observation
	}
	observation.Identity = &identity
	return observation
}

// occupantAt says what the folder at a shared folder's path is, when it is not
// the one recorded as the shared folder's.
func (s *shortcutRoots) occupantAt(
	ctx context.Context, relativePath string, found synctree.FileIdentity,
) (syncshortcut.ShortcutRootOccupant, error) {
	// The store knows its sync folder once it has scanned it, after the shared
	// folders were reconciled: not on the first sync, nor on the one after the
	// store was rebuilt or bound to a moved sync folder.
	state, err := s.store.ReadObservationState(ctx)
	if err != nil {
		return syncshortcut.ShortcutRootOccupantOther, fmt.Errorf("sync: read observation state for a shared folder's path: %w", err)
	}
	if state.SyncRootIdentity == nil {
		return syncshortcut.ShortcutRootOccupantTakeable, nil
	}
	synced, err := s.store.Load(ctx)
	if err != nil {
		return syncshortcut.ShortcutRootOccupantOther, fmt.Errorf("sync: read synced items for a shared folder's path: %w", err)
	}
	onDisk := s.shortcutRootOnDisk(relativePath)
	stored := filepath.ToSlash(relativePath)
	if entry, ok := synced.GetByPath(stored); ok {
		if own, known := entry.FileIdentity(); known && synctree.SameIdentity(own, found) {
			return s.ownFolderOccupies(ctx, synced, &entry, stored, onDisk)
		}
	}
	// Against no synced item at all, everything counts that a delete would keep.
	inUse, err := s.holdsUnsynced(syncdomain.NewBaselineSnapshot(nil), stored, onDisk)
	if err != nil {
		return syncshortcut.ShortcutRootOccupantOther, err
	}
	if inUse || syncedElsewhere(synced, found) {
		return syncshortcut.ShortcutRootOccupantOther, nil
	}

	return syncshortcut.ShortcutRootOccupantTakeable, nil
}

// syncedElsewhere reports whether found is a folder the drive synced at another
// path: one of its own the user moved here.
func syncedElsewhere(synced syncdomain.BaselineView, found synctree.FileIdentity) bool {
	var is bool
	synced.ForEachPath(func(_ string, entry syncdomain.BaselineEntry) {
		own, known := entry.FileIdentity()
		is = is || known && synctree.SameIdentity(own, found)
	})

	return is
}

// ownFolderOccupies says whether the drive's own folder at a shared folder's
// path is on its way out: OneDrive has it elsewhere, or deleted it with all it
// holds here. One that holds something unsynced stays, under a name OneDrive
// gives the shortcut, until the user renames it.
func (s *shortcutRoots) ownFolderOccupies(
	ctx context.Context, synced syncdomain.BaselineView, entry *syncdomain.BaselineEntry, stored, onDisk string,
) (syncshortcut.ShortcutRootOccupant, error) {
	_, online, err := s.store.GetRemoteStateByID(ctx, driveid.ID{}, entry.ItemID)
	if err != nil {
		return syncshortcut.ShortcutRootOccupantOther, fmt.Errorf("sync: read the folder at a shared folder's path on OneDrive: %w", err)
	}
	if online {
		return syncshortcut.ShortcutRootOccupantLeaving, nil
	}
	stays, err := s.holdsUnsynced(synced, stored, onDisk)
	if err != nil {
		return syncshortcut.ShortcutRootOccupantOther, err
	}
	if stays {
		return syncshortcut.ShortcutRootOccupantOther, nil
	}

	return syncshortcut.ShortcutRootOccupantLeaving, nil
}

func (s *shortcutRoots) materializeShortcutRoot(
	record *syncshortcut.ShortcutRootRecord,
	relativePath string,
) (syncshortcut.ShortcutRootRecord, bool, error) {
	// Existing parents are addressed as spelled on disk; the folder itself,
	// new, gets the stored name. It and any parent it needs are folders in
	// the user's tree, like any other the sync tree creates (R-5.10.2). The
	// folder adopts no entry it did not make (R-2.12.10): another entry at
	// the name blocks the alias's path (synctree.ErrTargetExists).
	onDisk, createErr := s.syncTree.MkdirExact(s.shortcutRootOnDisk(relativePath))
	if createErr != nil {
		s.logger.Debug("could not make a shared folder's local folder",
			slog.String("path", relativePath), slog.Any("error", createErr))
		plan := syncshortcut.PlanShortcutRootMaterializeResult(record, syncshortcut.ShortcutRootLocalResult{Err: createErr})
		return plan.Next, plan.Changed, nil
	}
	identity, identityErr := s.syncTree.IdentityNoFollow(onDisk)
	plan := syncshortcut.PlanShortcutRootMaterializeResult(record, syncshortcut.ShortcutRootLocalResult{
		Identity: &identity, IdentityErr: identityErr,
	})
	return plan.Next, plan.Changed, nil
}

func (s *shortcutRoots) reconcileMissingMaterializedShortcutRoot(
	ctx context.Context,
	record *syncshortcut.ShortcutRootRecord,
	relativePath string,
	localRows []syncdomain.LocalStateRow,
) (syncshortcut.ShortcutRootRecord, bool, error) {
	candidates, candidateErr := s.shortcutRootIdentityCandidates(record, relativePath, localRows)
	observation := syncshortcut.ShortcutRootLocalObservation{
		RelativePath: relativePath,
		Candidates:   candidates,
		CandidateErr: candidateErr,
	}
	plan := syncshortcut.PlanMissingMaterializedShortcutRootObservation(record, &observation)
	return s.executeMissingMaterializedShortcutRootPlan(ctx, record, &plan)
}

func (s *shortcutRoots) executeMissingMaterializedShortcutRootPlan(
	ctx context.Context,
	record *syncshortcut.ShortcutRootRecord,
	plan *syncshortcut.ShortcutRootLocalPlan,
) (syncshortcut.ShortcutRootRecord, bool, error) {
	switch plan.Action {
	case syncshortcut.ShortcutRootLocalMoveProjection:
		return s.moveRemoteRenamedShortcutProjection(record, plan.FromRelativePath, plan.ToRelativePath)
	case syncshortcut.ShortcutRootLocalDeleteAlias:
		mutationErr := s.applyShortcutAliasMutation(ctx, plan.Mutation)
		s.logAliasMutationFailure(record, mutationErr)
		resultPlan := syncshortcut.PlanMissingAliasDeleteResult(record, mutationErr)
		return resultPlan.Next, resultPlan.Changed, nil
	case syncshortcut.ShortcutRootLocalRenameAlias:
		result := syncshortcut.ShortcutRootLocalResult{
			Err: s.applyShortcutAliasMutation(ctx, plan.Mutation),
		}
		if result.Err == nil {
			identity, identityErr := s.syncTree.IdentityNoFollow(s.shortcutRootOnDisk(plan.CandidatePath))
			result.Identity = &identity
			result.IdentityErr = identityErr
		}
		s.logAliasMutationFailure(record, result.Err)
		resultPlan := syncshortcut.PlanMissingAliasRenameResult(record, plan.CandidatePath, result)
		return resultPlan.Next, resultPlan.Changed, nil
	case syncshortcut.ShortcutRootLocalKeepRecord:
		return plan.Next, plan.Changed, nil
	case syncshortcut.ShortcutRootLocalNoop, syncshortcut.ShortcutRootLocalMaterializeRoot:
		return *record, false, nil
	default:
		return *record, false, nil
	}
}

func (s *shortcutRoots) logAliasMutationFailure(record *syncshortcut.ShortcutRootRecord, err error) {
	if err == nil {
		return
	}
	s.logger.Debug("could not change a shared-folder shortcut on OneDrive; it stays blocked",
		slog.String("path", record.RelativeLocalPath), slog.Any("error", err))
}

// shortcutRootIdentityCandidates is where record's own folder, missing from
// relativePath, is now: at a path the last scan saw it, at one the record
// remembers, which may be in another folder, or beside relativePath.
func (s *shortcutRoots) shortcutRootIdentityCandidates(
	record *syncshortcut.ShortcutRootRecord,
	relativePath string,
	localRows []syncdomain.LocalStateRow,
) ([]string, error) {
	identity := *record.LocalRootIdentity
	candidates := syncshortcut.ShortcutRootIdentityCandidatesFromLocalState(relativePath, identity, localRows)
	for _, remembered := range record.ProtectedPaths {
		if remembered == syncshortcut.NormalizedProtectedRootPath(relativePath) {
			continue
		}
		found, err := s.isFolderAt(s.shortcutRootOnDisk(remembered), identity)
		if err != nil {
			return nil, err
		}
		if found {
			candidates = append(candidates, remembered)
		}
	}
	liveCandidates, err := s.shortcutRootIdentityCandidatesFromFilesystem(relativePath, identity)
	if err != nil {
		return nil, err
	}
	candidates = append(candidates, liveCandidates...)
	return syncshortcut.UniqueSortedShortcutRootCandidates(candidates), nil
}

func (s *shortcutRoots) shortcutRootIdentityCandidatesFromFilesystem(
	relativePath string,
	identity synctree.FileIdentity,
) ([]string, error) {
	if s.syncTree == nil {
		return nil, nil
	}
	normalizedCurrent := syncshortcut.NormalizedProtectedRootPath(relativePath)
	parent := path.Dir(normalizedCurrent)
	if parent == "." {
		parent = ""
	}
	parentOnDisk := ""
	if parent != "" {
		parentOnDisk = s.shortcutRootOnDisk(parent)
	}
	entries, err := s.syncTree.ReadDir(parentOnDisk)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read shortcut alias parent directory: %w", err)
	}
	candidates := make([]string, 0)
	for _, entry := range entries {
		candidate, found, err := s.shortcutRootIdentityCandidateFromFilesystemEntry(
			parent,
			parentOnDisk,
			normalizedCurrent,
			entry.Name(),
			identity,
		)
		if err != nil {
			return nil, err
		}
		if found {
			candidates = append(candidates, candidate)
		}
	}
	return syncshortcut.UniqueSortedShortcutRootCandidates(candidates), nil
}

// shortcutRootIdentityCandidateFromFilesystemEntry checks one entry of the
// alias's parent, listed at parentOnDisk. A candidate is returned as a stored
// path (NFC, under parent), the form records and the alias's own path use:
// the alias itself, listed under an NFD name, is not a rename of itself
// (R-2.13.2).
func (s *shortcutRoots) shortcutRootIdentityCandidateFromFilesystemEntry(
	parent string,
	parentOnDisk string,
	normalizedCurrent string,
	entryName string,
	identity synctree.FileIdentity,
) (string, bool, error) {
	candidate := namekey.Stored(entryName)
	if parent != "" {
		candidate = path.Join(parent, candidate)
	}
	if candidate == normalizedCurrent {
		return "", false, nil
	}
	onDisk := entryName
	if parentOnDisk != "" {
		onDisk = filepath.Join(parentOnDisk, entryName)
	}
	found, err := s.isFolderAt(onDisk, identity)

	return candidate, found, err
}

// isFolderAt reports whether the entry at onDisk is the folder identity names.
func (s *shortcutRoots) isFolderAt(onDisk string, identity synctree.FileIdentity) (bool, error) {
	state, err := s.syncTree.PathStateNoFollow(onDisk)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("stat shared folder candidate: %w", err)
	}
	if !state.Exists || !state.IsDir {
		return false, nil
	}
	found, err := s.syncTree.IdentityNoFollow(onDisk)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read shared folder candidate identity: %w", err)
	}

	return synctree.SameIdentity(identity, found), nil
}

func (s *shortcutRoots) moveRemoteRenamedShortcutProjection(
	record *syncshortcut.ShortcutRootRecord,
	fromRelativePath string,
	toRelativePath string,
) (syncshortcut.ShortcutRootRecord, bool, error) {
	moveErr := s.moveShortcutRootProjection(fromRelativePath, toRelativePath)
	if moveErr != nil {
		s.logger.Debug("could not move a shared folder's local folder after its shortcut",
			slog.String("old_path", fromRelativePath), slog.String("path", toRelativePath), slog.Any("error", moveErr))
		plan := syncshortcut.PlanShortcutProjectionMoveResult(record, syncshortcut.ShortcutRootLocalResult{Err: moveErr})
		return plan.Next, plan.Changed, nil
	}
	s.logger.Debug("moved a shared folder's local folder after its shortcut",
		slog.String("old_path", fromRelativePath), slog.String("path", toRelativePath))
	identity, identityErr := s.syncTree.IdentityNoFollow(s.shortcutRootOnDisk(toRelativePath))
	plan := syncshortcut.PlanShortcutProjectionMoveResult(record, syncshortcut.ShortcutRootLocalResult{
		Identity: &identity, IdentityErr: identityErr,
	})
	return plan.Next, plan.Changed, nil
}

func (s *shortcutRoots) moveShortcutRootProjection(fromRelativePath string, toRelativePath string) error {
	if fromRelativePath == "" || toRelativePath == "" || fromRelativePath == toRelativePath {
		return nil
	}
	// Both endpoints as spelled on disk: the source, and the destination's
	// existing parents (and an existing destination, a case-only rename).
	fromRelativePath = s.shortcutRootOnDisk(fromRelativePath)
	toRelativePath = s.shortcutRootOnDisk(toRelativePath)
	if err := s.validateShortcutRootProjectionMove(fromRelativePath, toRelativePath); err != nil {
		return err
	}
	toState, err := s.syncTree.PathStateNoFollow(toRelativePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("stating current shortcut alias projection: %w", err)
	}
	if toState.Exists {
		moved, err := s.moveShortcutRootProjectionOntoExistingTarget(fromRelativePath, toRelativePath)
		if err != nil {
			return err
		}
		if moved {
			return nil
		}
		return fmt.Errorf("%w: current shortcut alias projection already exists", synctree.ErrUnsafePath)
	}
	if err := s.syncTree.MkdirAllNoFollow(filepath.Dir(toRelativePath)); err != nil {
		return fmt.Errorf("creating current shortcut alias parent: %w", err)
	}
	if err := s.syncTree.Rename(fromRelativePath, toRelativePath); err != nil {
		return fmt.Errorf("moving shortcut alias projection: %w", err)
	}
	return nil
}

func (s *shortcutRoots) moveShortcutRootProjectionOntoExistingTarget(
	fromRelativePath string,
	toRelativePath string,
) (bool, error) {
	same, sameErr := s.syncTree.SameFile(fromRelativePath, toRelativePath)
	if sameErr != nil {
		return false, fmt.Errorf("comparing shortcut alias projection identity: %w", sameErr)
	}
	if !same {
		return false, nil
	}
	err := s.syncTree.RenameWithTemporarySibling(
		fromRelativePath,
		toRelativePath,
		syncshortcut.ShortcutRootCaseRenameTempInfix,
		syncshortcut.ShortcutRootCaseRenameAttempts,
	)
	switch {
	case errors.Is(err, synctree.ErrSourceNotRemoved):
		// Reached only by a file, which validateShortcutRootProjectionMove refuses; a folder is never linked.
		s.logger.Warn("Moved shortcut alias projection "+toRelativePath+", but could not remove a name it was moved from",
			slog.String("path", toRelativePath), slog.Any("error", err))
	case err != nil:
		return false, fmt.Errorf("moving case-only shortcut alias projection: %w", err)
	}
	return true, nil
}

func (s *shortcutRoots) validateShortcutRootProjectionMove(fromRelativePath string, toRelativePath string) error {
	if err := s.syncTree.ValidateNoSymlinkAncestors(fromRelativePath); err != nil {
		return fmt.Errorf("validating previous shortcut alias projection: %w", err)
	}
	if err := s.syncTree.ValidateNoSymlinkAncestors(filepath.Dir(toRelativePath)); err != nil {
		return fmt.Errorf("validating current shortcut alias parent: %w", err)
	}
	fromState, err := s.syncTree.PathStateNoFollow(fromRelativePath)
	if err != nil {
		return fmt.Errorf("stating previous shortcut alias projection: %w", err)
	}
	if !fromState.Exists || !fromState.IsDir {
		return fmt.Errorf("%w: previous shortcut alias projection is not a directory", synctree.ErrUnsafePath)
	}
	return nil
}

// shortcutRootOnDisk returns a stored (NFC) shortcut-root path as the
// filesystem spells it, for every operation on an entry that may already
// exist (R-2.13.2): on a byte-exact filesystem an alias folder or a parent
// with an NFD name on disk is missing under its stored spelling, and reading
// it as missing deleted the alias online or materialized an empty duplicate
// beside it.
func (s *shortcutRoots) shortcutRootOnDisk(storedPath string) string {
	return s.syncTree.Spelling(filepath.FromSlash(storedPath))
}

func (s *shortcutRoots) finalizeShortcutRootReleaseByBinding(ctx context.Context, ref syncshortcut.ShortcutChildAckRef) error {
	if ref.IsZero() {
		return nil
	}
	records, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return fmt.Errorf("sync: read shortcut roots before child drain release: %w", err)
	}
	var cleanupErr error
	for i := range records {
		record := syncshortcut.NormalizeShortcutRootRecord(&records[i])
		if !ref.Matches(&record) || !syncshortcut.ShortcutRootStateAwaitsReleaseCleanup(record.State) {
			continue
		}
		next, recordChanged, recordErr := s.finalizeShortcutRootReleaseRecord(&record)
		if recordChanged {
			if _, err := s.recordRootChange(ctx, &record, &next); err != nil {
				return err
			}
		}
		if recordErr != nil {
			cleanupErr = recordErr
		}
	}
	if cleanupErr != nil {
		return fmt.Errorf("sync: release shortcut root projection: %w", cleanupErr)
	}
	return nil
}

func (s *shortcutRoots) finalizeShortcutRootReleaseRecord(
	record *syncshortcut.ShortcutRootRecord,
) (syncshortcut.ShortcutRootRecord, bool, error) {
	normalized := syncshortcut.NormalizeShortcutRootRecord(record)
	if !syncshortcut.ShortcutRootStateAwaitsReleaseCleanup(normalized.State) {
		return normalized, false, nil
	}
	result := s.removeShortcutRootProjection(normalized.RelativeLocalPath)
	if result.NotEmpty {
		// The child released its tree before acknowledging, so something
		// arrived since; the child, which owns that content, runs again.
		s.logger.Debug("removed shared folder's local folder is not empty; its final sync runs again",
			slog.String("path", normalized.RelativeLocalPath))
	}
	plan := syncshortcut.PlanShortcutRootReleaseCleanup(&normalized, result)
	return plan.Record, plan.Changed, plan.Err
}

// removeShortcutRootProjection removes a removed shared folder's alias root
// once the child's final drain has taken its content out by the local delete
// rule (engine_shortcut_release.go). The root goes only as an empty
// directory: this engine never walks a tree it does not sync, and a root that
// still holds something is the child's to release.
func (s *shortcutRoots) removeShortcutRootProjection(relativeLocalPath string) syncshortcut.ShortcutRootReleaseResult {
	relativePath, ok := syncshortcut.CleanShortcutRootRelativePath(relativeLocalPath)
	if !ok {
		return syncshortcut.ShortcutRootReleaseResult{
			Err: fmt.Errorf("%w: the shared folder's local path leaves the sync folder", synctree.ErrUnsafePath),
		}
	}
	relativePath = s.shortcutRootOnDisk(relativePath)
	if err := s.syncTree.ValidateNoSymlinkAncestors(relativePath); err != nil {
		return syncshortcut.ShortcutRootReleaseResult{Err: fmt.Errorf("checking the removed shared folder's local folder: %w", err)}
	}
	state, err := s.syncTree.PathStateNoFollow(relativePath)
	if err != nil {
		return syncshortcut.ShortcutRootReleaseResult{Err: fmt.Errorf("reading the removed shared folder's local folder: %w", err)}
	}
	if !state.Exists {
		return syncshortcut.ShortcutRootReleaseResult{}
	}
	if !state.IsDir {
		return syncshortcut.ShortcutRootReleaseResult{
			Err: fmt.Errorf("%w: the shared folder's local path is not a directory", synctree.ErrUnsafePath),
		}
	}
	if notEmpty, err := s.shortcutRootHoldsEntries(relativePath); err != nil || notEmpty {
		return syncshortcut.ShortcutRootReleaseResult{NotEmpty: notEmpty, Err: err}
	}
	removeErr := s.syncTree.RemoveEmptyDirNoFollow(relativePath)
	if removeErr == nil {
		return syncshortcut.ShortcutRootReleaseResult{}
	}
	// An entry that arrived after the check refuses the removal; that is the
	// child's again, not a blocked cleanup.
	if notEmpty, err := s.shortcutRootHoldsEntries(relativePath); err == nil && notEmpty {
		return syncshortcut.ShortcutRootReleaseResult{NotEmpty: true}
	}

	return syncshortcut.ShortcutRootReleaseResult{Err: fmt.Errorf("removing the removed shared folder's local folder: %w", removeErr)}
}

// shortcutRootHoldsEntries reports whether the alias root at its on-disk
// spelling holds any entry.
func (s *shortcutRoots) shortcutRootHoldsEntries(onDisk string) (bool, error) {
	empty, err := s.syncTree.DirEmptyNoFollow(onDisk)
	if err != nil {
		return false, fmt.Errorf("reading the removed shared folder's local folder: %w", err)
	}

	return !empty, nil
}
