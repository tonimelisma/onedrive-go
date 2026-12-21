package cli

import (
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/width"
)

const cutMark = "..."

// printableName is a file name or path as a line of output may hold it: a
// control character or an invisible one that reorders text is written as its
// escape ("\n", "\x1b", "\u202e"), so a name cannot end the line, move the
// cursor or pretend to be another name. Everything else is kept.
func printableName(name string) string {
	if !strings.ContainsFunc(name, needsEscape) {
		return name
	}

	var b strings.Builder
	for _, r := range name {
		if !needsEscape(r) {
			b.WriteRune(r)
			continue
		}
		quoted := strconv.QuoteRune(r)
		b.WriteString(quoted[1 : len(quoted)-1])
	}

	return b.String()
}

func needsEscape(r rune) bool {
	return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r) || r == '\u2028' || r == '\u2029'
}

// textWidth is how many terminal columns text takes.
func textWidth(text string) int {
	columns := 0
	for _, r := range text {
		columns += runeWidth(r)
	}

	return columns
}

func runeWidth(r rune) int {
	if unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf) {
		return 0 // drawn on the character before it, or not at all
	}
	//nolint:exhaustive // Every other kind takes one column.
	switch width.LookupRune(r).Kind() {
	case width.EastAsianWide, width.EastAsianFullwidth:
		return 2
	default:
		return 1
	}
}

// cutToWidth is the start of text that fits columns.
func cutToWidth(text string, columns int) string {
	used := 0
	for i, r := range text {
		used += runeWidth(r)
		if used > columns {
			return text[:i]
		}
	}

	return text
}

// fitPath is path in exactly columns columns: padded, or cut at its start,
// since the end holds the file's name.
func fitPath(path string, columns int) string {
	if missing := columns - textWidth(path); missing >= 0 {
		return path + strings.Repeat(" ", missing)
	}

	room := columns - len(cutMark)
	if room <= 0 {
		return strings.Repeat(" ", max(0, columns))
	}
	runes := []rune(path)
	start, used := len(runes), 0
	for start > 0 && used+runeWidth(runes[start-1]) <= room {
		start--
		used += runeWidth(runes[start])
	}

	return cutMark + string(runes[start:]) + strings.Repeat(" ", room-used)
}
