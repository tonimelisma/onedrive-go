package syncshortcut

import (
	"path"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The one rule, over what OneDrive has, what is here and what both last agreed
// on.
//
// Validates: R-2.4.8, R-2.4.19, R-2.4.22
func TestNextPlaceStep(t *testing.T) {
	t.Parallel()

	docs, team, inBox := Place{Name: "Docs"}, Place{Name: "Team"}, Place{ParentItemID: "box", Name: "Docs"}
	upper, lower := Place{Name: "DOCS"}, Place{Name: "docs"}
	aside := new(ShortcutRootRecord).TemporaryPlace(0)
	for _, tc := range []struct {
		name           string
		online, agreed Place
		folder         FolderHere
		at             *Place
		path           string
		want           PlaceStep
		target         Place
	}{
		{name: "no folder yet", online: docs, folder: FolderNotMade, want: PlaceStepMakeFolder, target: docs},
		{name: "no folder yet, the shortcut set aside", online: aside, folder: FolderNotMade, want: PlaceStepNone},
		{name: "both at the same place", online: docs, agreed: docs, folder: FolderThere, at: &docs, path: "Docs", want: PlaceStepAgree, target: docs},
		{
			name: "a folder above them renamed here", online: inBox, agreed: inBox, folder: FolderThere, at: &inBox, path: "Crate/Docs",
			want: PlaceStepAgree, target: inBox,
		},
		{name: "gone here", online: docs, agreed: docs, folder: FolderGone, path: "Docs", want: PlaceStepRemoveShortcut, target: docs},
		{name: "gone here, renamed on OneDrive", online: team, agreed: docs, folder: FolderGone, path: "Docs", want: PlaceStepMakeFolder, target: team},
		{name: "gone here, moved on OneDrive", online: inBox, agreed: docs, folder: FolderGone, path: "Docs", want: PlaceStepMakeFolder, target: inBox},
		{name: "gone here, the shortcut set aside", online: aside, agreed: docs, folder: FolderGone, path: "Docs", want: PlaceStepRemoveShortcut, target: docs},
		{name: "gone here, both set aside", online: aside, agreed: docs, folder: FolderGone, path: aside.Name, want: PlaceStepRemoveShortcut, target: docs},
		{name: "not known where", online: team, agreed: docs, folder: FolderUnknown, path: "Docs", want: PlaceStepNone, target: team},
		{name: "renamed here", online: docs, agreed: docs, folder: FolderThere, at: &team, path: "Team", want: PlaceStepMoveShortcut, target: team},
		{
			name: "moved into another folder here", online: docs, agreed: docs, folder: FolderThere, at: &inBox, path: "Box/Docs",
			want: PlaceStepMoveShortcut, target: inBox,
		},
		{name: "moved into a folder new here", online: docs, agreed: docs, folder: FolderThere, path: "New/Docs", want: PlaceStepNone, target: docs},
		{name: "renamed on OneDrive", online: team, agreed: docs, folder: FolderThere, at: &docs, path: "Docs", want: PlaceStepMoveFolder, target: team},
		{name: "renamed on both sides", online: team, agreed: docs, folder: FolderThere, at: &inBox, path: "Box/Docs", want: PlaceStepMoveFolder, target: team},
		{name: "renamed the same on both sides", online: team, agreed: docs, folder: FolderThere, at: &team, path: "Team", want: PlaceStepAgree, target: team},
		{name: "respelled on OneDrive", online: upper, agreed: docs, folder: FolderThere, at: &docs, path: "Docs", want: PlaceStepMoveFolder, target: upper},
		{name: "respelled on OneDrive, renamed here", online: upper, agreed: docs, folder: FolderThere, at: &team, path: "Team", want: PlaceStepMoveShortcut, target: team},
		{
			name: "respelled on OneDrive, moved here", online: upper, agreed: docs, folder: FolderThere, at: &inBox, path: "Box/Docs",
			want: PlaceStepMoveShortcut, target: inBox,
		},
		{
			name: "respelled on OneDrive, moved into a folder new here", online: upper, agreed: docs, folder: FolderThere, path: "New/Docs",
			want: PlaceStepNone, target: upper,
		},
		{name: "respelled on both sides", online: upper, agreed: docs, folder: FolderThere, at: &lower, path: "docs", want: PlaceStepMoveFolder, target: upper},
		{name: "respelled here, renamed on OneDrive", online: team, agreed: docs, folder: FolderThere, at: &lower, path: "docs", want: PlaceStepMoveFolder, target: team},
		{name: "respelled on OneDrive, gone here", online: upper, agreed: docs, folder: FolderGone, path: "Docs", want: PlaceStepRemoveShortcut, target: upper},
		{name: "the folder set aside", online: docs, agreed: docs, folder: FolderThere, at: &aside, path: aside.Name, want: PlaceStepMoveFolder, target: docs},
		{name: "the shortcut set aside", online: aside, agreed: docs, folder: FolderThere, at: &team, path: "Team", want: PlaceStepMoveShortcut, target: team},
		{
			name: "the shortcut set aside, the folder untouched", online: aside, agreed: docs, folder: FolderThere, at: &docs, path: "Docs",
			want: PlaceStepMoveShortcut, target: docs,
		},
		{name: "both set aside", online: aside, agreed: docs, folder: FolderThere, at: &aside, path: aside.Name, want: PlaceStepMoveFolder, target: docs},
	} {
		record := ShortcutRootRecord{Online: tc.online, Agreed: tc.agreed, LocalPath: tc.path, State: ShortcutRootStateActive}

		step, target := record.NextPlaceStep(tc.folder, tc.at)

		assert.Equal(t, tc.want, step, tc.name)
		assert.Equal(t, tc.target, target, tc.name)
	}
}

// Every combination of the facts, and every mode: what may never be, and that
// the steps lead to agreement.
//
// Validates: R-2.1.3, R-2.1.4, R-2.4.8, R-2.4.19, R-2.4.22, R-2.4.26
func TestNextPlaceStep_EveryCombinationOfTheFacts(t *testing.T) {
	t.Parallel()

	aside := new(ShortcutRootRecord).TemporaryPlace(3)
	places := []Place{{}, {Name: "Docs"}, {Name: "Team"}, {ParentItemID: "box", Name: "Docs"}, {Name: "DOCS"}, aside, {ParentItemID: "box", Name: aside.Name}}
	cases := 0
	for _, online := range places[1:] {
		for _, agreed := range places {
			if isTemporaryName(agreed.Name, "") {
				continue
			}
			for _, folder := range []FolderHere{FolderUnknown, FolderNotMade, FolderThere, FolderGone} {
				if folder != FolderNotMade && agreed.Name == "" {
					continue
				}
				for _, at := range places {
					cases++
					checkPlaceStep(t, &ShortcutRootRecord{Online: online, Agreed: agreed, State: ShortcutRootStateActive}, folder, at)
				}
			}
		}
	}
	assert.Greater(t, cases, 300)
}

// checkPlaceStep checks one combination; an empty place at stands for a folder
// in one OneDrive does not have.
func checkPlaceStep(t *testing.T, record *ShortcutRootRecord, folder FolderHere, at Place) {
	t.Helper()

	var known *Place
	record.LocalPath = "New/Docs"
	if at.Name != "" {
		known, record.LocalPath = &at, path.Join(at.ParentItemID, at.Name)
	}
	if folder == FolderNotMade {
		known, record.LocalPath = nil, ""
	}
	step, target := record.NextPlaceStep(folder, known)
	what := []any{"%+v folder %d at %+v: step %d to %+v", *record, folder, at, step, target}

	assert.False(t, isTemporaryName(target.Name, ""), what...)
	onlineNamed := !isTemporaryName(record.Online.Name, "")
	onlineMoved := onlineNamed && !record.Online.IsSameOnOneDrive(record.Agreed)
	assert.Equal(t, folder == FolderGone && !onlineMoved, step == PlaceStepRemoveShortcut, what...)
	if folder == FolderUnknown {
		assert.Equal(t, PlaceStepNone, step, what...)
	}
	for _, change := range []struct {
		mode      syncdomain.SyncMode
		forbidden []PlaceStep
	}{
		{mode: syncdomain.SyncBidirectional},
		{mode: syncdomain.SyncDownloadOnly, forbidden: []PlaceStep{PlaceStepMoveShortcut, PlaceStepRemoveShortcut}},
		{mode: syncdomain.SyncUploadOnly, forbidden: []PlaceStep{PlaceStepMoveFolder, PlaceStepMakeFolder}},
	} {
		assert.Equal(t, !slices.Contains(change.forbidden, step), step.AllowedIn(change.mode), what...)
	}
	if folder != FolderThere {
		return
	}
	// Both sides moved: OneDrive's place wins. Only here, or with no more than another
	// spelling on OneDrive: the folder's.
	if onlineMoved || onlineNamed && record.Online != record.Agreed && at.IsSameOnOneDrive(record.Agreed) {
		assert.Equal(t, record.Online, target, what...)
	} else if known != nil && !isTemporaryName(at.Name, "") {
		assert.Equal(t, at, target, what...)
	}
	if known != nil {
		checkPlaceStepsEnd(t, record, *known, what)
	}
}

// checkPlaceStepsEnd takes each step in turn, until both sides agree.
func checkPlaceStepsEnd(t *testing.T, record *ShortcutRootRecord, at Place, what []any) {
	t.Helper()

	step, target := record.NextPlaceStep(FolderThere, &at)
	for range 3 {
		if step == PlaceStepAgree || step == PlaceStepNone {
			break
		}
		switch step {
		case PlaceStepMoveFolder:
			at, record.LocalPath, record.Agreed = target, path.Join(target.ParentItemID, target.Name), target
		case PlaceStepMoveShortcut:
			record.Online, record.Agreed = target, target
		case PlaceStepNone, PlaceStepAgree, PlaceStepMakeFolder, PlaceStepRemoveShortcut:
			require.Fail(t, "no such step for a folder that is there", what...)
		}
		step, target = record.NextPlaceStep(FolderThere, &at)
	}
	assert.Equal(t, PlaceStepAgree, step, what...)
	assert.Equal(t, record.Online, at, what...)
}

// The filesystem ID and the creation time are read after the folder itself, by
// its path, and a move in between leaves them out.
//
// Validates: R-2.4.22
func TestPlanFolderSightings_WhatTheScanCouldNotReadIsKept(t *testing.T) {
	t.Parallel()

	recorded := synctree.RootIdentity{Device: 1, Inode: 7, FileSystemID: 3, BirthTime: 11}
	record := ShortcutRootRecord{BindingItemID: "binding", LocalPath: "Team", LocalRootIdentity: &recorded, State: ShortcutRootStateActive}
	outcome := PlanFolderSightings(
		[]ShortcutRootRecord{record},
		[]FolderSighting{{
			ID: record.ID(), Was: "Team", Folder: FolderThere, Path: "docs/Team",
			Identity: synctree.RootIdentity{Device: 2, Inode: 7},
		}}, false)

	require.Len(t, outcome.Records, 1)
	assert.Equal(t, "docs/Team", outcome.Records[0].LocalPath)
	assert.Equal(t, synctree.RootIdentity{Device: 2, Inode: 7, FileSystemID: 3, BirthTime: 11}, *outcome.Records[0].LocalRootIdentity)
}

// What a scan says of a folder counts as long as this client did not move it
// since the scan began. That it is gone is told and not recorded, and one
// nobody knows the place of keeps its path and waits.
//
// Validates: R-2.4.19, R-2.4.22
func TestPlanFolderSightings(t *testing.T) {
	t.Parallel()

	record := recordForTest("a", "Docs", ShortcutRootStateActive)
	saw := func(record ShortcutRootRecord, seen FolderSighting) SightingOutcome {
		seen.ID = record.ID()

		return PlanFolderSightings([]ShortcutRootRecord{record}, []FolderSighting{seen}, false)
	}

	moved := saw(record, FolderSighting{Was: "Docs", Folder: FolderThere, Path: "Box/Docs", Identity: *folderIdentityForTest(1)})
	assert.True(t, moved.Changed)
	assert.True(t, moved.ToPlace)
	assert.Equal(t, "Box/Docs", moved.Records[0].LocalPath)

	gone := saw(record, FolderSighting{Was: "Docs", Folder: FolderGone})
	assert.False(t, gone.Changed)
	assert.True(t, gone.ToPlace)
	assert.Equal(t, map[string]bool{record.ID(): true}, gone.Gone)
	assert.Equal(t, record, gone.Records[0])

	stale := saw(record, FolderSighting{Was: "Old", Folder: FolderThere, Path: "Old"})
	assert.False(t, stale.Changed || stale.ToPlace)
	assert.Equal(t, record, stale.Records[0])

	waits := saw(record, FolderSighting{Was: "Docs", Folder: FolderUnknown, Path: "private/Docs", Unsure: FolderOutOfReach})
	assert.True(t, waits.Changed)
	assert.Empty(t, waits.Gone)
	assert.Equal(t, "Docs", waits.Records[0].LocalPath)
	assert.Equal(t, ShortcutRootStateWaiting, waits.Records[0].State)

	back := saw(waits.Records[0], FolderSighting{Was: "Docs", Folder: FolderThere, Path: "Docs", Identity: *record.LocalRootIdentity})
	assert.True(t, back.ToPlace, "it is where it was, and waits no more")
}

// Validates: R-2.4.22
//
// A look that did not find the folder met a disk that had come. Later looks do not find the
// folder either and say nothing of the disk: it is not gone before one has found it.
func TestPlanFolderSightings_AFolderOutOfSightIsGoneOnlyAfterItWasFound(t *testing.T) {
	t.Parallel()

	for _, state := range []ShortcutRootState{ShortcutRootStateActive, ShortcutRootStateRemovedFinalDrain} {
		record := recordForTest("a", "Docs", state)
		saw := func(seen FolderSighting) SightingOutcome {
			seen.ID, seen.Was = record.ID(), "Docs"
			outcome := PlanFolderSightings([]ShortcutRootRecord{record}, []FolderSighting{seen}, false)
			record = outcome.Records[0]

			return outcome
		}

		saw(FolderSighting{Folder: FolderUnknown, Path: "Docs", Unsure: FolderReplaced, DiskChanged: true})
		for range 2 {
			assert.Empty(t, saw(FolderSighting{Folder: FolderGone}).Gone, state)
			assert.True(t, record.OutOfSight)
			assert.Equal(t, FolderOutOfSight.Sentence("Docs", record.Removed()), record.StateDetail)
		}
		saw(FolderSighting{Folder: FolderThere, Path: "Docs", Identity: *record.LocalRootIdentity})
		assert.False(t, record.OutOfSight)
		assert.Len(t, saw(FolderSighting{Folder: FolderGone}).Gone, 1, state)
	}
}

// Validates: R-2.4.22
//
// A folder that waits because it may be the user's own is known only by where it is. While a
// disk may hide it, that is kept, and no folder is made in its place, on a mount point perhaps.
func TestPlanFolderSightings_AFolderThatDiffersIsForgottenOnlyInSight(t *testing.T) {
	t.Parallel()

	known := recordForTest("a", "Music", ShortcutRootStateActive)
	for _, seen := range []FolderSighting{
		{Folder: FolderGone},
		{Folder: FolderUnknown, Path: known.LocalPath, Unsure: FolderReplaced},
	} {
		record := *known.MayBe(known.LocalPath, *known.LocalRootIdentity, "something in it differs")
		seen.ID, seen.Was = record.ID(), known.LocalPath

		seen.DiskChanged = true
		hidden := PlanFolderSightings([]ShortcutRootRecord{record}, []FolderSighting{seen}, false).Records[0]
		assert.Equal(t, record.LocalRootIdentity, hidden.LocalRootIdentity)
		assert.Equal(t, FolderDiffers, hidden.Doubt)

		seen.DiskChanged = false
		assert.Nil(t, PlanFolderSightings([]ShortcutRootRecord{record}, []FolderSighting{seen}, false).Records[0].LocalRootIdentity)
	}
}

// Every reason a folder's place is not known, as the user reads it.
//
// Validates: R-2.4.22
func TestFolderUnsure_Sentences(t *testing.T) {
	t.Parallel()

	for unsure, want := range map[FolderUnsure]string{
		FolderReplaced: "Its folder here is gone, and what is at a/b now is empty or has something in it that is not in it on OneDrive; " +
			"move that out of the sync folder, or remove the shortcut in OneDrive.",
		FolderOutOfReach: "Its folder here is now at a/b, where this drive's sync does not look; " +
			"move it back, or remove the shortcut in OneDrive.",
		FolderMaybeAt: "a/b may be its folder here or one of your own, and this disk keeps no creation times to tell; " +
			"if it is the shared folder, give it its earlier name back, and everyone it is shared with sees what is in it; " +
			"if it is your own, move it out of the sync folder and put it back after the next sync, or remove the shortcut in OneDrive.",
		FolderOutOfSight: "Its folder here was last seen at a/b, and a disk that was mounted or unmounted since may hide it; " +
			"mount or unmount that disk again, so that the folder is there, or remove the shortcut in OneDrive.",
		FolderPathUnread: "Its folder here was not found, and a/b could not be looked into; " +
			"make that readable, or remove the shortcut in OneDrive.",
		FolderNameUnusable: "Its folder here is now at a/b, and OneDrive takes no name that is not valid UTF-8; " +
			"rename it, or remove the shortcut in OneDrive.",
		FolderKeptMoving: "Its folder here was not found, and folders changed all the while sync looked for it; the next sync looks again.",
	} {
		assert.Equal(t, want, unsure.Sentence("a/b", false))
		assert.NotContains(t, unsure.Sentence("a/b", true), "shortcut", "a removed one has none left")
	}
}

// Validates: R-2.4.8
func TestShortcutRootRecord_AWaitKeepsAReasonOfItsOwn(t *testing.T) {
	t.Parallel()

	record := recordForTest("a", "Docs", ShortcutRootStateTargetUnavailable)
	record.StateDetail = "it was unshared"

	waiting, going := record.Waiting("something is in the way"), record.GoingOn()

	assert.Equal(t, record, *waiting)
	assert.Equal(t, record, *going)
}

// A sync folder that the store does not know yet, as after a move without all of it,
// lost nothing: what is not in it was not deleted there.
//
// Validates: R-2.4.22, R-2.4.23
func TestPlanFolderSightings_NothingWasDeletedInASyncFolderBoundAnew(t *testing.T) {
	t.Parallel()

	record := recordForTest("a", "Team", ShortcutRootStateActive)
	for _, there := range []FolderHere{FolderGone, FolderUnknown} {
		seen := FolderSighting{ID: record.ID(), Was: "Team", Folder: there, Path: "Team"}

		outcome := PlanFolderSightings([]ShortcutRootRecord{record}, []FolderSighting{seen}, true)

		assert.True(t, outcome.Changed)
		assert.Equal(t, FolderUnfound, outcome.Records[0].Doubt)
		assert.Empty(t, outcome.Gone)
		again := PlanFolderSightings(outcome.Records, []FolderSighting{seen}, false)
		assert.Equal(t, FolderUnfound, again.Records[0].Doubt, "until the user answers")
	}
	step, _ := record.NextPlaceStep(FolderGone, nil)
	assert.Equal(t, PlaceStepRemoveShortcut, step, "in the one it knows, it was")
}
