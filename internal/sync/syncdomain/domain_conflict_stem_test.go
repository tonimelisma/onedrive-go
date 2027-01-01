package syncdomain

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.11.11
func TestTruncateUTF8_CutsAtABoundaryAndNeverEmpties(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{name: "fits", in: "abc", n: 5, want: "abc"},
		{name: "ascii", in: "abcdef", n: 3, want: "abc"},
		{name: "inside a rune", in: "a\u65e5b", n: 2, want: "a"},
		{name: "invalid byte before the cut", in: "a\xffbcdef", n: 4, want: "a\xffbc"},
		{name: "first rune longer than n", in: "\u65e5\u672c", n: 1, want: "\u65e5"},
		{name: "no room at all", in: "abc", n: 0, want: "a"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, TruncateUTF8(tt.in, tt.n), tt.name)
	}
}

// The copy's name keeps the stem and the extension and stays within what a
// file system here can hold, whichever of the two is long.
//
// Validates: R-2.11.11, R-5.2.5, R-2.3.5
func TestConflictName(t *testing.T) {
	t.Parallel()

	made := time.Date(2026, 1, 15, 12, 30, 45, 0, time.UTC)
	for name, want := range map[string]string{
		"file.txt":       "file.conflict-20260115-123045.txt",
		".bashrc":        ".bashrc.conflict-20260115-123045",
		"archive.tar.gz": "archive.tar.conflict-20260115-123045.gz",
	} {
		stem, ext := ConflictStemExt(name)
		assert.Equal(t, want, ConflictName(stem, ext, made, 1))
	}
	for _, long := range []struct {
		name    string
		ordinal int
		ends    string
	}{
		{name: strings.Repeat("w", 246) + ".txt", ordinal: 1, ends: ".conflict-20260115-123045.txt"},
		{name: strings.Repeat("w", 251) + ".txt", ordinal: 2, ends: ".conflict-20260115-123045-2.txt"},
		{name: strings.Repeat("日", 80) + ".md", ordinal: 1, ends: ".conflict-20260115-123045.md"},
	} {
		stem, ext := ConflictStemExt(long.name)
		got := ConflictName(stem, ext, made, long.ordinal)
		assert.LessOrEqual(t, len(got), synctree.MaxNameBytes)
		assert.True(t, strings.HasSuffix(got, long.ends), got)
		assert.True(t, utf8.ValidString(got))
	}
	got := ConflictName("a", "."+strings.Repeat("e", 240), made, 3)
	assert.LessOrEqual(t, len(got), synctree.MaxNameBytes, "a long extension")
	assert.Contains(t, got, ".conflict-20260115-123045-3")
	// OneDrive refuses a name that ends in a space or a period, wherever the cut falls.
	for _, ext := range []string{"." + strings.Repeat("e ", 126) + "e", "." + strings.Repeat(" e", 126)} {
		got = ConflictName("a", ext, made, 1)
		assert.True(t, strings.HasSuffix(got, "e"), "%q", got)
	}
}
