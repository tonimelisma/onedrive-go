package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// Validates: R-2.10.11, R-6.8.4, R-6.8.12, R-6.8.13
func TestAction_ThrottleTargetKey(t *testing.T) {
	t.Parallel()

	driveID := driveid.New("0000000000000001")

	tests := []struct {
		name   string
		action *Action
		want   string
	}{
		{
			name: "uses action drive id",
			action: &Action{
				DriveID: driveID,
			},
			want: throttleDriveParam(driveID),
		},
		{
			name:   "zero value action",
			action: &Action{},
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.action.ThrottleTargetKey())
		})
	}
}

// The type of the item an action works on is read from the side it names,
// OneDrive's first: what stands here under the name of an item deleted
// on OneDrive can be of the other type.
//
// Validates: R-2.17.4
func TestActionItemType_ReadsTheSideTheActionWorksOn(t *testing.T) {
	t.Parallel()

	remoteFolder := &RemoteState{ItemID: "folder-1", ItemType: ItemTypeFolder}
	remoteFile := &RemoteState{ItemID: "file-2", ItemType: ItemTypeFile, Hash: "rh"}
	// A folder here carries no hash: the scanner hashes files only.
	localFolder := &LocalState{ItemType: ItemTypeFolder}
	localFile := &LocalState{ItemType: ItemTypeFile, Hash: "lh"}
	for _, tc := range []struct {
		name   string
		action Action
		want   ItemType
	}{
		{name: "a folder deleted on OneDrive whose name a file here took", action: Action{Remote: remoteFolder, Local: localFile}, want: ItemTypeFolder},
		{name: "a file deleted on OneDrive whose name a folder here took", action: Action{Remote: remoteFile, Local: localFolder}, want: ItemTypeFile},
		{name: "a folder here", action: Action{Local: localFolder}, want: ItemTypeFolder},
		{name: "a file here", action: Action{Local: localFile}, want: ItemTypeFile},
		{name: "a folder moved here", action: Action{Type: ActionLocalMove, Local: localFolder}, want: ItemTypeFolder},
		{name: "neither side", want: ItemTypeFile},
	} {
		assert.Equal(t, tc.want, tc.action.ItemType(), tc.name)
	}
}
