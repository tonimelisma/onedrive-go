package syncfixture

import (
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

const (
	TwinSyncedName    = NfcCafe + ".txt"
	TwinSecondName    = NfdCafe + ".txt"
	TwinSyncedContent = "synced content\n"
)

// SkipUnlessBothUnicodeFormsCoexist skips when the filesystem folds the two
// spellings of one name into one entry.
func SkipUnlessBothUnicodeFormsCoexist(t *testing.T) {
	t.Helper()

	synctest.SkipUnlessNamesCoexist(t, TwinSyncedName, TwinSecondName)
}
