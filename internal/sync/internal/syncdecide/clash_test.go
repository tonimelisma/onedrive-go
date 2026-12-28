package syncdecide

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.17.6, R-2.17.11
//
// Two folders at one name on the two sides become one when nothing here stays in
// the one OneDrive has. What OneDrive put into it does not count: it is not here.
func TestDecide_AFolderMovedToWhereANewOneIs(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		p := newPlay(t, seed, "d/")
		p.step("here: mkdir n; put n/k =K")
		p.step("onedrive: mv d n; put n/new =N")
		p.settle()
		p.requireEnd("n/k=K n/new=N", "d/>n/")
	}
}

// Validates: R-2.17.11
//
// The folder this computer had before goes where it is here, in a folder that
// becomes one with OneDrive's in the same decision.
func TestDecide_TheFolderBeforeIsInOneThatIsJoinedToo(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		for _, order := range []string{"here: mkdir n; mkdir p; mv d p/d; put n/k =K", "here: mkdir p; mv d p/d; mkdir n; put n/k =K"} {
			p := newPlay(t, seed, "d/")
			p.step(order)
			p.step("onedrive: mv d n; mkdir p; put p/r =R")
			require.NoError(t, p.sync.decide())
			for _, x := range p.sync.decision.seen.rows {
				if held := &x.Sides[Here]; held.Presence == Has {
					at, err := PathOf(func(key Key) (*Item, error) { return &p.sync.decision.seen.by[key].Item, nil }, Here, held.On())
					require.NoError(t, err)
					require.Contains(t, p.w.sides[Here].tree(), at)
				}
			}
			p.settle()
			p.requireEnd("n/k=K p/r=R", "d/>n/")
		}
	}
}

// Validates: R-2.12.2
//
// A folder that holds something sync leaves alone, on either side, is not empty:
// it does not give way, so it is deleted on neither side.
func TestDecide_AFolderWithWhatIsLeftAloneDoesNotGiveWay(t *testing.T) {
	t.Parallel()

	for side, word := range map[Side]string{Here: "here", OneDrive: "onedrive"} {
		p := newPlay(t, 1, "a/ b/g")
		p.step(word + ": put a/mine =mine")
		s := p.w.sides[side]
		s.alone[s.find("a/mine").id] = true
		p.step("here: mv a n")
		p.step("onedrive: mv b n")
		p.settle()
		require.Equal(t, "mine", shown(s.tree())["n.conflict-*/mine"], "%s: %v, %v", word, s.tree(), p.sync.decision.Notes)
		require.Equal(t, p.ids["b"], p.itemAt("n"))
		require.Equal(t, p.ids["a"], p.itemAt("n.conflict-*"))
	}
}

// Validates: R-6.2.15
//
// A new folder that both sides have becomes one, and what sync leaves alone in it here, such as
// a disk that it does not go into, is still left alone: what OneDrive has at that name is not
// put into it.
func TestDecide_NothingGoesIntoWhatIsLeftAloneInAFolderThatIsJoined(t *testing.T) {
	t.Parallel()

	for folder, made := range map[string]string{"n": "mkdir n", "n/k": "mkdir n; mkdir n/k"} {
		p := newPlay(t, 1, "")
		p.step("here: " + made + "; mkdir " + folder + "/disk; put " + folder + "/disk/own =own")
		disk := p.w.sides[Here]
		disk.alone[disk.find(folder+"/disk").id] = true
		p.step("onedrive: " + made + "; mkdir " + folder + "/disk; put " + folder + "/disk/r =R; put " + folder + "/s =S")
		require.NoError(t, p.sync.decide())
		for _, step := range OpenWork(p.sync.decision, syncdomain.SyncBidirectional).Ready() {
			require.NotEqual(t, "disk", step.To.Name, "%s: %+v", folder, step)
		}
		p.settle()
		require.Equal(t, "own", shown(disk.tree())[folder+"/disk/own"], folder)
		require.Contains(t, shown(p.w.sides[OneDrive].tree()), folder+"/disk/r", folder)
	}
}

// Validates: R-2.4.19, R-2.17.13
//
// The name of a shared folder counts as free in a folder that is joined too, since that one
// makes room: a folder that OneDrive put there gives its own name up.
func TestWork_ASharedFolderInAFolderThatIsJoinedMakesRoom(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "d/a")
	p.step("here: mkdir n; mkdir n/team")
	p.share(Here, "n/team")
	p.step("onedrive: mkdir n; mv d n/team")
	require.NoError(t, p.sync.decide())
	require.Equal(t, leaves, p.keeps(Foresee(p.sync.decision, nil), Here, "d"))
}

// Validates: R-2.4.17
//
// A new folder here that cannot be read becomes one with OneDrive's of its name,
// and nothing is put into it until it can be read.
func TestDecide_NothingGoesIntoAnUnreadableFolderThatIsJoined(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "")
	p.step("here: mkdir n")
	require.NoError(t, p.sync.decide()) // it is known, and not made on OneDrive yet
	disk := p.w.sides[Here]
	disk.dark[disk.find("n").id] = true
	p.step("onedrive: mkdir n; put n/r =R")
	require.Zero(t, p.syncOnce())
	clear(disk.dark)
	p.settle()
	p.requireEnd("n/r=R", "")
}

// Validates: R-2.17.10
//
// A file made here that is the one OneDrive has, after OneDrive's had several
// contents: nothing is copied.
func TestDecide_AFileJoinedToAnEditedOneIsNotCopied(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "")
	for _, content := range []string{"R", "S", "T"} {
		p.step("onedrive: put a =" + content)
		require.NoError(t, p.sync.decide())
	}
	p.step("here: put a =T")
	require.Zero(t, p.syncOnce())
	p.requireEnd("a=T", "")
}

// Validates: R-2.17.11
//
// A new folder that gives way counts as lost by the side that never had it, where
// the other has it: the delete that follows is one like any other.
func TestDecide_AFolderThatGivesWayIsLostByTheOtherSide(t *testing.T) {
	t.Parallel()

	p := newPlay(t, 1, "d/f")
	p.step("here: mv d n")
	p.step("onedrive: mkdir n")
	require.NoError(t, p.sync.decide())
	x := p.sync.decision.seen.rows[2]
	require.False(t, x.lives)
	require.Equal(t, Has, x.Sides[OneDrive].Presence)
	require.Equal(t, Held{Presence: Gone, Place: Place{Parent: Root, Name: "n"}}, x.Sides[Here])
	p.settle()
	p.requireEnd("n/f=d/f", "d>n")
}
