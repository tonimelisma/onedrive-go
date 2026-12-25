package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// onOneDrive are the steps of a decision on OneDrive, and what the item with the
// key is here afterwards.
func onOneDrive(t *testing.T, known Known, look *Look, key Key) (steps []StepKind, here Presence) {
	t.Helper()

	seen, reads, err := Recognize(known, look)
	require.NoError(t, err)
	require.Empty(t, reads)
	decision, err := Decide(seen, &Policy{})
	require.NoError(t, err)
	here = seen.by[key].Sides[Here].Presence
	ready := OpenWork(decision, syncdomain.SyncBidirectional).Ready()
	for i := range ready {
		if ready[i].Side == OneDrive {
			steps = append(steps, ready[i].Kind)
		}
	}

	return steps, here
}

// Validates: R-2.4.8
//
// In a tree that is being let go of, what is missing here was let go: no delete
// on OneDrive follows, also when it can only not be seen or something sync leaves
// alone has its name. Nor is anything elsewhere here taken for it, which would
// move it on OneDrive: not a copy, and not the file itself, moved by the user.
func TestDecide_WhatIsMissingInATreeBeingLetGoOfWasLetGo(t *testing.T) {
	t.Parallel()

	const folder, file = Key(2), Key(3)                    // moved/folder-00000 and a file in it
	remove := func(look *Look, ref string) (taken Entry) { // with what is in it
		look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool {
			if e.Ref == ref {
				taken = e
			}

			return e.Ref == ref || e.Parent == ref
		})

		return taken
	}
	putAtTop := func(look *Look, e *Entry) {
		e.Ref, e.Parent, e.Name = "at the top", "", "away"
		look[Here].Entries = append(look[Here].Entries, *e)
	}
	for _, tc := range []struct {
		name   string
		key    Key
		change func(known *Known, look *Look)
		// synced is the step that follows on OneDrive in a tree that is synced.
		synced StepKind
	}{
		{name: "missing", key: file, synced: Delete, change: func(_ *Known, look *Look) { remove(look, "3") }},
		{name: "in a part that cannot be read", key: file, change: func(_ *Known, look *Look) {
			remove(look, "3")
			look[Here].Unread = look[Here].Began
		}},
		{name: "something left alone has its name", key: file, change: func(_ *Known, look *Look) {
			link := remove(look, "3")
			link.LeftAlone, link.Facts = true, Facts{}
			look[Here].Entries = append(look[Here].Entries, link)
		}},
		{name: "a copy of it where the disk tells no identities", key: file, synced: Move, change: func(known *Known, look *Look) {
			known.Items[file-1].Sides[Here].Facts.HasIdentity = false
			copied := remove(look, "3")
			copied.Facts.HasIdentity = false
			putAtTop(look, &copied)
		}},
		{name: "a copy of it with its inode number", key: file, synced: Move, change: func(known *Known, look *Look) {
			known.Items[file-1].Sides[Here].Facts.Identity.BirthTime = 0
			putAtTop(look, new(remove(look, "3")))
		}},
		{name: "a folder with its inode number", key: folder, synced: Move, change: func(known *Known, look *Look) {
			known.Items[folder-1].Sides[Here].Facts.Identity.BirthTime = 0
			putAtTop(look, new(remove(look, "2")))
		}},
		{name: "itself, moved by the user", key: file, synced: Move, change: func(_ *Known, look *Look) {
			putAtTop(look, new(remove(look, "3")))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			for _, releasing := range []bool{false, true} {
				known, look := benchDrive(2 * benchFilesPerFolder)
				known.Releasing = releasing
				tc.change(&known, look)

				steps, here := onOneDrive(t, known, look, tc.key)

				if !releasing {
					if tc.synced != "" {
						assert.Contains(t, steps, tc.synced, "releasing %t", releasing)
					}

					continue
				}
				assert.Equal(t, None, here, "it was let go")
				assert.NotContains(t, steps, Delete)
				assert.NotContains(t, steps, Move)
			}
		})
	}
}
