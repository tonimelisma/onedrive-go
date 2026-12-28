package syncdecide

import (
	"cmp"
	"fmt"
	"maps"
	"path"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// pairChange is one thing the user does on one side.
type pairChange struct {
	name string
	do   func(u *modelUser, s *fakeSide)
}

const (
	changesNothing = "nothing"
	// pairSeeds is how often each pair is played: an edit saves in place or
	// anew, and steps that can run side by side end in another order.
	pairSeeds = 3
)

// pairStart is the drive before the changes: two files beside each other, two
// folders, and a file in each folder, so that items share a name or a folder.
func pairStart() []string { return []string{"a", "b", "d/", "d/a", "e/", "e/c"} }

// pairChanges are the single changes of every item of pairStart, moves to every
// name in every folder among them, and what makes a new item. A change of two
// items at once is one that frees a name and takes it.
func pairChanges() []pairChange {
	changes := []pairChange{{name: changesNothing, do: func(*modelUser, *fakeSide) {}}}
	add := func(name string, do func(u *modelUser, s *fakeSide)) {
		changes = append(changes, pairChange{name: name, do: do})
	}
	files, folders := []string{"a", "b", "d/a", "e/c"}, []string{"d", "e"}
	for _, item := range slices.Concat(files, folders) {
		add("rm "+item, func(u *modelUser, s *fakeSide) { u.remove(s, s.find(item)) })
		add("rm "+item+", mkdir "+item, func(u *modelUser, s *fakeSide) {
			parent := s.find(item).parent
			u.remove(s, s.find(item))
			u.makeNew(s, parent, path.Base(item), true)
		})
		add("rm "+item+", new "+item, func(u *modelUser, s *fakeSide) {
			parent := s.find(item).parent
			u.remove(s, s.find(item))
			u.makeNew(s, parent, path.Base(item), false)
		})
		for _, folder := range []string{"", "d", "e"} {
			for _, name := range []string{"a", "A", "b", "d", "n"} {
				to := path.Join(folder, name)
				if to == item || folder == item {
					continue
				}
				add("mv "+item+" "+to, func(u *modelUser, s *fakeSide) { u.moveOver(s, item, folder, name) })
			}
		}
	}
	for _, file := range files {
		add("edit "+file, func(u *modelUser, s *fakeSide) { u.edit(s, s.find(file)) })
		add("edit "+file+", mv n", func(u *modelUser, s *fakeSide) {
			t := s.find(file)
			u.edit(s, t)
			u.moveOver(s, file, "", "n")
		})
	}
	for _, two := range [][2]string{{"a", "b"}, {"a", "d/a"}, {"a", "e/c"}, {"a", "d"}, {"d", "e"}} {
		add("swap "+two[0]+" "+two[1], func(u *modelUser, s *fakeSide) { u.swapThese(s, s.find(two[0]), s.find(two[1])) })
	}
	for _, folder := range []string{"", "d", "e"} {
		add("new "+path.Join(folder, "n"), func(u *modelUser, s *fakeSide) { u.makeNew(s, s.idAt(folder), "n", false) })
		add("mkdir "+path.Join(folder, "n"), func(u *modelUser, s *fakeSide) { u.makeNew(s, s.idAt(folder), "n", true) })
	}

	return changes
}

// idAt is the item at a path, empty for the synced folder.
func (s *fakeSide) idAt(p string) string {
	if p == "" {
		return ""
	}

	return s.find(p).id
}

// moveOver moves an item, over what has the name there if anything has.
func (u *modelUser) moveOver(s *fakeSide, item, folder, name string) {
	t, to := s.find(item), s.idAt(folder)
	if at := s.at(to, name); at != nil && at != t {
		if s.isIn(t.id, at.id) {
			return // nothing takes the place of the folder it is in
		}
		u.remove(s, at)
	}
	u.moveTo(s, t, to, name)
}

// playPair has each side do one change to pairStart, and says what must never be. The
// store reads for one decision of storeReadsOneIn, for others with another nth.
func playPair(m *mix, seed int64, nth int, changes [sides]*pairChange) (end *ending) {
	r := newRandomRun(m, seed)
	r.sync.oneIn, r.sync.decided = storeReadsOneIn, nth
	defer func() {
		if p := recover(); p != nil {
			end = &ending{bad: fmt.Sprint("panic: ", p)}
		}
	}()
	end = &ending{rules: r.sync.rules}
	r.sync.confirm = true
	there := r.w.sides[OneDrive]
	for _, entry := range pairStart() {
		folder, name := path.Split(path.Clean(entry))
		r.user.makeNew(there, there.idAt(path.Clean("/" + folder)[1:]), name, entry[len(entry)-1] == '/')
	}
	there.remember()
	if end.bad = r.endAlike(); end.bad != "" {
		return end
	}
	ids := map[int]string{}
	for id, t := range there.things {
		ids[t.origin] = id
	}
	clear(r.user.anew)
	for side, change := range changes {
		change.do(r.user, r.w.sides[side])
		r.w.sides[side].remember()
	}
	want := [sides]map[string]string{r.w.sides[Here].tree(), there.tree()}
	if end.bad = r.endAlike(); end.bad != "" {
		return end
	}
	for side := range changes {
		if changes[side].name == changesNothing {
			end.bad = cmp.Or(end.bad, r.gotExactly(want[Side(side).Other()], Side(side), ids))
		}
	}

	if end.bad == "" {
		r.judge(end)
	}

	return end
}

// gotExactly says how what the side that did nothing got differs from what the
// other one had. What a move here brought to OneDrive stays the item it was.
func (r *randomRun) gotExactly(want map[string]string, idle Side, ids map[int]string) string {
	there := r.w.sides[OneDrive]
	if got := there.tree(); !maps.Equal(want, got) {
		return fmt.Sprintf("wrong tree: %v instead of %v", got, want)
	}
	for id, t := range there.things {
		if was := ids[t.origin]; idle == OneDrive && was != "" && was != id && !r.user.anew[t.origin] {
			return fmt.Sprintf("another item: %s is %s", was, id)
		}
	}

	return ""
}

// endAlike syncs until nothing is left to do and says why the sides then differ.
func (r *randomRun) endAlike() string {
	err := r.settle(false)
	if err == nil {
		err = r.sameTrees(nil)
	}
	r.user.seen(err == nil)
	if err != nil {
		return err.Error()
	}

	return ""
}

// Validates: R-2.1.1, R-2.2.6, R-2.3.1, R-2.17.1, R-2.17.2, R-2.17.3, R-2.17.4, R-2.17.6
//
// Every single change here with every single change on OneDrive, of one item or
// of two that share a name or a folder. Whatever the pair, the sides end alike
// and nothing is left to do; every content the user wants is there, as often as
// they want it; nothing they removed is, unless the other side changed it; and
// what one side alone did, the other has exactly.
func TestDecide_EveryPairOfChanges(t *testing.T) {
	syncfixture.SkipInShort(t)
	t.Parallel()

	changes := pairChanges()
	require.Greater(t, len(changes), 90)
	mixes := []mix{{name: "plain"}, {name: "no birth times", noBirthTimes: true, reuses: true}, {name: "altered", alters: true}}
	if syncfixture.RaceDetectorEnabled {
		mixes = mixes[1:2] // a pair runs in one goroutine, which one mix shows
	}
	for _, m := range mixes {
		seeds := int64(1)
		if m.name == "plain" {
			seeds = pairSeeds
		}
		for i := range changes {
			t.Run(m.name+"/"+changes[i].name, func(t *testing.T) {
				t.Parallel()

				for j := range changes {
					for seed := range seeds {
						end := playPair(&m, seed, i+j+int(seed), [sides]*pairChange{&changes[i], &changes[j]})
						said := []any{"%s: here %s, there %s, seed %d", m.name, changes[i].name, changes[j].name, seed}
						assert.Empty(t, end.bad, said...)
						assert.Empty(t, end.returned, said...)
						assert.Empty(t, end.twice, said...)
					}
				}
			})
		}
	}
}
