package syncfixture

import (
	"encoding/base64"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/pkg/quickxorhash"
)

// DatabaseDownloadAction is a download that replaces the synced app.db, whose
// synced content is "old".
func DatabaseDownloadAction() *syncdomain.Action {
	synced := quickxorhash.New()
	_, _ = synced.Write([]byte("old")) // a hash's Write never fails

	return &syncdomain.Action{
		Type:    syncdomain.ActionDownload,
		Path:    "app.db",
		ItemID:  "item-db",
		DriveID: driveid.New(synctest.TestDriveID),
		Local:   &syncdomain.LocalState{ItemType: syncdomain.ItemTypeFile, Size: 3, Hash: base64.StdEncoding.EncodeToString(synced.Sum(nil))},
		Remote:  &syncdomain.RemoteState{ItemID: "item-db", ETag: "etag-db"},
	}
}
