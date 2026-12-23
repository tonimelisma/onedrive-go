package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"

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
// may be about to follow its own shortcut elsewhere. What still waits when a
// round moved nothing on (two folders that swapped names) is recorded as
// blocked.
func (s *shortcutRoots) reconcileRootsInTurn(
	ctx context.Context, records []syncshortcut.ShortcutRootRecord, localRows []syncdomain.LocalStateRow,
) (changed bool, newlyBlocked []shortcutRootCleanupBlockedReport, err error) {
	for pending := records; len(pending) > 0; {
		var waiting []syncshortcut.ShortcutRootRecord
		for i := range pending {
			if s.pathHeldByAnotherRoot(&pending[i], records) {
				waiting = append(waiting, pending[i])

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
		for i := range waiting {
			plan := syncshortcut.PlanShortcutRootPathHeldByAnother(&waiting[i])
			if !plan.Changed {
				continue
			}
			stored, recordErr := s.recordRootChange(ctx, &waiting[i], []syncshortcut.ShortcutRootRecord{plan.Next})
			if recordErr != nil {
				return false, nil, recordErr
			}
			changed = changed || stored
		}

		break
	}

	return changed, newlyBlocked, nil
}

// pathHeldByAnotherRoot reports whether the folder at record's path is the
// local folder another record remembers as its own.
func (s *shortcutRoots) pathHeldByAnotherRoot(
	record *syncshortcut.ShortcutRootRecord, records []syncshortcut.ShortcutRootRecord,
) bool {
	if syncshortcut.ShortcutRootCompleteOmissionKeepsState(record.State) ||
		syncshortcut.ShortcutRootExcludedByContentFilter(s.contentFilter, record.RelativeLocalPath) {
		return false
	}
	atPath := s.observeShortcutRootLocalState(record).Identity
	if atPath == nil || (record.LocalRootIdentity != nil && synctree.SameIdentity(*atPath, *record.LocalRootIdentity)) {
		return false
	}

	return slices.ContainsFunc(records, func(other syncshortcut.ShortcutRootRecord) bool {
		return other.BindingItemID != record.BindingItemID && other.LocalRootIdentity != nil &&
			synctree.SameIdentity(*atPath, *other.LocalRootIdentity)
	})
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
	stored, err = s.recordRootChange(ctx, record, step.records)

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
	ctx context.Context, before *syncshortcut.ShortcutRootRecord, after []syncshortcut.ShortcutRootRecord,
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

// logRootChange logs what one shared folder's record became; no record
// left means it is forgotten.
func (s *shortcutRoots) logRootChange(before *syncshortcut.ShortcutRootRecord, after []syncshortcut.ShortcutRootRecord) {
	if len(after) == 0 {
		s.logger.Debug("shared folder forgotten",
			slog.String("binding_id", before.BindingItemID),
			slog.String("path", before.RelativeLocalPath),
			slog.String("from", string(before.State)),
		)
	}
	for i := range after {
		s.logger.Debug("shared folder state changed",
			slog.String("binding_id", after[i].BindingItemID),
			slog.String("path", after[i].RelativeLocalPath),
			slog.String("old_path", before.RelativeLocalPath),
			slog.String("from", string(before.State)),
			slog.String("to", string(after[i].State)),
			slog.String("detail", after[i].BlockedDetail),
		)
	}
}

type shortcutRootLocalReconcileStep struct {
	records           []syncshortcut.ShortcutRootRecord
	changed           bool
	releaseCleanupErr error
}

func (s *shortcutRoots) reconcileShortcutRootLocalStateRecord(
	ctx context.Context,
	record *syncshortcut.ShortcutRootRecord,
	localRows []syncdomain.LocalStateRow,
) (shortcutRootLocalReconcileStep, error) {
	if record == nil {
		return shortcutRootLocalReconcileStep{}, nil
	}
	normalized := syncshortcut.NormalizeShortcutRootRecord(record)
	// A removed shortcut the user's filters exclude has no child run to
	// drain it; it is finished here, its folder left as it is.
	if syncshortcut.ShortcutRootExcludedByContentFilter(s.contentFilter, normalized.RelativeLocalPath) {
		if next, changed := syncshortcut.PlanExcludedRetiringShortcutRoot(&normalized); changed {
			return shortcutRootLocalReconcileStep{records: next, changed: true}, nil
		}
	}
	if syncshortcut.ShortcutRootStateAwaitsReleaseCleanup(normalized.State) {
		next, changed, err := s.finalizeShortcutRootReleaseRecord(&normalized)
		return shortcutRootLocalReconcileStep{
			records:           next,
			changed:           changed,
			releaseCleanupErr: err,
		}, nil
	}
	next, keep, changed, err := s.reconcileShortcutRootRecord(ctx, record, localRows)
	if err != nil {
		return shortcutRootLocalReconcileStep{}, err
	}
	step := shortcutRootLocalReconcileStep{changed: changed}
	if keep {
		step.records = append(step.records, next)
	}
	return step, nil
}

func (s *shortcutRoots) reconcileShortcutRootRecord(
	ctx context.Context,
	record *syncshortcut.ShortcutRootRecord,
	localRows []syncdomain.LocalStateRow,
) (syncshortcut.ShortcutRootRecord, bool, bool, error) {
	if record == nil {
		return syncshortcut.ShortcutRootRecord{}, false, false, nil
	}
	normalized := syncshortcut.NormalizeShortcutRootRecord(record)
	switch normalized.State {
	case "",
		syncshortcut.ShortcutRootStateActive,
		syncshortcut.ShortcutRootStateTargetUnavailable,
		syncshortcut.ShortcutRootStateLocalRootUnavailable,
		syncshortcut.ShortcutRootStateBlockedPath,
		syncshortcut.ShortcutRootStateOwnFolderLeaving,
		syncshortcut.ShortcutRootStateRenameAmbiguous,
		syncshortcut.ShortcutRootStateAliasMutationBlocked,
		syncshortcut.ShortcutRootStateDuplicateTarget:
	case syncshortcut.ShortcutRootStateRemovedFinalDrain,
		syncshortcut.ShortcutRootStateSamePathReplacementWaiting:
		return s.reconcileRetiringShortcutRootLocalState(&normalized)
	case syncshortcut.ShortcutRootStateRemovedReleasePending,
		syncshortcut.ShortcutRootStateRemovedCleanupBlocked,
		syncshortcut.ShortcutRootStateRemovedChildCleanupPending:
		return normalized, true, false, nil
	}
	// A shortcut the user's filters exclude is not touched: no folder is
	// made for it, a folder already there is left alone, and its alias is
	// never renamed or deleted on OneDrive from what the local side shows.
	if syncshortcut.ShortcutRootExcludedByContentFilter(s.contentFilter, normalized.RelativeLocalPath) {
		return normalized, true, false, nil
	}
	observation := s.observeShortcutRootLocalState(&normalized)
	if normalized.LocalRootIdentity == nil && observation.Identity != nil {
		observation.Occupant, observation.IdentityErr = s.occupantAt(ctx, observation.RelativePath, *observation.Identity)
	}
	plan := syncshortcut.PlanShortcutRootLocalObservation(&normalized, &observation)
	switch plan.Action {
	case syncshortcut.ShortcutRootLocalKeepRecord:
		return plan.Next, plan.Keep, plan.Changed, nil
	case syncshortcut.ShortcutRootLocalMaterializeRoot:
		return s.materializeShortcutRoot(&normalized, observation.RelativePath)
	case syncshortcut.ShortcutRootLocalDropRecord,
		syncshortcut.ShortcutRootLocalMutateAlias,
		syncshortcut.ShortcutRootLocalMoveProjection:
		return plan.Next, plan.Keep, plan.Changed, nil
	case syncshortcut.ShortcutRootLocalNoop:
	}
	relativePath := observation.RelativePath
	return s.reconcileMissingMaterializedShortcutRoot(ctx, &normalized, relativePath, localRows)
}

func (s *shortcutRoots) reconcileRetiringShortcutRootLocalState(
	record *syncshortcut.ShortcutRootRecord,
) (syncshortcut.ShortcutRootRecord, bool, bool, error) {
	if record == nil {
		return syncshortcut.ShortcutRootRecord{}, false, false, nil
	}
	observation := s.observeShortcutRootLocalState(record)
	plan := syncshortcut.PlanRetiringShortcutRootLocalObservation(record, &observation)
	return plan.Next, plan.Keep, plan.Changed, nil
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

// occupantAt says what the folder at a shared folder's path is, when none is
// recorded as the shared one's.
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
) (syncshortcut.ShortcutRootRecord, bool, bool, error) {
	if record == nil {
		return syncshortcut.ShortcutRootRecord{}, false, false, nil
	}
	// Existing parents are addressed as spelled on disk; the folder itself,
	// new, gets the stored name. It and any parent it needs are folders in
	// the user's tree, like any other the sync tree creates (R-5.10.2). The
	// folder adopts no entry it did not make (R-2.12.10): another entry at
	// the name blocks the alias's path (synctree.ErrTargetExists).
	onDisk, createErr := s.syncTree.MkdirExact(s.shortcutRootOnDisk(relativePath))
	if createErr != nil {
		s.logger.Debug("could not make a shared folder's local folder",
			slog.String("path", relativePath), slog.Any("error", createErr))
		plan := syncshortcut.PlanShortcutRootMaterializeResult(record, syncshortcut.ShortcutRootMaterializeResult{CreateErr: createErr})
		return plan.Next, plan.Keep, plan.Changed, nil
	}
	identity, identityErr := s.syncTree.IdentityNoFollow(onDisk)
	plan := syncshortcut.PlanShortcutRootMaterializeResult(record, syncshortcut.ShortcutRootMaterializeResult{
		Identity: &identity, IdentityErr: identityErr,
	})
	return plan.Next, plan.Keep, plan.Changed, nil
}

func (s *shortcutRoots) reconcileMissingMaterializedShortcutRoot(
	ctx context.Context,
	record *syncshortcut.ShortcutRootRecord,
	relativePath string,
	localRows []syncdomain.LocalStateRow,
) (syncshortcut.ShortcutRootRecord, bool, bool, error) {
	if record == nil || record.LocalRootIdentity == nil {
		return syncshortcut.ShortcutRootRecord{}, false, false, nil
	}
	candidates, candidateErr := s.shortcutRootIdentityCandidates(relativePath, *record.LocalRootIdentity, localRows)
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
) (syncshortcut.ShortcutRootRecord, bool, bool, error) {
	if record == nil || plan == nil {
		return syncshortcut.ShortcutRootRecord{}, false, false, nil
	}
	switch plan.Action {
	case syncshortcut.ShortcutRootMissingAliasMoveProjection:
		return s.moveRemoteRenamedShortcutProjection(record, plan.FromRelativePath, plan.ToRelativePath)
	case syncshortcut.ShortcutRootMissingAliasDelete:
		result := syncshortcut.ShortcutRootAliasMutationResult{
			MutationErr: s.applyShortcutAliasMutation(ctx, plan.Mutation),
		}
		s.logAliasMutationFailure(record, result.MutationErr)
		resultPlan := syncshortcut.PlanMissingAliasDeleteResult(record, result)
		return resultPlan.Next, resultPlan.Keep, resultPlan.Changed, nil
	case syncshortcut.ShortcutRootMissingAliasRename:
		result := syncshortcut.ShortcutRootAliasMutationResult{
			MutationErr: s.applyShortcutAliasMutation(ctx, plan.Mutation),
		}
		if result.MutationErr == nil {
			identity, identityErr := s.syncTree.IdentityNoFollow(s.shortcutRootOnDisk(plan.CandidatePath))
			result.Identity = &identity
			result.IdentityErr = identityErr
		}
		s.logAliasMutationFailure(record, result.MutationErr)
		resultPlan := syncshortcut.PlanMissingAliasRenameResult(record, plan.CandidatePath, result)
		return resultPlan.Next, resultPlan.Keep, resultPlan.Changed, nil
	case syncshortcut.ShortcutRootMissingAliasRenameAmbiguous:
		return plan.Next, plan.Keep, plan.Changed, nil
	case syncshortcut.ShortcutRootMissingAliasNoop:
		return *record, true, false, nil
	case syncshortcut.ShortcutRootLocalMaterializeRoot:
		return *record, true, false, nil
	default:
		return *record, true, false, nil
	}
}

func (s *shortcutRoots) logAliasMutationFailure(record *syncshortcut.ShortcutRootRecord, err error) {
	if err == nil {
		return
	}
	s.logger.Debug("could not change a shared-folder shortcut on OneDrive; it stays blocked",
		slog.String("path", record.RelativeLocalPath), slog.Any("error", err))
}

func (s *shortcutRoots) shortcutRootIdentityCandidates(
	relativePath string,
	identity synctree.FileIdentity,
	localRows []syncdomain.LocalStateRow,
) ([]string, error) {
	candidates := syncshortcut.ShortcutRootIdentityCandidatesFromLocalState(relativePath, identity, localRows)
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
	if s == nil || s.syncTree == nil {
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
	state, err := s.syncTree.PathStateNoFollow(onDisk)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("stat shortcut alias rename candidate: %w", err)
	}
	if !state.Exists || !state.IsDir {
		return "", false, nil
	}
	candidateIdentity, err := s.syncTree.IdentityNoFollow(onDisk)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", false, nil
		}
		return "", false, fmt.Errorf("read shortcut alias rename candidate identity: %w", err)
	}
	if !synctree.SameIdentity(identity, candidateIdentity) {
		return "", false, nil
	}
	return candidate, true, nil
}

func (s *shortcutRoots) moveRemoteRenamedShortcutProjection(
	record *syncshortcut.ShortcutRootRecord,
	fromRelativePath string,
	toRelativePath string,
) (syncshortcut.ShortcutRootRecord, bool, bool, error) {
	if record == nil {
		return syncshortcut.ShortcutRootRecord{}, false, false, nil
	}
	moveErr := s.moveShortcutRootProjection(fromRelativePath, toRelativePath)
	if moveErr != nil {
		s.logger.Debug("could not move a shared folder's local folder after its shortcut",
			slog.String("old_path", fromRelativePath), slog.String("path", toRelativePath), slog.Any("error", moveErr))
		plan := syncshortcut.PlanShortcutProjectionMoveResult(record, syncshortcut.ShortcutRootProjectionMoveResult{MoveErr: moveErr})
		return plan.Next, plan.Keep, plan.Changed, nil
	}
	s.logger.Debug("moved a shared folder's local folder after its shortcut",
		slog.String("old_path", fromRelativePath), slog.String("path", toRelativePath))
	identity, identityErr := s.syncTree.IdentityNoFollow(s.shortcutRootOnDisk(toRelativePath))
	plan := syncshortcut.PlanShortcutProjectionMoveResult(record, syncshortcut.ShortcutRootProjectionMoveResult{
		Identity: &identity, IdentityErr: identityErr,
	})
	return plan.Next, plan.Keep, plan.Changed, nil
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

func (s *shortcutRoots) releaseShortcutRootProjectionAfterDrain(ctx context.Context, ack syncshortcut.ShortcutChildDrainAck) error {
	if s == nil || s.store == nil || ack.Ref.IsZero() {
		return nil
	}
	return s.finalizeShortcutRootReleaseByBinding(ctx, ack.Ref)
}

func (s *shortcutRoots) finalizeShortcutRootReleaseByBinding(ctx context.Context, ref syncshortcut.ShortcutChildAckRef) error {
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
			if _, err := s.recordRootChange(ctx, &record, next); err != nil {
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
) ([]syncshortcut.ShortcutRootRecord, bool, error) {
	if record == nil {
		return nil, false, nil
	}
	normalized := syncshortcut.NormalizeShortcutRootRecord(record)
	if !syncshortcut.ShortcutRootStateAwaitsReleaseCleanup(normalized.State) {
		return []syncshortcut.ShortcutRootRecord{normalized}, false, nil
	}
	result := s.removeShortcutRootProjection(normalized.RelativeLocalPath)
	if result.NotEmpty {
		// The child released its tree before acknowledging, so something
		// arrived since; the child, which owns that content, runs again.
		s.logger.Debug("removed shared folder's local folder is not empty; its final sync runs again",
			slog.String("path", normalized.RelativeLocalPath))
	}
	plan := syncshortcut.PlanShortcutRootReleaseCleanup(&normalized, result)
	return plan.Records, plan.Changed, plan.Err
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
