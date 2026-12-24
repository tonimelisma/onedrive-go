package syncdecide

import (
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// maxNameBytes is the longest name a local filesystem stores (NAME_MAX).
const maxNameBytes = 255

// asidePrefix, a number and "-" stand before an item's own name while it is
// set aside, so the name says whose it is even without a store.
const asidePrefix = ".swap-"

// asideName is the n-th temporary name for name.
func asideName(name string, n int) string {
	prefix := asidePrefix + strconv.Itoa(n) + "-"

	return prefix + cutName(name, maxNameBytes-len(prefix))
}

// asideOf is the name a temporary name stands for.
func asideOf(name string) (string, bool) {
	rest, found := strings.CutPrefix(name, asidePrefix)
	if !found {
		return "", false
	}
	number, own, found := strings.Cut(rest, "-")
	if n, err := strconv.Atoi(number); !found || own == "" || err != nil || n < 1 {
		return "", false
	}

	return own, true
}

const (
	conflictMark = ".conflict-"
	// conflictStamp is the second a conflict name carries (R-2.3.1).
	conflictStamp = "20060102-150405"
	// minConflictStem is how much of its own name a conflict name keeps when
	// the extension alone would fill it.
	minConflictStem = 16
)

// conflictName is the n-th conflict name for name at the given time.
func conflictName(name string, itemType syncdomain.ItemType, now time.Time, n int) string {
	stem, ext := name, ""
	if itemType == syncdomain.ItemTypeFile {
		stem, ext = syncdomain.ConflictStemExt(name)
	}
	mark := conflictMark + now.Format(conflictStamp)
	if n > 1 {
		mark += "-" + strconv.Itoa(n)
	}
	ext = cutName(ext, maxNameBytes-len(mark)-minConflictStem)

	return cutName(stem, maxNameBytes-len(mark)-len(ext)) + mark + ext
}

// cutName cuts name to at most limit bytes between two characters.
func cutName(name string, limit int) string {
	if len(name) <= limit {
		return name
	}
	for limit > 0 && !utf8.RuneStart(name[limit]) {
		limit--
	}

	return name[:limit]
}
