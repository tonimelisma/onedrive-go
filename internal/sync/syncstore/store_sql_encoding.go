// SQL encoding helpers shared by the store's table writers and their records. They live here
// rather than beside any one table so no single table's file becomes the
// implicit owner of the encoding the whole family depends on.

package syncstore

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// boolInt encodes a boolean column: 1 for true, 0 for false.
func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

// storedTimeAttr is the log attribute of an ordered stored time; a row without
// one says so rather than showing the epoch.
func storedTimeAttr(key string, stored int64) slog.Attr {
	if !syncdomain.StoredTimeIsSet(stored) {
		return slog.String(key, "none")
	}

	return slog.Time(key, time.Unix(0, stored))
}
