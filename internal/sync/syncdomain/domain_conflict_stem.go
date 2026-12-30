package syncdomain

import (
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxLocalNameBytes is what every disk takes: Linux filesystems hold 255 bytes, APFS 255 characters,
// which are never fewer bytes.
const MaxLocalNameBytes = 255

// minConflictStemBytes is how much of the original stem a conflict copy keeps
// when the extension alone would fill the name, so the copy still says what
// it is a copy of.
const minConflictStemBytes = 16

// conflictStampLayout is the second a conflict copy's name carries.
const conflictStampLayout = "20060102-150405"

// ConflictMark stands between the stem and the second in a conflict copy's
// name.
const ConflictMark = ".conflict-"

// ConflictName is the name of the ordinal-th conflict copy made in a second,
// "file.conflict-20260101-120000-2.txt" for ordinal 2 of file and .txt. The
// whole name stays within MaxLocalNameBytes: the stem is trimmed to the room
// the mark, the ordinal and the extension leave, and so is an extension too
// long to leave any. A cut extension ends in no space and no period, which
// OneDrive refuses at the end of a name.
func ConflictName(stem, ext string, now time.Time, ordinal int) string {
	mark := ConflictMark + now.Format(conflictStampLayout)
	if ordinal > 1 {
		mark += "-" + strconv.Itoa(ordinal)
	}
	if room := MaxLocalNameBytes - len(mark) - minConflictStemBytes; len(ext) > room {
		ext = strings.TrimRight(TruncateUTF8(ext, room), " .")
	}

	return TruncateUTF8(stem, MaxLocalNameBytes-len(mark)-len(ext)) + mark + ext
}

// TruncateUTF8 cuts s to at most n bytes at a UTF-8 sequence boundary and
// never empties a non-empty string: when even the first character is longer
// than n, that character is kept whole. It cuts at boundaries rather than
// trimming until the result is valid UTF-8, which emptied a name containing
// an invalid byte before the cut point.
func TruncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}

	cut := max(n, 0)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	if cut == 0 {
		_, size := utf8.DecodeRuneInString(s)
		return s[:size]
	}

	return s[:cut]
}

// ConflictStemExt splits a filename into stem and extension, handling the
// dotfile edge case where filepath.Ext returns the entire name for files
// like ".bashrc".
//
// For files with multiple extensions (e.g., "archive.tar.gz"), only the last
// extension is separated: stem="archive.tar", ext=".gz". This matches
// filepath.Ext behavior and produces "archive.tar.conflict-YYYYMMDD-HHMMSS.gz".
func ConflictStemExt(name string) (string, string) {
	// Dotfile with no other dots: treat entire name as stem, no extension.
	if name != "" && name[0] == '.' && strings.Count(name, ".") == 1 {
		return name, ""
	}

	ext := filepath.Ext(name)
	stem := name[:len(name)-len(ext)]

	return stem, ext
}
