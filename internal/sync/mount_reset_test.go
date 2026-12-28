package sync

import (
	"fmt"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// resetState does what `drive reset-sync-state` does.
func (d *diskDrive) resetState() {
	d.t.Helper()
	require.NoError(d.t, d.eng.Close(d.t.Context()))
	require.NoError(d.t, syncstore.ResetStateDB(d.t.Context(), filepath.Join(d.dir, "test.db"), synctest.TestLogger(d.t)))
	d.open()
}

func (d *diskDrive) move(from, to string) {
	d.t.Helper()
	require.NoError(d.t, os.Rename(d.at(from), d.at(to)))
}

// Validates: R-6.2.18, R-2.5.9
//
// The user has the folder synced that is there where a disk was: what is the same stays, both
// versions of what differs are kept, each side gets what it lacks, and from then on the
// folder is synced like any other.
func TestRunOnce_AResetInPlaceOfADiskMergesTheFolderWithOneDrive(t *testing.T) {
	t.Parallel()

	d := newDiskDrive(t, syncdomain.ContentFilterConfig{CrossFilesystems: true})
	photos := d.mountPoint("photos")
	d.mount(d.disk(map[string]string{"same.jpg": "same", "differs.jpg": "of the disk", "in/gone.jpg": "gone"}), photos)
	d.sync()
	d.unmount(photos)
	for path, content := range map[string]string{"same.jpg": "same", "differs.jpg": "of the folder", "new.jpg": "only here"} {
		syncfixture.WriteTestFile(t, photos, path, content)
	}
	d.sync()
	d.requireDiskMissing("photos")
	uploads := d.remote.uploads

	d.resetState()
	d.sync()

	d.requireAllSynced()
	require.Empty(t, d.remote.deletes)
	require.Equal(t, uploads+2, d.remote.uploads, "the new file and the other version")
	requireScenarioLocalFile(t, d.root, "photos/in/gone.jpg", "gone")
	there := d.remote.tree()
	assert.Equal(t, "same", there["photos/same.jpg"])
	assert.Equal(t, "only here", there["photos/new.jpg"])
	assert.Equal(t, "gone", there["photos/in/gone.jpg"])
	assert.True(t, holds(there, "of the disk") && holds(there, "of the folder"), there)

	require.NoError(t, os.Remove(filepath.Join(photos, "same.jpg")))
	d.sync()
	assert.Len(t, d.remote.deletes, 1, "it is the synced folder now")
}

func holds(tree map[string]string, content string) bool {
	for _, has := range tree {
		if has == content {
			return true
		}
	}

	return false
}

// Validates: R-6.2.18, R-2.5.9
//
// What went missing elsewhere while a folder was out of sight may be in it: the user moved it
// there, and a disk covered the folder before sync ran. After a reset it comes down again, and
// nothing is deleted.
func TestRunOnce_AResetBringsBackWhatWasMovedIntoAFolderOutOfSight(t *testing.T) {
	t.Parallel()

	before := map[string]string{
		"photos/a.jpg": "a", "moved.txt": "moved", "papers/one.txt": "one", "papers/in/two.txt": "two",
	}
	for name, c := range map[string]struct {
		moves   func(d *diskDrive)
		missing string
	}{
		"moved":                   {func(d *diskDrive) { d.move("moved.txt", "photos/moved.txt") }, "moved.txt"},
		"moved and renamed":       {func(d *diskDrive) { d.move("moved.txt", "photos/other.txt") }, "moved.txt"},
		"a folder with its files": {func(d *diskDrive) { d.move("papers", "photos/papers") }, "papers/one.txt"},
		"deleted": {func(d *diskDrive) { // nobody can tell it from a move
			require.NoError(d.t, os.Remove(d.at("moved.txt")))
		}, "moved.txt"},
	} {
		for _, edited := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, edited online %v", name, edited), func(t *testing.T) {
				t.Parallel()

				d := newDiskDrive(t, syncdomain.ContentFilterConfig{CrossFilesystems: true})
				want := map[string]string{}
				for path, content := range before {
					syncfixture.WriteTestFile(t, d.root, path, content)
					want[path] = content
				}
				d.sync()
				d.requireOnOneDrive(want, "synced")

				c.moves(d)
				d.mount(d.disk(map[string]string{"new.jpg": "of the disk"}), d.at("photos"))
				d.sync()
				d.requireOnOneDrive(want, "covered")
				d.requireDiskMissing("photos")
				if edited {
					d.remote.putFileAt(t, c.missing, "edited there")
					want[c.missing] = "edited there"
				}

				d.resetState()
				d.sync()
				want["photos/new.jpg"] = "of the disk"
				d.requireOnOneDrive(want, "reset")
				for path, content := range want {
					requireScenarioLocalFile(t, d.root, path, content)
				}
				d.requireAllSynced()

				require.NoError(t, os.Remove(d.at(c.missing)))
				d.sync()
				require.Len(t, d.remote.deletes, 1, "what is deleted from now on is deleted")
			})
		}
	}
}

// placings are all ways in which the disks 1 to 3 can be at the places 1 to 3, 0 for a place
// that has none.
func placings() (all [][3]int) {
	for i := range 4 * 4 * 4 {
		at := [3]int{i / 16, i / 4 % 4, i % 4}
		isTwice := false
		for disk := 1; disk <= 3; disk++ {
			n := 0
			for _, has := range at {
				if has == disk {
					n++
				}
			}
			isTwice = isTwice || n > 1
		}
		if !isTwice {
			all = append(all, at)
		}
	}

	return all
}

// resetCase is where the disks 1 to 3 are when the state is reset, whether a sync ran before
// that, and whether files were on their way from the first disk to the second.
type resetCase struct {
	at          [3]int
	seen, moved bool
}

func (c resetCase) flags() (seen, moved int) {
	if c.seen {
		seen = 1
	}
	if c.moved {
		moved = 1
	}

	return seen, moved
}

// exactly has which disk is at each place.
func (c resetCase) exactly() [5]int {
	seen, moved := c.flags()

	return [5]int{c.at[0], c.at[1], c.at[2], seen, moved}
}

// roughly has whether each place has no disk, its own or another one.
func (c resetCase) roughly() [5]int {
	is := c.exactly()
	for i, disk := range c.at {
		switch disk {
		case 0:
		case i + 1:
			is[i] = 1
		default:
			is[i] = 2
		}
	}

	return is
}

// resetCases are cases in which each combination of n values that a case can have occurs:
// first the kept ones, then always the one with the most combinations that none has yet.
func resetCases(n int, values func(resetCase) [5]int, kept ...resetCase) []resetCase {
	type combination struct {
		of     int // which values, as bits
		values [5]int
	}
	missing := func(c resetCase, have map[combination]bool) (found []combination) {
		for of := range 1 << 5 {
			if bits.OnesCount(uint(of)) != n {
				continue
			}
			x := combination{of: of, values: values(c)}
			for i := range x.values {
				if of&(1<<i) == 0 {
					x.values[i] = 0
				}
			}
			if !have[x] {
				found = append(found, x)
			}
		}

		return found
	}
	have, chosen := map[combination]bool{}, []resetCase{}
	choose := func(c resetCase) {
		for _, x := range missing(c, have) {
			have[x] = true
		}
		chosen = append(chosen, c)
	}
	for _, c := range kept {
		choose(c)
	}
	for {
		var best resetCase
		most := 0
		for _, at := range placings() {
			for _, seen := range []bool{false, true} {
				for _, moved := range []bool{false, true} {
					c := resetCase{at: at, seen: seen, moved: moved}
					if adds := len(missing(c, have)); adds > most {
						best, most = c, adds
					}
				}
			}
		}
		if most == 0 {
			return chosen
		}
		choose(best)
	}
}

// Validates: R-6.2.15, R-6.2.18, R-2.5.9
//
// Three synced disks end up at each other's places or nowhere, in all ways, and the state is
// reset then, whether a sync ran before that or not, and whether files were on their way from
// the first disk to the second or not. Nothing is deleted, neither by the sync after the reset
// nor once the disks are back at their own places nor after a second reset. Each three of
// where the disks are, whether a sync ran and whether files were moved occur together, and in
// short each two, with only whether a place has no disk, its own or another one. The first four
// are always there. Two disks that changed places and three in a ring, synced so, have failed
// here before; the others are two that moved up a place, and one alone at another's place.
func TestRunOnce_AResetWithDisksAtEachOthersPlacesDeletesNothing(t *testing.T) {
	t.Parallel()

	ways, values := 3, resetCase.exactly
	if testing.Short() {
		ways, values = 2, resetCase.roughly
	}
	for _, c := range resetCases(ways, values,
		resetCase{at: [3]int{2, 1, 3}, seen: true}, resetCase{at: [3]int{2, 3, 1}, seen: true},
		resetCase{at: [3]int{2, 3, 0}, seen: true}, resetCase{at: [3]int{0, 0, 1}, moved: true},
	) {
		t.Run(fmt.Sprintf("%v, synced so %v, files moved %v", c.at, c.seen, c.moved), func(t *testing.T) {
			t.Parallel()
			runReset(newDiskDrive(t, syncdomain.ContentFilterConfig{CrossFilesystems: true}), c.at, c.seen, c.moved)
		})
	}
}

func runReset(d *diskDrive, at [3]int, seen, moved bool) {
	d.t.Helper()
	places, disks := []string{"p1", "up/p2", "p3"}, make([]string, 3)
	var want []string // two disks that changed places have moved, with their files
	for i, place := range places {
		file, inIt := fmt.Sprintf("%d.jpg", i+1), fmt.Sprintf("in/%d.jpg", i+1)
		disks[i] = d.disk(map[string]string{file: "content of " + file, inIt: "content of " + inIt})
		want = append(want, "content of "+file, "content of "+inIt)
		d.mount(disks[i], d.mountPoint(place))
	}
	place := func(at [3]int) {
		for i, disk := range at {
			if disk > 0 {
				d.mount(disks[disk-1], d.at(places[i]))
			}
		}
	}
	take := func(at [3]int) {
		for i, disk := range at {
			if disk > 0 {
				d.unmount(d.at(places[i]))
			}
		}
	}
	deletes := 0
	requireKept := func(when string) {
		have := d.remote.tree()
		for _, content := range want {
			require.True(d.t, holds(have, content), "%s: %s in %v", when, content, have)
		}
		require.Len(d.t, d.remote.deletes, deletes, when)
	}
	own := [3]int{1, 2, 3}
	d.sync()
	requireKept("synced")

	if moved { // one file is, and of the other the first copy is still there
		syncfixture.WriteTestFile(d.t, d.at(places[1]), "1.jpg", "content of 1.jpg")
		require.NoError(d.t, os.Remove(d.at(places[0]+"/1.jpg")))
		syncfixture.WriteTestFile(d.t, d.at(places[1]), "in/1.jpg", "content of in/1.jpg")
	}
	take(own)
	place(at)
	if seen {
		d.sync()
		if moved && !slices.Contains(at[:], 0) { // with every disk there, its old item goes
			deletes = 1
		}
		requireKept("at other places")
	}
	d.resetState()
	d.sync()
	requireKept("reset")
	d.requireAllSynced()

	take(at)
	place(own)
	d.sync()
	requireKept("at their own places")
	d.resetState()
	d.sync()
	requireKept("reset again")
	d.requireAllSynced()
}
