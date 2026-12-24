package syncshortcut

import (
	"errors"
	"fmt"
	"path"
	"syscall"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// This file is the deterministic core for local shortcut alias lifecycle
// decisions. It must not perform filesystem, Graph, SQLite, logging, clock, or
// goroutine work; engine shell code feeds it observations and effect outcomes.
type shortcutRootLocalAction string

const (
	ShortcutRootLocalNoop            shortcutRootLocalAction = "noop"
	ShortcutRootLocalKeepRecord      shortcutRootLocalAction = "keepRecord"
	ShortcutRootLocalMaterializeRoot shortcutRootLocalAction = "materializeRoot"
	ShortcutRootLocalRenameAlias     shortcutRootLocalAction = "renameAlias"
	ShortcutRootLocalDeleteAlias     shortcutRootLocalAction = "deleteAlias"
	ShortcutRootLocalMoveProjection  shortcutRootLocalAction = "moveProjection"
)

// ShortcutRootOccupant is what a folder found at a shared folder's path is,
// when it is not the one recorded as the shared folder's.
type ShortcutRootOccupant int

const (
	// ShortcutRootOccupantTakeable is an empty folder, as a create that crashed
	// before it was recorded leaves it, or any folder while the drive has never
	// synced this sync folder: a rebuilt store finds the shared folder's files.
	ShortcutRootOccupantTakeable ShortcutRootOccupant = iota
	// ShortcutRootOccupantLeaving is the drive's own folder at the place it was
	// synced at. The shortcut has its name on OneDrive, so it is not there
	// any more, and the drive's own sync takes it away here.
	ShortcutRootOccupantLeaving
	// ShortcutRootOccupantOther is any other folder.
	ShortcutRootOccupantOther
)

type ShortcutRootLocalObservation struct {
	RelativePath   string
	RelativePathOK bool
	SymlinkErr     error
	PathState      synctree.PathState
	PathErr        error
	Identity       *synctree.FileIdentity
	IdentityErr    error
	Occupant       ShortcutRootOccupant
	Candidates     []string
	CandidateErr   error
}

type ShortcutRootLocalPlan struct {
	Action           shortcutRootLocalAction
	Mutation         ShortcutAliasMutation
	FromRelativePath string
	ToRelativePath   string
	CandidatePath    string
	Next             ShortcutRootRecord
	Changed          bool
}

// ShortcutRootLocalResult is what an effect on a shared folder's local folder
// or on its shortcut came to: Err when the effect itself failed, otherwise the
// identity of the folder it left.
type ShortcutRootLocalResult struct {
	Err         error
	Identity    *synctree.FileIdentity
	IdentityErr error
}

// keepShortcutRoot is the plan that keeps the root and makes next its record.
//
//nolint:gocritic // next is the record the caller has just built, handed over.
func keepShortcutRoot(before *ShortcutRootRecord, next ShortcutRootRecord) ShortcutRootLocalPlan {
	return ShortcutRootLocalPlan{
		Action:  ShortcutRootLocalKeepRecord,
		Next:    next,
		Changed: !shortcutRootRecordsEqual(before, &next),
	}
}

// planUnusableShortcutRootPath is the plan for a local path that cannot be
// looked at; ok is false when it can.
func planUnusableShortcutRootPath(
	record *ShortcutRootRecord, observation *ShortcutRootLocalObservation,
) (plan ShortcutRootLocalPlan, ok bool) {
	switch {
	case !observation.RelativePathOK:
		return keepShortcutRoot(record,
			planShortcutRootBlocked(record, "the shared folder's local path leaves the sync folder")), true
	case observation.SymlinkErr != nil:
		return keepShortcutRoot(record, planShortcutRootPathError(record, observation.SymlinkErr)), true
	case observation.PathErr != nil:
		return keepShortcutRoot(record, planShortcutRootPathError(record, observation.PathErr)), true
	default:
		return ShortcutRootLocalPlan{}, false
	}
}

// planShortcutRootResult is the plan after an effect that worked: ready makes
// the record of the folder it left, which waits as unavailable while that
// folder cannot be identified.
func planShortcutRootResult(
	record *ShortcutRootRecord, result ShortcutRootLocalResult,
	ready func(record *ShortcutRootRecord, identity synctree.FileIdentity) ShortcutRootRecord,
) ShortcutRootLocalPlan {
	switch {
	case result.IdentityErr != nil:
		return keepShortcutRoot(record, planShortcutRootUnavailable(record, result.IdentityErr.Error()))
	case result.Identity == nil:
		return keepShortcutRoot(record,
			planShortcutRootUnavailable(record, "the shared folder's local folder could not be identified"))
	default:
		return keepShortcutRoot(record, ready(record, *result.Identity))
	}
}

func PlanShortcutRootLocalObservation(
	record *ShortcutRootRecord,
	observation *ShortcutRootLocalObservation,
) ShortcutRootLocalPlan {
	normalized := NormalizeShortcutRootRecord(record)
	if plan, unusable := planUnusableShortcutRootPath(&normalized, observation); unusable {
		return plan
	}
	if observation.PathState.Exists {
		switch {
		case !observation.PathState.IsDir:
			return keepShortcutRoot(&normalized,
				planShortcutRootBlocked(&normalized, "the shared folder's local path is not a directory"))
		case observation.IdentityErr != nil:
			return keepShortcutRoot(&normalized, planShortcutRootUnavailable(&normalized, observation.IdentityErr.Error()))
		case observation.Identity != nil:
			return keepShortcutRoot(&normalized, planShortcutRootFolderFound(&normalized, *observation.Identity, observation.Occupant))
		}
	}
	action := ShortcutRootLocalNoop
	if normalized.LocalRootIdentity == nil {
		action = ShortcutRootLocalMaterializeRoot
	}

	return ShortcutRootLocalPlan{Action: action, Next: normalized}
}

// PlanShortcutRootPathHeldByAnother is the record of a shared folder whose
// path is taken by another shared folder's own local folder. It waits as it
// is, its own folder and that folder's paths kept: taking the other folder
// over would sync one shared folder's files into the other.
func PlanShortcutRootPathHeldByAnother(record *ShortcutRootRecord) ShortcutRootLocalPlan {
	normalized := NormalizeShortcutRootRecord(record)

	return keepShortcutRoot(&normalized, planShortcutRootPathHeldByAnother(&normalized))
}

func planShortcutRootPathHeldByAnother(record *ShortcutRootRecord) ShortcutRootRecord {
	return plannedShortcutRootTransition(record,
		shortcutRootEventPathHeldByAnother, ShortcutRootStateOtherFolderLeaving, "")
}

// RemovedShortcutRootsFirst is records with the removed shared folders before
// the others, both in their order.
func RemovedShortcutRootsFirst(records []ShortcutRootRecord) []ShortcutRootRecord {
	ordered := make([]ShortcutRootRecord, 0, len(records))
	for _, removed := range []bool{true, false} {
		for i := range records {
			if ShortcutRootCompleteOmissionKeepsState(records[i].State) == removed {
				ordered = append(ordered, records[i])
			}
		}
	}

	return ordered
}

// ShortcutRootWaitsInACycle reports whether the shared folder binding waits, by
// way of the ones waitsFor says it waits for, for itself: none of them can move
// first.
func ShortcutRootWaitsInACycle(binding string, waitsFor map[string]string) bool {
	next, waits := waitsFor[binding]
	for range waitsFor {
		if !waits || next == binding {
			break
		}
		next, waits = waitsFor[next]
	}

	return waits && next == binding
}

// ShortcutRootSetAsidePath is the attempt-th temporary name for the local
// folder at from, in the same folder.
func ShortcutRootSetAsidePath(from string, attempt int) string {
	name := ShortcutRootSetAsideName
	if attempt > 0 {
		name = fmt.Sprintf("%s-%d", name, attempt)
	}

	return path.Join(path.Dir(from), name)
}

// PlanShortcutRootSetAside is record remembering that its local folder may be at
// the temporary name setAside. It is forgotten with the other old paths once the
// folder is at its own.
func PlanShortcutRootSetAside(record *ShortcutRootRecord, setAside string) ShortcutRootRecord {
	next := NormalizeShortcutRootRecord(record)
	next.ProtectedPaths = appendUniqueProtectedRootPaths(next.ProtectedPaths, setAside)

	return next
}

// PlanRetiringShortcutRoot is the next record of a removed shared folder
// that waits for its final drain. While its local folder is there it waits. A
// folder found elsewhere, one that had not followed its shortcut's last rename
// or that the user moved, is drained where it is. Once the user has deleted it
// there is nothing left to drain, and only its sync data is cleaned up:
// another folder at its path is not its own.
func PlanRetiringShortcutRoot(
	record *ShortcutRootRecord,
	observation *ShortcutRootLocalObservation,
) (ShortcutRootRecord, bool) {
	normalized := NormalizeShortcutRootRecord(record)
	next := normalized
	switch plan, unusable := planUnusableShortcutRootPath(&normalized, observation); {
	case unusable:
		next = plan.Next
	case ShortcutRootFolderAtItsPath(&normalized, observation), observation.IdentityErr != nil,
		observation.CandidateErr != nil, len(observation.Candidates) > 1:
	case len(observation.Candidates) == 1:
		next.RelativeLocalPath = observation.Candidates[0]
		next.ProtectedPaths = appendUniqueProtectedRootPaths(next.ProtectedPaths, next.RelativeLocalPath)
	case observation.PathState.Exists && !observation.PathState.IsDir:
		next = planShortcutRootCleanupBlocked(&normalized, errors.New("the shared folder's local path is not a directory"))
	default:
		return planShortcutRootGone(&normalized, shortcutRootEventLocalCopyDeleted), true
	}

	return next, !shortcutRootRecordsEqual(&normalized, &next)
}

// ShortcutRootFolderAtItsPath reports whether the folder observed at record's
// path is the shared folder's own.
func ShortcutRootFolderAtItsPath(record *ShortcutRootRecord, observation *ShortcutRootLocalObservation) bool {
	return record.LocalRootIdentity != nil && observation.Identity != nil &&
		synctree.SameIdentity(*record.LocalRootIdentity, *observation.Identity)
}

func PlanMissingMaterializedShortcutRootObservation(
	record *ShortcutRootRecord,
	observation *ShortcutRootLocalObservation,
) ShortcutRootLocalPlan {
	if observation.CandidateErr != nil {
		normalized := NormalizeShortcutRootRecord(record)

		return keepShortcutRoot(&normalized, planShortcutRootUnavailable(&normalized, observation.CandidateErr.Error()))
	}

	return planMissingMaterializedShortcutRoot(record, observation.RelativePath, observation.Candidates)
}

func planShortcutRootPathError(record *ShortcutRootRecord, err error) ShortcutRootRecord {
	if errors.Is(err, synctree.ErrUnsafePath) ||
		errors.Is(err, syscall.ENOTDIR) ||
		errors.Is(err, synctree.ErrTargetExists) {
		return planShortcutRootBlocked(record, err.Error())
	}
	return planShortcutRootUnavailable(record, err.Error())
}

func PlanShortcutRootMaterializeResult(record *ShortcutRootRecord, result ShortcutRootLocalResult) ShortcutRootLocalPlan {
	normalized := NormalizeShortcutRootRecord(record)
	if result.Err != nil {
		return keepShortcutRoot(&normalized, planShortcutRootPathError(&normalized, result.Err))
	}

	return planShortcutRootResult(&normalized, result, planShortcutRootMaterialized)
}

func PlanShortcutProjectionMoveResult(record *ShortcutRootRecord, result ShortcutRootLocalResult) ShortcutRootLocalPlan {
	normalized := NormalizeShortcutRootRecord(record)
	if result.Err != nil {
		return keepShortcutRoot(&normalized, planShortcutRootBlocked(&normalized, result.Err.Error()))
	}

	return planShortcutRootResult(&normalized, result, planShortcutProjectionMoveSuccess)
}

func planShortcutRootBlocked(record *ShortcutRootRecord, detail string) ShortcutRootRecord {
	return plannedShortcutRootTransition(record,
		shortcutRootEventLocalPathBlocked,
		ShortcutRootStateBlockedPath,
		detail,
	)
}

func planShortcutRootUnavailable(record *ShortcutRootRecord, detail string) ShortcutRootRecord {
	return plannedShortcutRootTransition(record,
		shortcutRootEventLocalPathBlocked,
		ShortcutRootStateLocalRootUnavailable,
		detail,
	)
}

func planShortcutRootAliasMutationFailure(record *ShortcutRootRecord, err error) ShortcutRootRecord {
	return plannedShortcutRootTransition(record,
		shortcutRootEventAliasMutationFailed,
		ShortcutRootStateAliasMutationBlocked,
		err.Error(),
	)
}

// planShortcutRootFolderFound is the record once a folder was found at its
// path. A shared folder takes no folder that may be another one for its own:
// what that one lacks would be deleted for everyone the folder is shared with,
// and what it holds uploaded to them (R-2.4.22). It waits.
func planShortcutRootFolderFound(
	record *ShortcutRootRecord, found synctree.FileIdentity, occupant ShortcutRootOccupant,
) ShortcutRootRecord {
	switch {
	case record.LocalRootIdentity != nil && synctree.SameIdentity(*record.LocalRootIdentity, found):
		return planShortcutRootLocalReady(record, found)
	case occupant == ShortcutRootOccupantLeaving:
		return plannedShortcutRootTransition(record,
			shortcutRootEventOwnFolderFound, ShortcutRootStateOwnFolderLeaving, "")
	case record.LocalRootIdentity != nil:
		return planShortcutRootBlocked(record,
			"another folder is where the shared folder's local folder was; move it away to go on")
	case occupant == ShortcutRootOccupantOther:
		return planShortcutRootBlocked(record,
			"a folder of yours is at the shared folder's local path; move or rename it to go on")
	default:
		return planShortcutRootLocalReady(record, found)
	}
}

// planShortcutRootLocalReady is the record whose own folder is at its path.
// One already known to be its folder can be nowhere else, so the other paths
// it might have been at are given back to the parent drive.
func planShortcutRootLocalReady(record *ShortcutRootRecord, identity synctree.FileIdentity) ShortcutRootRecord {
	next := *record
	if record.LocalRootIdentity != nil {
		next.ProtectedPaths = protectedPathsForShortcutRoot(record.RelativeLocalPath, nil)
	}
	next.LocalRootIdentity = &identity
	if next.State == ShortcutRootStateBlockedPath ||
		next.State == ShortcutRootStateOwnFolderLeaving ||
		next.State == ShortcutRootStateOtherFolderLeaving ||
		next.State == ShortcutRootStateRenameAmbiguous ||
		next.State == ShortcutRootStateAliasMutationBlocked {
		next = plannedShortcutRootTransition(&next,
			shortcutRootEventLocalRootReady,
			ShortcutRootStateActive,
			"",
		)
	}
	return next
}

func planShortcutRootMaterialized(record *ShortcutRootRecord, identity synctree.FileIdentity) ShortcutRootRecord {
	next := *record
	next = plannedShortcutRootTransition(&next,
		shortcutRootEventLocalRootReady,
		ShortcutRootStateActive,
		"",
	)
	next.LocalRootIdentity = &identity
	next.ProtectedPaths = protectedPathsForShortcutRoot(next.RelativeLocalPath, next.ProtectedPaths)
	return next
}

func planMissingMaterializedShortcutRoot(
	record *ShortcutRootRecord,
	relativePath string,
	candidates []string,
) ShortcutRootLocalPlan {
	normalized := NormalizeShortcutRootRecord(record)
	if previousPath, ok := PreviousProtectedProjectionCandidate(&normalized, candidates); ok {
		return ShortcutRootLocalPlan{
			Action:           ShortcutRootLocalMoveProjection,
			FromRelativePath: previousPath,
			ToRelativePath:   relativePath,
		}
	}
	switch len(candidates) {
	case 0:
		return ShortcutRootLocalPlan{
			Action: ShortcutRootLocalDeleteAlias,
			Mutation: ShortcutAliasMutation{
				Kind:          ShortcutAliasMutationDelete,
				BindingItemID: normalized.BindingItemID,
			},
		}
	case 1:
		alias := path.Base(candidates[0])
		return ShortcutRootLocalPlan{
			Action:        ShortcutRootLocalRenameAlias,
			CandidatePath: candidates[0],
			Mutation: ShortcutAliasMutation{
				Kind:              ShortcutAliasMutationRename,
				BindingItemID:     normalized.BindingItemID,
				RelativeLocalPath: candidates[0],
				LocalAlias:        alias,
			},
		}
	default:
		next := plannedShortcutRootTransition(&normalized,
			shortcutRootEventAliasRenameAmbiguous,
			ShortcutRootStateRenameAmbiguous,
			"more than one renamed folder could be this shared folder",
		)
		next.ProtectedPaths = appendUniqueProtectedRootPaths(next.ProtectedPaths, candidates...)
		return ShortcutRootLocalPlan{
			Action:  ShortcutRootLocalKeepRecord,
			Next:    next,
			Changed: true,
		}
	}
}

func PlanMissingAliasDeleteResult(record *ShortcutRootRecord, mutationErr error) ShortcutRootLocalPlan {
	if mutationErr != nil {
		return keepShortcutRoot(record, planShortcutRootAliasMutationFailure(record, mutationErr))
	}

	return keepShortcutRoot(record, planShortcutRootGone(record, shortcutRootEventLocalCopyDeleted))
}

func PlanMissingAliasRenameResult(
	record *ShortcutRootRecord,
	candidatePath string,
	result ShortcutRootLocalResult,
) ShortcutRootLocalPlan {
	if result.Err != nil {
		next := planShortcutRootAliasMutationFailure(record, result.Err)
		next.ProtectedPaths = appendUniqueProtectedRootPaths(next.ProtectedPaths, candidatePath)

		return keepShortcutRoot(record, next)
	}

	return planShortcutRootResult(record, result,
		func(record *ShortcutRootRecord, identity synctree.FileIdentity) ShortcutRootRecord {
			return planMissingAliasRenameSuccess(record, candidatePath, identity)
		})
}

func planMissingAliasRenameSuccess(
	record *ShortcutRootRecord,
	candidatePath string,
	identity synctree.FileIdentity,
) ShortcutRootRecord {
	next := *record
	next.RelativeLocalPath = candidatePath
	next.LocalAlias = path.Base(candidatePath)
	next = plannedShortcutRootTransition(&next,
		shortcutRootEventLocalRootReady,
		ShortcutRootStateActive,
		"",
	)
	next.LocalRootIdentity = &identity
	next.ProtectedPaths = protectedPathsForShortcutRoot(next.RelativeLocalPath, append(record.ProtectedPaths, record.RelativeLocalPath))
	return next
}

func planShortcutProjectionMoveSuccess(
	record *ShortcutRootRecord,
	identity synctree.FileIdentity,
) ShortcutRootRecord {
	next := *record
	next = plannedShortcutRootTransition(&next,
		shortcutRootEventLocalRootReady,
		ShortcutRootStateActive,
		"",
	)
	next.LocalRootIdentity = &identity
	next.ProtectedPaths = protectedPathsForShortcutRoot(next.RelativeLocalPath, nil)
	return next
}
