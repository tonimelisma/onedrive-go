package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

const (
	issueTypeRemoteReadDenied   = "remote_read_denied"
	issueTypeRemoteRootNotFound = "remote_root_not_found"
)

// rootReadIssueSnapshot is a store holding one remote read issue of the given
// type at path, under the read scope of boundary ("" for the root).
func rootReadIssueSnapshot(issueType, path, boundary string) *syncstore.DriveStatusSnapshot {
	return &syncstore.DriveStatusSnapshot{DriveConditions: syncstore.DriveConditions{
		ObservationIssues: []syncdomain.ObservationIssueRow{{
			Path:      path,
			IssueType: syncdomain.IssueType(issueType),
			ScopeKey:  syncdomain.ScopeKey{Kind: syncdomain.ScopePermRemoteRead, Param: boundary},
		}},
	}}
}

// Validates: R-2.10.4
//
// What status says about a root OneDrive refused to read depends on the
// answer and on what the root is. At a shared folder's root, "not found"
// says the shared folder is gone and "forbidden" says it cannot be read, each
// with its one next step; at a drive's own root "not found" says the folder
// the drive syncs was not found, with no guess at why. "Forbidden" anywhere
// but a shared folder's root keeps its text. The text output and --json say
// the same, and --json names the answer in the issue's type.
func TestBuildSyncStateInfo_RootReadFailureSaysWhatTheRootIs(t *testing.T) {
	t.Parallel()

	for _, tc := range rootReadFailureCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			info := buildSyncStateInfo(tc.snapshot, tc.root, false, defaultVisiblePaths)
			require.Len(t, info.Conditions, 1)

			var text bytes.Buffer
			require.NoError(t, printSyncStateText(&text, "", &info))
			assert.Contains(t, text.String(), tc.want.Title+": 1 item\n")
			assert.Contains(t, text.String(), "  "+tc.want.Reason+"\n")
			assert.Contains(t, text.String(), "  Action: "+tc.want.Action+"\n")

			encoded, err := json.Marshal(info.Conditions[0])
			require.NoError(t, err)
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(encoded, &decoded))
			assert.Equal(t, tc.wantType, decoded["type"])
			assert.Equal(t, tc.want.Title, decoded["title"])
			assert.Equal(t, tc.want.Reason, decoded["reason"])
			assert.Equal(t, tc.want.Action, decoded["action"])
		})
	}
}

// Validates: R-6.2.15
//
// A folder sync crossed into as the mount point of another filesystem, found
// not mounted now, is its own condition: status says what happened, that the
// synced content is kept and nothing is deleted on OneDrive, what clears it
// without losing anything (TestRunOnce_ADiskMountedAgainLosesNothing), that
// `drive rebind-root` does not clear it
// (TestRunOnce_ARebindKeepsEveryDiskThatIsNotMounted), and how a disk gone
// for good is let go of: removing the empty folder, whose deletes on OneDrive
// sync then holds until they are confirmed
// (TestRunOnce_ADiskGoneForGoodIsForgottenOnceItsFolderIsRemoved). It does
// not suggest cross_filesystems, the setting that made sync cross it.
func TestBuildSyncStateInfo_AMountPointNotMountedSaysWhatClearsIt(t *testing.T) {
	t.Parallel()

	snapshot := &syncstore.DriveStatusSnapshot{DriveConditions: syncstore.DriveConditions{
		ObservationIssues: []syncdomain.ObservationIssueRow{{
			Path:      "nas",
			IssueType: syncdomain.IssueType("local_mount_missing"),
			ScopeKey:  syncdomain.ScopeKey{Kind: syncdomain.ScopePermDirRead, Param: "nas"},
		}},
	}}
	info := buildSyncStateInfo(snapshot, statusStoreRootDrive, false, defaultVisiblePaths)
	require.Len(t, info.Conditions, 1)

	condition := info.Conditions[0]
	assert.Equal(t, "local_mount_missing", condition.ConditionType)
	assert.Equal(t, "Disk not mounted", condition.Title)
	assert.Equal(t, "This folder was the mount point of another disk or filesystem, and that disk is not mounted now. "+
		"Its synced content is kept, and nothing is deleted on OneDrive.", condition.Reason)
	assert.Equal(t, "Mount the disk again; that clears it and loses nothing. 'onedrive-go drive rebind-root' does "+
		"not clear it: a rebind keeps every disk listed here. If the disk is gone for good, copy what you need "+
		"from this folder on OneDrive first, then remove the empty folder: sync holds the deletes of its "+
		"content on OneDrive until you run 'onedrive-go sync --confirm-deletes'. If the folder now holds the "+
		"disk's content as a plain folder (a restore), 'onedrive-go drive forget-mount <path>' lets sync "+
		"compare it with OneDrive instead; nothing is deleted.",
		condition.Action)
	assert.NotContains(t, condition.Reason+condition.Action, "cross_filesystems")
	assert.Equal(t, []string{"nas"}, condition.Paths)
}

type rootReadFailureCase struct {
	name     string
	root     statusStoreRoot
	snapshot *syncstore.DriveStatusSnapshot
	wantType string
	want     syncdomain.StatusText
}

func rootReadFailureCases() []rootReadFailureCase {
	// Where the shared-folder text does not apply, the condition keeps its
	// own text, which TestDescribeStoredStatusCondition_TextOfEveryKey pins.
	readBlocked := describeStatusCondition(syncdomain.ConditionRemoteReadDenied)

	return []rootReadFailureCase{
		{
			name:     "shared folder root not found",
			root:     statusStoreRootSharedFolder,
			snapshot: rootReadIssueSnapshot(issueTypeRemoteRootNotFound, "/", ""),
			wantType: issueTypeRemoteRootNotFound,
			want: syncdomain.StatusText{
				Title:  "Shared folder gone",
				Reason: "This shared folder was deleted by its owner, or it is no longer shared with this account.",
				Action: "Remove its shortcut from your OneDrive; that ends this report.",
			},
		},
		{
			name:     "shared folder root forbidden",
			root:     statusStoreRootSharedFolder,
			snapshot: rootReadIssueSnapshot(issueTypeRemoteReadDenied, "/", ""),
			wantType: issueTypeRemoteReadDenied,
			want: syncdomain.StatusText{
				Title:  "Shared folder cannot be read",
				Reason: "This account no longer has permission to read this shared folder.",
				Action: "Ask the owner for access, or remove its shortcut from your OneDrive.",
			},
		},
		{
			name:     "drive root not found",
			root:     statusStoreRootDrive,
			snapshot: rootReadIssueSnapshot(issueTypeRemoteRootNotFound, "/", ""),
			wantType: issueTypeRemoteRootNotFound,
			want: syncdomain.StatusText{
				Title:  "Synced folder not found",
				Reason: "OneDrive answered that the folder this drive syncs was not found.",
				Action: "Check on the OneDrive website that the folder still exists. If it is gone, " +
					"remove the drive with 'onedrive-go drive remove --drive <drive>'.",
			},
		},
		{
			name:     "drive root forbidden",
			root:     statusStoreRootDrive,
			snapshot: rootReadIssueSnapshot(issueTypeRemoteReadDenied, "/", ""),
			wantType: issueTypeRemoteReadDenied,
			want:     readBlocked,
		},
		{
			name:     "forbidden below a shared folder's root",
			root:     statusStoreRootSharedFolder,
			snapshot: rootReadIssueSnapshot(issueTypeRemoteReadDenied, "Docs", "Docs"),
			wantType: issueTypeRemoteReadDenied,
			want:     readBlocked,
		},
	}
}

// rootRecordingQuerier answers every sync state query with an empty state and
// records the root each query named.
type rootRecordingQuerier struct {
	roots  []statusStoreRoot
	filter syncdomain.ContentFilterConfig
}

func (q *rootRecordingQuerier) QuerySyncState(
	_ context.Context, _ string, root statusStoreRoot, filter syncdomain.ContentFilterConfig,
) *syncStateInfo {
	q.roots, q.filter = append(q.roots, root), filter
	return &syncStateInfo{}
}

// Validates: R-2.10.4, R-2.10.48
//
// Status reads a shortcut child's store as a shared folder's, so a read
// failure at its root is told as the shared folder's, and with the drive's filter, so what
// that hides does not count as waiting.
func TestBuildChildStatusDrive_ReadsTheStoreAsASharedFolder(t *testing.T) {
	t.Parallel()

	parentID := driveid.MustCanonicalID("personal:owner-example-com")
	querier := &rootRecordingQuerier{}
	root := &syncshortcut.ShortcutRootStatusView{
		MountID:     config.ChildMountID(parentID.String(), "binding-docs"),
		DisplayName: "Docs",
		LocalPath:   "Work/Docs",
	}
	drive := &config.Drive{DriveFilterConfig: config.DriveFilterConfig{IgnoredPaths: []string{"Work/Docs/tmp"}}}

	status := buildChildStatusDrive(t.Context(), parentID, drive, root, querier)

	assert.Equal(t, statusDriveKindSharedFolder, status.Kind)
	assert.Equal(t, []statusStoreRoot{statusStoreRootSharedFolder}, querier.roots)
	assert.Equal(t, syncdomain.ContentFilterConfig{
		Below: "Work/Docs", IgnoredPaths: []string{"Work/Docs/tmp"}, IgnoreJunkFiles: true,
	}, querier.filter)
}

// Validates: R-2.10.4
//
// Status reads a configured drive's store as the drive's own root's, so a
// read failure at its root is told as the drive's.
func TestConfiguredDriveState_ReadsTheStoreAsADrive(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	querier := &rootRecordingQuerier{}

	configuredDriveState(t.Context(), driveid.MustCanonicalID("personal:owner-example-com"), &config.Drive{}, querier)

	assert.Equal(t, []statusStoreRoot{statusStoreRootDrive}, querier.roots)
}
