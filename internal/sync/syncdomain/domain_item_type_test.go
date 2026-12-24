package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The type of the item an action works on is read from the side the view
// names, OneDrive's first: what stands here under the name of an item deleted
// on OneDrive can be of the other type.
//
// Validates: R-2.17.4
func TestResolveItemType_ReadsTheSideTheActionWorksOn(t *testing.T) {
	t.Parallel()

	remoteFolder := &RemoteState{ItemID: "folder-1", ItemType: ItemTypeFolder}
	remoteFile := &RemoteState{ItemID: "file-2", ItemType: ItemTypeFile, Hash: "rh"}
	// A folder here carries no hash: the scanner hashes files only.
	localFolder := &LocalState{ItemType: ItemTypeFolder}
	localFile := &LocalState{ItemType: ItemTypeFile, Hash: "lh"}
	for _, tc := range []struct {
		name string
		view *PathView
		want ItemType
	}{
		{name: "a folder deleted on OneDrive whose name a file here took", view: &PathView{Remote: remoteFolder, Local: localFile}, want: ItemTypeFolder},
		{name: "a file deleted on OneDrive whose name a folder here took", view: &PathView{Remote: remoteFile, Local: localFolder}, want: ItemTypeFile},
		{name: "a folder here", view: &PathView{Local: localFolder}, want: ItemTypeFolder},
		{name: "a file here", view: &PathView{Local: localFile}, want: ItemTypeFile},
		{name: "a folder moved here", view: &PathView{Baseline: &BaselineEntry{ItemType: ItemTypeFolder}}, want: ItemTypeFolder},
		{name: "no view", want: ItemTypeFile},
	} {
		assert.Equal(t, tc.want, ResolveItemType(tc.view), tc.name)
	}
}
