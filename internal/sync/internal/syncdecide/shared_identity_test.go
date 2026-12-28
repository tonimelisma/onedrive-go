package syncdecide

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// Validates: R-2.4.6, R-2.17.1
//
// A link that sync follows and the folder it leads to are two items with one file
// identity here, and so is everything in them. Each stays the item it is, whether
// the decision is made on all of the drive or on a part of it.
func TestDecide_AFolderAndTheLinksToItStayTheItemsTheyAre(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, start string
		steps       []string
		want, same  string
	}{
		{
			"a link is made to a synced folder", "c/x/in/f c/y a/",
			[]string{"here: ln-s c/x a/l; put a/f =f; put c/z =z"},
			"c/x/in/f c/y c/z=z a/f=f a/l/in/f=c/x/in/f", "c/x>c/x c/x/in>c/x/in c/x/in/f>c/x/in/f",
		},
		{
			"a file is made in the folder", "c/x/ c/y a/",
			[]string{"here: ln-s c/x a/l; put a/f =f", "sync", "here: put c/x/z =z"},
			"c/x/z=z c/y a/f=f a/l/z=z", "c/x>c/x a/l>a/l",
		},
		{
			"the folder above the one is renamed", "c/x/in/f c/y a/f",
			[]string{"here: ln-s c/x a/l", "sync", "here: mv c b"},
			"b/x/in/f=c/x/in/f b/y=c/y a/f a/l/in/f=c/x/in/f", "c/x>b/x c/x/in>b/x/in a/l>a/l a/l/in>a/l/in a/l/in/f>a/l/in/f",
		},
		{
			"the folder itself is renamed", "c/x/in/f c/y a/f",
			[]string{"here: ln-s c/x a/l", "sync", "here: mv c/x c/w"},
			"c/w/in/f=c/x/in/f c/y a/f a/l/in/f=c/x/in/f", "c/x>c/w c/x/in>c/w/in a/l>a/l a/l/in>a/l/in",
		},
		{
			"the link is renamed", "c/x/in/f c/y a/f",
			[]string{"here: ln-s c/x a/l", "sync", "here: mv a/l a/b"},
			"c/x/in/f c/y a/f a/b/in/f=c/x/in/f", "c/x>c/x c/x/in>c/x/in a/l>a/b a/l/in>a/b/in",
		},
		{
			"the link is taken away", "c/x/in/f c/y a/f",
			[]string{"here: ln-s c/x a/l", "sync", "here: rm a/l"},
			"c/x/in/f c/y a/f", "c/x>c/x c/x/in>c/x/in c/x/in/f>c/x/in/f",
		},
		{
			"a link to the folder above is made, that folder renamed", "c/x/in/f c/y a/f",
			[]string{"here: ln-s c a/l", "sync", "here: mv c d; put a/new =n"},
			"d/x/in/f=c/x/in/f d/y=c/y a/f a/new=n a/l/x/in/f=c/x/in/f a/l/y=c/y",
			"c>d c/x>d/x c/x/in>d/x/in a/l>a/l a/l/x>a/l/x a/l/x/in>a/l/x/in",
		},
		{
			"both the folder and the link are renamed", "c/x/in/f a/",
			[]string{"here: ln-s c/x a/l", "sync", "here: mv c/x x; mv a/l l"},
			"x/in/f=c/x/in/f l/in/f=c/x/in/f c/ a/", "",
		},
		{
			"the folder that two links are in is made again", "c/x/f p/",
			[]string{
				"here: ln-s c/x p/l; ln-s c/x p/k", "sync", "here: put c/x/of-k =k", "sync",
				"here: rm p; mkdir p; ln-s c/x p/k; ln-s c/x p/l",
			},
			"c/x/f c/x/of-k=k p/l/f=c/x/f p/l/of-k=k p/k/f=c/x/f p/k/of-k=k", "p/l>p/l p/k>p/k p/l/f>p/l/f p/k/f>p/k/f",
		},
		{
			"the folder that two links are in is made again, the other first", "c/x/f p/",
			[]string{
				"here: ln-s c/x p/l; ln-s c/x p/k", "sync",
				"here: rm p; mkdir p; ln-s c/x p/l; ln-s c/x p/k",
			},
			"c/x/f p/l/f=c/x/f p/k/f=c/x/f", "p/l>p/l p/k>p/k p/l/f>p/l/f p/k/f>p/k/f",
		},
		{
			"two folders that links lead to change which is in which", "c/x/f p/",
			[]string{"here: ln-s c p/l; ln-s c/x p/k", "sync", "here: mv c/x t; mv c t/c"},
			"t/f=c/x/f t/c/ p/l/ p/k/f=c/x/f p/k/c/", "c/x>t c>t/c p/l>p/l p/k>p/k",
		},
		{
			"a link leads to a folder it is in, and all that is renamed", "c/x/f p/",
			[]string{"here: ln-s c c/x/up; ln-s c/x p/k", "sync", "here: mv c/x c/w; mv c d; mv p d/p"},
			"d/w/f=c/x/f d/w/up/ d/p/k/f=c/x/f d/p/k/up/", "c>d c/x>d/w c/x/up>d/w/up p>d/p p/k>d/p/k",
		},
		{
			// Of the whole drive two folders here have the identity of g/f and are not
			// where they were; of the part, one item has it.
			"a link is renamed, and a folder that a link leads to and another is in", "g/f/a h/ e/ z/w/v/",
			[]string{
				"here: ln-s g/f h/q", "sync", "here: mkdir d; mkdir d/P; ln-s g/f d/P/l; ln-s d/P e/s", "sync",
				"here: mv h/q z/w/v/q2; mv d/P d/P2",
			},
			"g/f/a h/ e/s/l/a=g/f/a z/w/v/q2/a=g/f/a d/P2/l/a=g/f/a",
			"g/f>g/f h/q>z/w/v/q2 d/P>d/P2 d/P/l>d/P2/l e/s>e/s e/s/l>e/s/l",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			for seed := range int64(caseSeeds) {
				p := newPlay(t, seed, c.start)
				for _, step := range c.steps {
					p.step(step)
				}
				p.settle()
				p.requireEnd(c.want, c.same)
			}
		})
	}
}

// Validates: R-2.17.1, R-2.17.4
//
// The user deletes a folder while sync is about to make another, which gets its number on
// a disk that tells no birth times, and then renames the folder around the new one. The
// new folder stands where sync made it, so it is that item, and not the deleted one moved.
func TestDecide_AFolderMadeWithTheNumberOfADeletedOneIsNotThatOne(t *testing.T) {
	t.Parallel()

	reused := 0
	for seed := range int64(caseSeeds) {
		w := newFakeWorld(seed)
		w.reuses, w.noBirthTimes = true, true
		p := newPlayOn(t, w, "a/x/ b/p/")
		p.step("onedrive: mkdir b/p/c; put b/p/c/g =g")
		require.NoError(t, p.sync.decide())
		p.step("here: rm a/x")
		_, err := p.sync.carryOut()
		require.NoError(t, err)
		if w.sides[Here].find("b/p/c").number != p.inodes["a/x"] {
			continue // the disk took another
		}
		reused++
		p.rememberItems()
		p.step("here: mv b/p b/p2")
		p.step("onedrive: put a/x/new =new")
		p.settle()
		p.requireEnd("a/x/new=new b/p2/c/g=g", "a/x>a/x b/p>b/p2 b/p/c>b/p2/c")
	}
	require.Positive(t, reused)
}

// Validates: R-2.17.1, R-2.17.4
//
// What sync has seen deleted comes last, also for a folder that is matched for the sake of
// one in it: a folder that sync made has the number of one that is deleted here and not
// yet on OneDrive, and the user moves another into it and renames it.
func TestDecide_AFolderWithTheNumberOfADeletedOneIsNotThatOneForWhatIsInIt(t *testing.T) {
	t.Parallel()

	reused := 0
	for seed := range int64(caseSeeds) {
		w := newFakeWorld(seed)
		w.reuses, w.noBirthTimes = true, true
		p := newPlayOn(t, w, "a/x/ k/c/f")
		p.sync.refuses = func(step *Step) bool { return step.Kind == Delete }
		p.step("here: rm a/x")
		p.syncOnce()
		p.step("onedrive: mkdir q")
		p.syncOnce()
		if w.sides[Here].find("q").number != p.inodes["a/x"] {
			continue // the disk took another
		}
		reused++
		p.rememberItems()
		p.step("here: mv k/c q/c; mv q r")
		p.sync.refuses = func(*Step) bool { return false }
		p.settle()
		p.requireEnd("k/ a/ r/c/f=k/c/f", "q>r k/c>r/c")
	}
	require.Positive(t, reused)
}
