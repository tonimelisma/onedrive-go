package syncshortcut

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func allShortcutRootStatesForTest() []ShortcutRootState {
	return []ShortcutRootState{
		ShortcutRootStateActive, ShortcutRootStateWaiting, ShortcutRootStateTargetUnavailable,
		ShortcutRootStateRemovedFinalDrain, ShortcutRootStateRemovedReleasePending, ShortcutRootStateRemovedChildCleanupPending,
	}
}

func folderIdentityForTest(inode uint64) *synctree.RootIdentity {
	return &synctree.RootIdentity{Device: 1, Inode: inode}
}

// recordForTest is a shared folder in state whose folder and shortcut are both
// at the top under name.
func recordForTest(binding, name string, state ShortcutRootState) ShortcutRootRecord {
	return ShortcutRootRecord{
		NamespaceID: "parent", BindingItemID: binding,
		RemoteDriveID: driveid.New("drive-" + binding), RemoteItemID: "target-" + binding, RemoteIsFolder: true,
		Online: Place{Name: name}, Agreed: Place{Name: name},
		LocalPath: name, LocalRootIdentity: folderIdentityForTest(2), State: state,
	}
}

func factForTest(binding, name string) ShortcutBindingUpsert {
	return ShortcutBindingUpsert{
		BindingItemID: binding, Online: Place{Name: name},
		RemoteDriveID: "drive-" + binding, RemoteItemID: "target-" + binding, RemoteIsFolder: true,
	}
}

// Validates: R-2.4.8, R-2.4.10
func TestShortcutRootStates_EachHasItsChangesItsWordsAndItsRunMode(t *testing.T) {
	t.Parallel()

	states := allShortcutRootStatesForTest()
	runModes := map[ShortcutRootState]ShortcutChildRunMode{
		ShortcutRootStateActive:            ShortcutChildRunModeNormal,
		ShortcutRootStateRemovedFinalDrain: ShortcutChildRunModeFinalDrain,
	}
	assert.Len(t, shortcutRootTransitions(), len(states))
	assert.Len(t, shortcutRootLifecycleMetadataTable(), len(states))
	for _, state := range states {
		assert.NotEmpty(t, shortcutRootTransitions()[state], state)
		metadata := shortcutRootLifecycleMetadataTable()[state]
		assert.Equal(t, runModes[state], metadata.runMode, state)
		if state == ShortcutRootStateActive {
			assert.Empty(t, metadata.status.shownWith(""), "one that is at its place has nothing to say")
		}
		assert.Equal(t, string(state), metadata.status.DisplayState)
		assert.NotEmpty(t, metadata.status.StatusLabel, state)
		assert.NotEmpty(t, metadata.status.Issue, state)
		assert.NotEmpty(t, metadata.status.RecoveryClass, state)
		assertShortcutStatusTextIsUserVocabulary(
			t, state, metadata.status.StatusLabel, metadata.status.Issue, metadata.status.RecoveryAction)
	}
}

func assertShortcutStatusTextIsUserVocabulary(t *testing.T, state ShortcutRootState, texts ...string) {
	t.Helper()
	// Words from the implementation that must not reach the default `status`
	// text (docs/reference/cli-output-guidelines.md section 5).
	internalTerms := []string{
		"parent engine", "child", "mount", "protected", "release", "drain", "binding", "_",
	}
	for _, text := range texts {
		lower := strings.ToLower(text)
		for _, term := range internalTerms {
			assert.NotContainsf(t, lower, term, "%s status text %q uses internal term %q", state, text, term)
		}
	}
}

// A change of state the table does not have is refused, and one that keeps the
// state never is.
//
// Validates: R-2.4.8, R-2.4.10
func TestValidateShortcutRootChange_RefusesWhatTheTableDoesNotHave(t *testing.T) {
	t.Parallel()

	for _, from := range allShortcutRootStatesForTest() {
		for _, to := range allShortcutRootStatesForTest() {
			before, after := recordForTest("a", "Docs", from), recordForTest("a", "Docs", to)

			err := ValidateShortcutRootChange(&before, &after)

			if from == to || slices.Contains(shortcutRootTransitions()[from], to) {
				assert.NoError(t, err, "%s to %s", from, to)
			} else {
				assert.ErrorContains(t, err, "no state goes from "+string(from)+" to "+string(to))
			}
		}
	}
}

// A removed shared folder's emptied folder is removed; what cannot be removed
// is said and tried again, and one that is not empty is the child's again.
//
// Validates: R-2.4.8
func TestShortcutRootRecord_Released(t *testing.T) {
	t.Parallel()

	record := recordForTest("a", "Docs", ShortcutRootStateRemovedReleasePending)

	blocked := record.Released(ShortcutRootReleaseResult{Err: errors.New("permission denied")}, syncdomain.SyncBidirectional, "")
	assert.Equal(t, ShortcutRootStateRemovedReleasePending, blocked.State)
	assert.Equal(t, WaitsForRemoveFolder, blocked.StateDetail, "the error itself is in the log")
	assert.Equal(t, "Docs", blocked.LocalPath)

	again := record.Released(ShortcutRootReleaseResult{NotEmpty: true}, syncdomain.SyncBidirectional, "")
	assert.Equal(t, ShortcutRootStateRemovedFinalDrain, again.State, "the child owns what arrived")
	assert.Empty(t, again.StateDetail)
	assert.Equal(t, "Docs", again.LocalPath, "the folder is still its own")

	around := record.Released(ShortcutRootReleaseResult{NotEmpty: true}, syncdomain.SyncBidirectional, "Docs/Team")
	assert.Equal(t, ShortcutRootStateRemovedFinalDrain, around.State)
	assert.Equal(t, waitsForFolderInIt("Docs/Team"), around.StateDetail)

	gone := record.Released(ShortcutRootReleaseResult{}, syncdomain.SyncBidirectional, "")
	assert.Equal(t, ShortcutRootStateRemovedChildCleanupPending, gone.State)
	assert.Empty(t, gone.LocalPath, "its name is free")
	assert.Nil(t, gone.LocalRootIdentity)
}

// What a shared folder, a removed one too, waits for is part of the reason the
// user reads; any other detail is a diagnostic kept apart from it.
//
// Validates: R-2.4.8, R-2.10.1
func TestShortcutRootStatusViews_TellWhatAWaitIsForAndKeepRawDetailApart(t *testing.T) {
	t.Parallel()

	waiting := recordForTest("a", "Docs", ShortcutRootStateActive)
	waiting = *waiting.Waiting("Another file or folder is at its place.")
	blocked := recordForTest("b", "Team", ShortcutRootStateRemovedReleasePending)
	blocked.StateDetail = WaitsForRemoveFolder
	unavailable := recordForTest("c", "Pics", ShortcutRootStateTargetUnavailable)
	unavailable.StateDetail = "graph: HTTP 403"

	views := ShortcutRootStatusViewsFromRecords([]ShortcutRootRecord{waiting, blocked, unavailable}, "parent", "/sync")

	assert.Equal(t, "This shared folder waits for its place. Another file or folder is at its place.", views[0].Reason)
	assert.Empty(t, views[0].Detail)
	assert.Equal(t, ShortcutRootStatus(ShortcutRootStateRemovedReleasePending).Issue+" "+WaitsForRemoveFolder, views[1].Reason)
	assert.Empty(t, views[1].Detail)
	assert.Equal(t, ShortcutRootStatus(ShortcutRootStateTargetUnavailable).Issue, views[2].Reason)
	assert.Equal(t, unavailable.StateDetail, views[2].Detail)
}

// A removed shared folder restored on OneDrive while its folder here is being
// taken away is active again and has its folder made again: that one's absence
// is never read as the user's delete, which would delete the restored shortcut.
// Which folder it was stays known: as long as that is there, it is no other's.
//
// Validates: R-2.4.8
func TestPlanShortcutRootTopology_ARestoredFolderIsMadeAgain(t *testing.T) {
	t.Parallel()

	for _, state := range []ShortcutRootState{
		ShortcutRootStateRemovedReleasePending, ShortcutRootStateRemovedChildCleanupPending,
	} {
		record := recordForTest("a", "Docs", state)
		if state == ShortcutRootStateRemovedChildCleanupPending {
			record = *record.Gone()
		}
		records, changed := PlanShortcutRootTopology([]ShortcutRootRecord{NormalizeShortcutRootRecord(&record)}, &ShortcutTopologyBatch{
			NamespaceID: "parent", Kind: ShortcutTopologyObservationIncremental,
			Upserts: []ShortcutBindingUpsert{factForTest("a", "Docs")},
		})

		assert.True(t, changed, state)
		assert.Equal(t, ShortcutRootStateActive, records[0].State, state)
		assert.Empty(t, records[0].StateDetail, state)
		assert.Equal(t, record.LocalPath, records[0].LocalPath, state)
		assert.Equal(t, record.LocalRootIdentity, records[0].LocalRootIdentity, state)
		step, _ := records[0].NextPlaceStep(FolderGone, nil)
		assert.Equal(t, PlaceStepMakeFolder, step, state)
	}
}

// OneDrive's change list reports the shortcut this client deleted. The shared
// folder is already on its way out, and stays as it is.
//
// Validates: R-2.4.8
func TestPlanShortcutRootTopology_TheEchoOfADeleteChangesNoRemovedSharedFolder(t *testing.T) {
	t.Parallel()

	for _, state := range allShortcutRootStatesForTest() {
		record := recordForTest("a", "Docs", state)
		if !record.Removed() {
			continue
		}
		record = NormalizeShortcutRootRecord(&record)
		records, changed := PlanShortcutRootTopology([]ShortcutRootRecord{record}, &ShortcutTopologyBatch{
			NamespaceID: "parent", Kind: ShortcutTopologyObservationIncremental,
			Deletes: []ShortcutBindingDelete{{BindingItemID: "a"}},
		})
		assert.False(t, changed, state)
		assert.Equal(t, []ShortcutRootRecord{record}, records, state)
	}
}

// A shortcut that leads to another shared folder now is another shared folder: the
// folder here belongs to the people of the first, which goes as ever, and whichever of
// the two the shortcut leads to later keeps what is known of it.
//
// Validates: R-2.4.3, R-2.4.8
func TestPlanShortcutRootTopology_AShortcutHasOneRecordPerSharedFolderItLedTo(t *testing.T) {
	t.Parallel()
	leadsTo := func(drive, item string) *ShortcutTopologyBatch {
		fact := factForTest("a", "Docs")
		fact.RemoteDriveID, fact.RemoteItemID = drive, item

		return &ShortcutTopologyBatch{NamespaceID: "parent", Kind: ShortcutTopologyObservationComplete, Upserts: []ShortcutBindingUpsert{fact}}
	}
	states := func(records []ShortcutRootRecord) map[string]ShortcutRootState {
		byTarget := make(map[string]ShortcutRootState)
		for i := range records {
			byTarget[records[i].RemoteItemID] = records[i].State
		}

		return byTarget
	}
	first := recordForTest("a", "Docs", ShortcutRootStateActive)
	first = NormalizeShortcutRootRecord(&first)

	records, _ := PlanShortcutRootTopology([]ShortcutRootRecord{first}, leadsTo("drive-b", "target-b"))

	require.Len(t, records, 2)
	assert.Equal(t, map[string]ShortcutRootState{
		"target-a": ShortcutRootStateRemovedFinalDrain, "target-b": ShortcutRootStateActive,
	}, states(records))
	for i := range records {
		assert.Equal(t, records[i].RemoteItemID == "target-a", records[i].LocalRootIdentity != nil, "the folder here is the first one's")
	}

	records, _ = PlanShortcutRootTopology(records, leadsTo("", ""))
	assert.Equal(t, ShortcutRootStateActive, states(records)["target-b"], "an answer that does not say where it leads changes nothing")

	records, _ = PlanShortcutRootTopology(records, leadsTo("drive-a", "target-a"))
	assert.Equal(t, ShortcutRootStateActive, states(records)["target-a"], "it leads to the first again")
	assert.True(t, records[slices.IndexFunc(records, func(r ShortcutRootRecord) bool { return r.RemoteItemID == "target-b" })].Removed())
}

// Of several shortcuts to one shared folder one syncs it: the one that has a folder
// here, else the first by path. A removed one leaves its place to the next.
//
// Validates: R-2.4.10
func TestSyncedBy(t *testing.T) {
	t.Parallel()
	to := func(name string, state ShortcutRootState, has bool) ShortcutRootRecord {
		record := recordForTest(name, name, state)
		record.RemoteDriveID, record.RemoteItemID = driveid.New("drive"), "target"
		if !has {
			record.LocalPath, record.LocalRootIdentity = "", nil
		}

		return record
	}
	for name, tc := range map[string]struct {
		records []ShortcutRootRecord
		syncs   int
	}{
		"none has a folder": {[]ShortcutRootRecord{
			to("Zed", ShortcutRootStateActive, false), to("Alpha", ShortcutRootStateActive, false),
		}, 1},
		"the later one has a folder": {[]ShortcutRootRecord{
			to("Alpha", ShortcutRootStateWaiting, false), to("Zed", ShortcutRootStateActive, true),
		}, 1},
		"both have one": {[]ShortcutRootRecord{
			to("Alpha", ShortcutRootStateActive, true), to("Zed", ShortcutRootStateActive, true),
		}, 0},
		"the first was removed": {[]ShortcutRootRecord{
			to("Alpha", ShortcutRootStateRemovedFinalDrain, true), to("Zed", ShortcutRootStateWaiting, false),
		}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Nil(t, SyncedBy(tc.records, tc.syncs))
			other := 1 - tc.syncs
			if tc.records[other].Removed() {
				assert.Nil(t, SyncedBy(tc.records, other))
			} else {
				assert.Same(t, &tc.records[tc.syncs], SyncedBy(tc.records, other))
			}
		})
	}
}

// Only what nobody asked for is work that a sync left.
//
// Validates: R-6.6.28
func TestShortcutRootRecord_LeavesWork(t *testing.T) {
	t.Parallel()

	active := recordForTest("a", "Docs", ShortcutRootStateActive)
	unanswered, closed := active, recordForTest("a", "Docs", ShortcutRootStateTargetUnavailable)
	unanswered.Unanswered, closed.StateDetail = true, "why"

	assert.True(t, active.Waiting("why").LeavesWork())
	assert.True(t, active.HeldBack("why").LeavesWork())
	assert.True(t, unanswered.LeavesWork())
	assert.False(t, active.LeavesWork())
	assert.False(t, active.Waiting("why").AsAsked().LeavesWork())
	assert.True(t, active.Waiting("why").AsAsked().Waiting("another").LeavesWork())
	assert.False(t, active.removedOnline().LeavesWork())
	assert.False(t, closed.LeavesWork())
}

// OneDrive did not answer for a shortcut: that is said beside what else there is to say,
// and goes with the shortcut.
//
// Validates: R-2.4.8
func TestShortcutRootStatus_AShortcutOneDriveDidNotAnswerFor(t *testing.T) {
	t.Parallel()

	active := recordForTest("a", "Docs", ShortcutRootStateActive)
	active.Unanswered = true
	views := ShortcutRootStatusViewsFromRecords([]ShortcutRootRecord{active, *active.Waiting("Why.")}, "", "/sync")

	assert.Equal(t, waitsForAnswer, views[0].Reason)
	assert.Equal(t, "Syncing, shortcut not confirmed", views[0].Metadata.StatusLabel)
	assert.Equal(t, "This shared folder waits for its place. Why. "+waitsForAnswer, views[1].Reason)
	assert.Equal(t, "Waiting", views[1].Metadata.StatusLabel)
	assert.False(t, active.removedOnline().Unanswered)
}
