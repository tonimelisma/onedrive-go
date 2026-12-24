package syncdecide

import (
	"testing"
)

const caseSeeds = 8

// writtenCase is a history with one exact end, whatever order its steps run
// in.
type writtenCase struct {
	name, start string
	steps       []string
	want, same  string
}

func decideCases() []writtenCase {
	return []writtenCase{
		{
			"a folder renamed here and deleted there lives whole", "old/thesis old/junk",
			[]string{"here: mv old kept", "onedrive: rm old"},
			"kept/thesis=old/thesis kept/junk=old/junk", "",
		},
		{
			"a folder moved there and deleted here lives whole", "old/thesis old/junk x/",
			[]string{"onedrive: mv old x/old", "here: rm old"},
			"x/old/thesis=old/thesis x/old/junk=old/junk", "old>x/old",
		},
		{
			"a file moved out there, its folder deleted here", "old/thesis old/junk",
			[]string{"onedrive: mv old/thesis thesis", "here: rm old"},
			"thesis=old/thesis", "old/thesis>thesis",
		},
		{
			"a file moved out here, its folder deleted there", "old/thesis old/junk",
			[]string{"here: mv old/thesis thesis", "onedrive: rm old"},
			"thesis=old/thesis", "",
		},
		{
			"a new file in a deleted folder brings back the folder alone", "d/a d/b",
			[]string{"here: put d/new =new", "onedrive: rm d"},
			"d/new=new", "",
		},
		{
			"an edit beats a delete", "a",
			[]string{"here: put a =edited", "onedrive: rm a"},
			"a=edited", "",
		},
		{
			"edited on both sides", "a.txt",
			[]string{"here: put a.txt =L", "onedrive: put a.txt =R"},
			"a.txt=R a.conflict-*.txt=L", "a.txt>a.txt",
		},
		{
			"renamed here and edited on both sides", "a.txt",
			[]string{"here: mv a.txt b.txt; put b.txt =L", "onedrive: put a.txt =R"},
			"b.txt=R b.conflict-*.txt=L", "a.txt>b.txt",
		},
		{
			"renamed here, edited there", "a",
			[]string{"here: mv a b", "onedrive: put a =R"},
			"b=R", "a>b",
		},
		{
			"moved to two places", "a x/ y/",
			[]string{"here: mv a x/a", "onedrive: mv a y/a"},
			"x/ y/a=a", "a>y/a",
		},
		{
			"two folders into each other", "p/f q/g",
			[]string{"here: mv p q/p", "onedrive: mv q p/q"},
			"p/f p/q/g=q/g", "p>p q>p/q",
		},
		{
			"two names swapped here", "a b",
			[]string{"here: mv a t; mv b a; mv t b"},
			"a=b b=a", "a>b b>a",
		},
		{
			"two names swapped there, one edited here", "a b",
			[]string{"onedrive: mv a t; mv b a; mv t b", "here: put a =new"},
			"a=b b=new", "a>b b>a",
		},
		{
			"a synced folder renamed onto a new one with something in it", "x/k",
			[]string{"here: mv x y", "onedrive: put y =F"},
			"y=F y.conflict-*/k=x/k", "x>y.conflict-*",
		},
	}
}

// Validates: R-2.3.1, R-2.17.6, R-2.17.7
func TestDecide_WrittenCases(t *testing.T) {
	t.Parallel()

	for _, c := range decideCases() {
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
