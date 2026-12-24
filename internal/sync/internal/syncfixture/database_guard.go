package syncfixture

import (
	"encoding/base64"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/pkg/quickxorhash"
)

// SyncedDatabase is app.db as both sides had it in step, with the content
// "old".
func SyncedDatabase() (*syncdomain.LocalState, *syncdomain.RemoteState) {
	synced := quickxorhash.New()
	_, _ = synced.Write([]byte("old")) // a hash's Write never fails
	hash := base64.StdEncoding.EncodeToString(synced.Sum(nil))

	return &syncdomain.LocalState{ItemType: syncdomain.ItemTypeFile, Size: 3, Hash: hash},
		&syncdomain.RemoteState{ItemID: "item-db", ETag: "etag-db"}
}
