package syncdecide

import (
	"testing"

	"github.com/stretchr/testify/require"
)

type linkHistory struct {
	name, start string
	steps       []string
	want, same  string
}

// linkHistories are what a user does with a folder and the links to it, and what that ends as.
func linkHistories() []linkHistory {
	return []linkHistory{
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
		{
			// a/y stays as it is and has a second entry in b. The part leaves it out.
			"a link in a folder that another link shows is moved, and what it leads to holds more", "a/y/f w/",
			[]string{
				"here: ln-s a w/l", "sync", "here: mkdir a/x; mv w/l a/x/l; ln-s a/x z", "sync", "here: mv a/x/l b",
			},
			"a/x/ a/y/f w/ z/ b/x/ b/y/f=a/y/f", "a>a a/y>a/y w/l>b w/l/y>b/y",
		},
	}
}

// Validates: R-2.4.6, R-2.4.12
//
// A link leads to a folder it is in, which another link shows, and all that is renamed. The
// link shown that way leads back too, now that the other link is in that folder as well.
// Nobody goes into it any more, so what OneDrive has in it stays.
func TestDecide_WhatWasSeenInALinkThatLeadsBackNowStays(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		p := newPlay(t, seed, "c/x/f p/")
		p.step("here: ln-s c c/x/up; ln-s c/x p/k")
		p.step("sync")
		p.step("here: mv c/x c/w; mv c d; mv p d/p")
		p.settle()
		here := "d/w/f=c/x/f d/w/up/ d/p/k/f=c/x/f d/p/k/up/"
		p.requireEnds(here+" d/p/k/up/x/", here, "c>d c/x>d/w c/x/up>d/w/up p>d/p p/k>d/p/k p/k/up/x>d/p/k/up/x")
	}
}

// Validates: R-2.4.6, R-2.17.1
//
// A link that sync follows and the folder it leads to are two items with one file
// identity here, and so is everything in them. Each stays the item it is, whether
// the decision is made on all of the drive or on a part of it.
func TestDecide_AFolderAndTheLinksToItStayTheItemsTheyAre(t *testing.T) {
	t.Parallel()

	for _, c := range linkHistories() {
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

// Validates: R-2.4.6, R-2.17.1
//
// A folder is renamed that links show, and so is what they show. Each item goes with the
// folder it was in, though its new place there is not the only one of that folder.
func TestDecide_AFolderThatLinksShowIsRenamedInEachPlace(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, start string
		steps       []string
		want, same  string
	}{
		{
			"a folder is renamed that two links show", "a/x/f d/",
			[]string{"here: ln-s a d/l", "sync", "here: ln-s a c", "sync", "here: mv a/x a/y"},
			"a/y/f=a/x/f d/l/y/f=a/x/f c/y/f=a/x/f", "a/x>a/y d/l/x>d/l/y c/x>c/y d/l/x/f>d/l/y/f",
		},
		{
			"a folder at the top is renamed that a link shows", "a/x/f",
			[]string{"here: ln-s a/x z", "sync", "here: mv z b; mv a/x a/y"},
			"a/y/f=a/x/f b/f=a/x/f", "a/x>a/y z>b",
		},
		{
			"a folder is renamed that two links show, and the link made first is removed", "a/x/f",
			[]string{"here: ln-s a k", "sync", "here: ln-s a l", "sync", "here: rm k; mv a/x a/y"},
			"a/y/f=a/x/f l/y/f=a/x/f", "a/x>a/y l/x>l/y l/x/f>l/y/f",
		},
		{
			"a folder is renamed in one that is moved, and has a new link", "q/ P/c/f",
			[]string{"here: mv P/c P/z; mv P q/P; ln-s q/P/z a"},
			"q/P/z/f=P/c/f a/f=P/c/f", "P>q/P P/c>q/P/z P/c/f>q/P/z/f",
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

// Validates: R-2.4.6, R-2.4.12, R-2.17.1
//
// A link that leads nowhere since the file it led to was renamed shows nothing of
// what it is. It has not gone from its place, so the renamed file is the one the
// link led to, and OneDrive keeps what it has of the link until that leads somewhere
// again.
func TestDecide_ABrokenLinkToAFileKeepsItsItem(t *testing.T) {
	t.Parallel()

	for name, to := range map[string]string{
		"renamed in its folder": "c/w", "moved to the link's folder": "a/w",
		"moved to a third folder": "d/w", "moved, with its name": "d/x",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for seed := range int64(caseSeeds) {
				p := newPlay(t, seed, "c/y a/y d/y")
				p.step("here: put c/x =x; ln-s c/x a/l")
				p.step("sync")
				p.step("here: break c/x " + to)
				p.settle()
				rest := "c/y a/y d/y " + to + "=x"
				p.requireEnds(rest+" a/l=x", rest+" a/l=", "")
				p.step("here: ln-s " + to + " a/l")
				p.settle()
				p.requireEnd(rest+" a/l=x", "c/x>"+to+" a/l>a/l")
			}
		})
	}
}

// Validates: R-2.4.6, R-2.4.12, R-2.17.1
//
// The same of a link to a folder, and of what is in it.
func TestDecide_ABrokenLinkKeepsItsItem(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		name, start          string
		steps                []string
		broken, brokenHere   string
		mend, want, sameThen string
	}{
		{
			"the folder is renamed", "c/x/in/f c/y a/f",
			[]string{"here: ln-s c/x a/l", "sync", "here: break c/x c/w"},
			"c/w/in/f=c/x/in/f c/y a/f a/l/in/f=c/x/in/f", "c/w/in/f=c/x/in/f c/y a/f a/l/",
			"here: ln-s c/w a/l", "c/w/in/f=c/x/in/f c/y a/f a/l/in/f=c/x/in/f", "c/x>c/w c/x/in>c/w/in a/l>a/l a/l/in>a/l/in",
		},
		{
			"the folder is renamed, first synced with the link", "c/y a/",
			[]string{"here: mkdir c/x; put c/x/f =f; ln-s c/x a/l", "sync", "here: break c/x c/w"},
			"c/w/f=f c/y a/l/f=f", "c/w/f=f c/y a/l/",
			"here: ln-s c/w a/l", "c/w/f=f c/y a/l/f=f", "c/x>c/w c/x/f>c/w/f a/l>a/l a/l/f>a/l/f",
		},
		{
			"the folder is renamed to be in another, first synced with two links", "c/y a/",
			[]string{"here: mkdir c/x; put c/x/f =f; ln-s c/x a/l; ln-s c/x a/k", "sync", "here: break c/x a/x"},
			"a/x/f=f c/y a/l/f=f a/k/f=f", "a/x/f=f c/y a/l/ a/k/",
			"here: ln-s a/x a/l; rm a/k", "a/x/f=f c/y a/l/f=f", "c/x>a/x c/x/f>a/x/f a/l>a/l a/l/f>a/l/f",
		},
		{
			"the folder is renamed, the link sorts after it", "a/x/in/f a/y c/f",
			[]string{"here: ln-s a/x c/l", "sync", "here: break a/x a/w"},
			"a/w/in/f=a/x/in/f a/y c/f c/l/in/f=a/x/in/f", "a/w/in/f=a/x/in/f a/y c/f c/l/",
			"here: ln-s a/w c/l", "a/w/in/f=a/x/in/f a/y c/f c/l/in/f=a/x/in/f", "a/x>a/w a/x/in>a/w/in c/l>c/l c/l/in>c/l/in",
		},
		{
			"the folder above the one is renamed", "c/x/in/f c/y a/f",
			[]string{"here: ln-s c/x a/l", "sync", "here: break c b"},
			"b/x/in/f=c/x/in/f b/y=c/y a/f a/l/in/f=c/x/in/f", "b/x/in/f=c/x/in/f b/y=c/y a/f a/l/",
			"here: ln-s b/x a/l", "b/x/in/f=c/x/in/f b/y=c/y a/f a/l/in/f=c/x/in/f", "c/x>b/x c/x/in>b/x/in a/l>a/l a/l/in>a/l/in",
		},
		{
			"the folder, one in it and the one the link is in are renamed, all first synced together", "c/y",
			[]string{"here: mkdir a; mkdir c/x; mkdir c/x/in; put c/x/in/f =f; ln-s c/x a/l", "sync", "here: mv c/x/in c/x/on; break c/x c/w; mv a b"},
			"c/w/on/f=f c/y b/l/in/f=f", "c/w/on/f=f c/y b/l/",
			"here: ln-s c/w b/l", "c/w/on/f=f c/y b/l/on/f=f", "a>b c/x>c/w c/x/in>c/w/on a/l>b/l a/l/in>b/l/on",
		},
		{
			"the folder is renamed, and the one it was in is moved into it with the link", "x/f",
			[]string{"here: mkdir c; put c/y =y; mv x c/x", "sync", "here: ln-s c/x c/l", "sync", "here: break c/x w; mv c w/c"},
			"w/f=x/f w/c/y=y w/c/l/f=x/f", "w/f=x/f w/c/y=y w/c/l/",
			"here: rm w/c/l", "w/f=x/f w/c/y=y", "x>w c>w/c",
		},
		{
			"the folder is renamed and one in it moved out, all first synced together", "c/y a/ d/",
			[]string{"here: mkdir c/x; mkdir c/x/in; put c/x/in/f =f; put c/x/g =g; ln-s c/x a/l", "sync", "here: mv c/x/in d/on; mv c/x/g d/h; break c/x c/w"},
			"c/w/ c/y d/on/f=f d/h=g a/l/in/f=f a/l/g=g", "c/w/ c/y d/on/f=f d/h=g a/l/",
			"here: rm a/l", "c/w/ c/y a/ d/on/f=f d/h=g", "c/x>c/w c/x/in>d/on c/x/in/f>d/on/f c/x/g>d/h",
		},
		{
			"the folder is deleted, and the one the link is in, with a link to itself, moved", "d/ T/t",
			[]string{"here: mkdir F; ln-s F F/A; ln-s T F/k", "sync", "here: break T; mv F d/G"},
			"d/G/A/ d/G/k/t=T/t", "d/G/A/ d/G/k/",
			"here: rm d/G/k", "d/G/A/", "F>d/G F/A>d/G/A",
		},
		{
			"the folder is deleted, and the one the link is in moved, with one that has a link to it since moved into it", "d/M/P/f T/t",
			[]string{"here: ln-s T d/M/P/k", "sync", "here: break T; mv d/M/P Q; ln-s Q d/M/P; mv d Q/d"},
			"Q/f=d/M/P/f Q/k/t=T/t Q/d/M/P/", "Q/f=d/M/P/f Q/k/ Q/d/M/P/",
			"here: rm Q/k", "Q/f=d/M/P/f Q/d/M/P/", "d>Q/d d/M>Q/d/M d/M/P>Q d/M/P/f>Q/f",
		},
		{
			"the folder is deleted", "c/x/in/f c/y a/f",
			[]string{"here: ln-s c/x a/l", "sync", "here: break c/x"},
			"c/y a/f a/l/in/f=c/x/in/f", "c/y a/f a/l/",
			"here: rm a/l", "c/y a/f", "",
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
				p.requireEnds(c.broken, c.brokenHere, "")
				p.step(c.mend)
				p.settle()
				p.requireEnd(c.want, c.sameThen)
			}
		})
	}
}

// Validates: R-2.17.1
//
// A folder is renamed, and something that sync leaves alone has its old name since, such
// as a link to it that sync does not follow. No other item is that folder, so it moves.
func TestDecide_ARenamedFolderIsFoundThoughSomethingUnknownHasItsName(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		p := newPlay(t, seed, "d/in/f k/")
		p.step("here: mv d e; mkdir d")
		disk := p.w.sides[Here]
		disk.alone[disk.find("d").id] = true
		p.settle()
		p.requireEnds("e/in/f=d/in/f k/", "d/ e/in/f=d/in/f k/", "d>e d/in>e/in d/in/f>e/in/f")
	}
}

// Validates: R-2.4.6, R-2.4.12, R-2.17.1
//
// The folder that a broken link led to shows at two new places, its own and that of a new
// link. Nothing tells which is which, so the item of the broken link goes to one of them
// and the folder's to the other. What is in the folder is at both, and once the link is
// mended OneDrive has it there again.
func TestDecide_ABrokenLinksItemCanGoToANewLink(t *testing.T) {
	t.Parallel()

	const broken = "c/w/in/f=c/x/in/f c/y a/f e/g e/k/in/f=c/x/in/f"
	for name, steps := range map[string][]string{
		"made with the rename": {"here: break c/x c/w; ln-s c/w e/k", stepSync},
		"made after it":        {"here: break c/x c/w", stepSync, "here: ln-s c/w e/k", stepSync},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for seed := range int64(caseSeeds) {
				p := newPlay(t, seed, "c/x/in/f c/y a/f e/g")
				p.step("here: ln-s c/x a/l")
				p.step(stepSync)
				had := []string{p.itemAt("c/x"), p.itemAt("a/l")}
				for _, step := range steps {
					p.step(step)
				}
				p.requireEnds(broken, broken+" a/l/", "")
				moved := []string{p.itemAt("c/w"), p.itemAt("e/k")}
				require.ElementsMatch(t, had, moved)
				p.step("here: ln-s c/w a/l")
				p.settle()
				p.requireEnd(broken+" a/l/in/f=c/x/in/f", "")
				mended := []string{p.itemAt("c/w"), p.itemAt("e/k")}
				require.Equal(t, moved, mended)
			}
		})
	}
}

// Validates: R-2.4.6, R-2.4.12, R-2.17.1
//
// A file is renamed, a link to it breaks, and another file with the same content gets the
// name the file had. That one is the file's item, as nothing changed there, and so the item
// of the broken link goes to the renamed file. Once the link is mended OneDrive has it again.
func TestDecide_ABrokenLinksItemCanGoToAFileWhosePlaceHasItsEqual(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		p := newPlay(t, seed, "a/y c/y")
		p.step("here: put c/x =x; ln-s c/x a/l")
		p.step(stepSync)
		file, link := p.itemAt("c/x"), p.itemAt("a/l")
		p.step("here: break c/x c/w; put c/x =x")
		p.settle()
		p.requireEnds("a/y c/y c/x=x c/w=x", "a/y c/y c/x=x c/w=x a/l=", "")
		require.Equal(t, []string{file, link}, []string{p.itemAt("c/x"), p.itemAt("c/w")})
		p.step("here: ln-s c/w a/l")
		p.settle()
		p.requireEnd("a/y c/y c/x=x c/w=x a/l=x", "")
	}
}
