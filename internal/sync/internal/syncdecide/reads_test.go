package syncdecide

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// Validates: R-2.4.20
//
// A listing from before a folder went still shows it and all that was in it.
func TestRecognize_ADeletedFolderCostsOneRead(t *testing.T) {
	t.Parallel()

	start := "d/x"
	for i := range 50 {
		start += fmt.Sprintf(" d/f%d", i)
	}
	p := newPlay(t, 1, start)
	old := p.w.sides[OneDrive].list()
	p.step("here: mv d e")
	p.settle()
	p.step("onedrive: rm e")
	p.sync.serve = &old
	require.NoError(t, p.sync.decide())
	require.Len(t, p.sync.reads, 1)
}

// Validates: R-2.4.20
//
// A listing that has one of two moves already shows two folders in each other.
// Both are read. What is still in itself then was caught in the middle of a
// change, and is left as it is.
func TestRecognize_FoldersListedInEachOther(t *testing.T) {
	t.Parallel()

	for _, answered := range []bool{true, false} {
		p := newPlay(t, 1, "a/b/f x")
		old := p.w.sides[OneDrive].list()
		p.step("onedrive: mv a/b b; mv a b/a")
		half := p.w.sides[OneDrive].list()
		for i := range half.Entries {
			if half.Entries[i].Ref == p.ids["a/b"] {
				half.Entries[i] = old.Entries[slices.IndexFunc(old.Entries, func(e Entry) bool { return e.Ref == p.ids["a/b"] })]
			}
		}
		p.sync.serve = &half
		if answered {
			require.NoError(t, p.sync.decide())
			require.ElementsMatch(t, []Read{{Ref: p.ids["a"]}, {Ref: p.ids["a/b"]}}, p.sync.reads)
			p.settle()
			p.requireEnd("b/a/ b/f=a/b/f x", "a>b/a a/b>b")

			continue
		}
		half.Answers = map[Read]*Entry{}
		for i := range half.Entries {
			half.Answers[Read{Ref: half.Entries[i].Ref}] = &half.Entries[i]
		}
		d, err := decideOn(t, p.sync.known(), &Look{OneDrive: half, Here: p.w.sides[Here].list()}, &Policy{Now: modelNow()})
		require.NoError(t, err)
		require.Empty(t, d.Items)
		require.Empty(t, d.Removed)
	}
}
