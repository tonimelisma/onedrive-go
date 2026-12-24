package syncdecide

import (
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const historySeeds = 5

// Validates: R-2.3.1, R-2.17.1, R-2.17.6, R-2.17.10, R-2.17.13
//
// Every past planner bug, played with the decision alone in several step
// orders. Content is never lost and the syncs settle; the end is the one the
// fix promised or, for the histories chosenOtherwise names, the one a general
// rule of this design gives.
func TestHistories_EndAsPromisedOrByAListedChoice(t *testing.T) {
	t.Parallel()

	otherwise := chosenOtherwise()
	used := map[string]bool{}
	histories := syncfixture.SyncHistories()
	for i := range histories {
		h := &histories[i]
		end := otherEnd{want: h.Want, same: h.Same}
		if other, listed := otherwise[h.Name]; listed {
			used[h.Name] = true
			require.NotEmpty(t, other.choice)
			end = other
		}
		t.Run(h.Name, func(t *testing.T) {
			t.Parallel()

			for seed := range int64(historySeeds) {
				playHistory(t, h, seed, &end)
			}
		})
	}
	assert.Len(t, used, len(otherwise), "every listed choice is some history's")
}

func playHistory(t *testing.T, h *syncfixture.SyncHistory, seed int64, end *otherEnd) {
	t.Helper()

	p := newPlay(t, seed, h.Start)
	p.w.noBirthTimes = slices.Contains(h.Needs, "no-birth-times")
	for i, step := range h.Steps {
		switch {
		case step == end.moot:
		case i+1 < len(h.Steps) && strings.HasPrefix(h.Steps[i+1], "unrecorded: ") && strings.HasPrefix(step, "here: "):
			p.whileSyncing(step)
		default:
			p.historyStep(step)
		}
	}
	p.settle()
	there := shown(p.w.sides[OneDrive].tree())
	if h.Unsettled {
		p.requireHolds(h.Holds)

		return
	}
	want := end.want
	if want == "" {
		want = entriesOf(there) // the history names contents alone
	}
	p.requireEnd(want, end.same)
	for _, content := range h.Keep {
		require.Contains(t, slicesOf(there), content)
	}
	for _, gone := range h.Gone {
		require.NotContains(t, slicesOf(there), gone)
	}
	for pair := range strings.FieldsSeq(h.Different) {
		from, to, _ := strings.Cut(pair, ">")
		require.NotEqual(t, p.ids[strings.TrimSuffix(from, "/")], p.itemAt(strings.TrimSuffix(to, "/")), pair)
	}
}

// requireHolds checks what single sides must hold ("here: a=x").
func (p *play) requireHolds(holds []string) {
	p.t.Helper()
	require.NotEmpty(p.t, holds)
	for _, hold := range holds {
		name, entries, _ := strings.Cut(hold, ": ")
		tree := p.w.sides[map[string]Side{"here": Here, "onedrive": OneDrive}[name]].tree()
		for entry, content := range readTree(entries) {
			require.Equal(p.t, content, tree[entry], hold)
		}
	}
}

func slicesOf(tree map[string]string) []string {
	var contents []string
	for _, content := range tree {
		contents = append(contents, content)
	}

	return contents
}

func entriesOf(tree map[string]string) string {
	var entries []string
	for entry, content := range tree {
		if content == "/" {
			entries = append(entries, entry+"/")
		} else {
			entries = append(entries, entry+"="+content)
		}
	}

	return strings.Join(entries, " ")
}

// historyStep makes one step of a past bug.
func (p *play) historyStep(step string) {
	p.t.Helper()

	name, rest, _ := strings.Cut(step, ": ")
	words := strings.Fields(rest)
	switch name {
	case "full-listing":
	case stepSync:
		p.syncOnce()
		p.rememberItems()
	case "fault":
		p.fault(words)
	case "unrecorded":
		p.crashAfterActsHere()
	default:
		p.step(step)
	}
}

// whileSyncing makes the user's links of step once the next sync has decided.
// The "rm" of such a step is how the sync replaced the file.
func (p *play) whileSyncing(step string) {
	p.sync.between = func() {
		p.sync.between = func() {}
		for edit := range strings.SplitSeq(strings.TrimPrefix(step, "here: "), "; ") {
			if words := strings.Fields(edit); words[0] == editLink {
				p.edit(Here, words)
			}
		}
	}
}

// crashAfterActsHere is what "an earlier sync whose record a crash lost" is
// with this design: a sync whose steps here all ran, dying before it recorded
// the last. The hand-made edits of such a history stand for it.
func (p *play) crashAfterActsHere() {
	p.t.Helper()
	p.dieAfter(func(s *Step) bool { return s.Side == Here })
}

// dieAfter runs one sync that dies right after the first step died says so of.
func (p *play) dieAfter(died func(*Step) bool) {
	p.t.Helper()

	dead := false
	p.sync.onStep = func(s *Step) { dead = dead || died(s) }
	p.sync.crash = func() bool { return dead }
	defer func() {
		p.sync.onStep, p.sync.crash = func(*Step) {}, func() bool { return false }
	}()
	for range maxRounds {
		require.NoError(p.t, p.sync.decide())
		tried, err := p.sync.carryOut()
		if err != nil || tried == 0 {
			require.ErrorIs(p.t, err, errCrashed, "the sync never came to the point it dies at")

			return
		}
	}
}

func (p *play) refuseOnce(refused func(*Step) bool) {
	done := false
	p.sync.refuses = func(s *Step) bool {
		if done || !refused(s) {
			return false
		}
		done = true

		return true
	}
}

//nolint:gocyclo // one case per fault
func (p *play) fault(words []string) {
	p.t.Helper()

	name := ""
	if len(words) > 1 {
		name = path.Base(words[1])
	}
	switch words[0] {
	case "refuse-create":
		p.refuseOnce(func(s *Step) bool { return s.Kind == Make && s.Side == OneDrive && s.To.Name == name })
	case "cut-upload":
		p.refuseOnce(func(s *Step) bool { return s.Kind != Delete && s.Side == OneDrive && s.To.Name == name })
	case "fail-download":
		p.refuseOnce(func(s *Step) bool {
			return (s.Kind == Make || s.Kind == Write) && s.Side == Here && s.Type == syncdomain.ItemTypeFile
		})
	case "unwritable-here":
		dir := p.w.sides[Here].find(words[1]).id
		p.refuseOnce(func(s *Step) bool {
			id, _ := p.sync.idOf(s.Before.Place.Parent, Here)

			return s.Side == Here && s.Kind == Move && id == dir
		})
	case "save-during-replace":
		content, _ := strings.CutPrefix(words[2], "=")
		saved := false
		p.sync.between = func() {
			if !saved && p.w.sides[Here].find(words[1]) == nil {
				saved = true
				p.put(Here, words[1], content, false)
			}
		}
	case "crash-after-delete-here":
		p.dieAfter(func(s *Step) bool { return s.Kind == Delete && s.Side == Here })
	case "crash-after-delete-onedrive":
		p.dieAfter(func(s *Step) bool { return s.Kind == Delete && s.Side == OneDrive })
	case "crash-after-create-onedrive":
		p.dieAfter(func(s *Step) bool { return s.Kind == Make && s.Side == OneDrive })
	default:
		require.Fail(p.t, "unknown fault", words[0])
	}
}

// otherEnd is an end one of this design's own choices gives, and the step of
// the history that has nothing to act on then.
type otherEnd struct{ choice, want, same, moot string }

const (
	choiceRenamedOnto = "a synced item renamed onto a new one's name stays apart from it, under a conflict name"
	choiceEmptyYields = "a new folder with nothing in it gives way"
	choiceTwoCases    = "one name in two cases, one from each side: one gets a conflict name"
	choiceOnlyNew     = "a deleted folder that got a new file comes back with only that file"
	choiceFolderNames = "a file moved to a name that a folder takes back gets a conflict name"
)

func chosenOtherwise() map[string]otherEnd {
	const renameX2 = "onedrive: mv X2 r1"

	return map[string]otherEnd{
		"a folder moved back out of a new folder at its path that has nothing else in it": {
			choice: choiceEmptyYields, want: "x/xf.txt x/new.txt=new x/Q/qf.txt=Q/qf.txt", same: "x/>x/ Q/>x/Q/",
		},
		"a file made here in a folder OneDrive replaced by a moved file": {
			choice: choiceOnlyNew, want: "archive=notes.txt archive.conflict-*/new.txt=new", same: "notes.txt>archive",
		},
		"a file moved onto the path its folder's new neighbor left": {
			choice: choiceRenamedOnto, want: "archive=docs/a.txt shared/ shared.conflict-*/",
			same: "docs/a.txt>archive archive/>shared/ docs/>shared.conflict-*/",
		},
		"name clash prelude: a new folder here where OneDrive moves another folder": {
			choice: choiceRenamedOnto, want: "x/ x.conflict-*/f=P/f x2/ z", same: "P/>x/ P/f>x.conflict-*/f",
		},
		"name clash: a file of a held move leaves its folder, which is deleted here": {
			choice: choiceTwoCases, want: "x2.conflict-*/keep.txt=x/keep.txt x/ r1/f=P/f z", same: "P/f>r1/f x/>x2.conflict-*/",
		},
		"name clash on a volume that folds case: a file of a held move leaves its folder, which is deleted here": {
			choice: choiceTwoCases, want: "x2.conflict-*/keep.txt=x/keep.txt x/ r1/f=P/f z", same: "P/f>r1/f x/>x2.conflict-*/",
		},
		"name clash: a file of a held move leaves its folder, another takes its path on OneDrive": {
			choice: choiceTwoCases, want: "x2.conflict-*/keep.txt=x/keep.txt x/ r1/f=P/f P/f=z", same: "P/f>r1/f z>P/f",
		},
		"name clash: another file takes the path here and moves into the held folder on OneDrive": {
			choice: choiceEmptyYields, moot: renameX2,
			want: "x2/keep.txt=x/keep.txt x2/z=z x/f=P/f P/", same: "P/f>x/f z>x2/z",
		},
		"name clash: a file made on OneDrive in the held folder, one of the same name here in the new one": {
			choice: choiceEmptyYields, moot: "onedrive: rm X2",
			want: "x2/keep.txt=x/keep.txt x2/g=online x/g=here x/f/c.txt=f/c.txt", same: "x/>x2/",
		},
		"name clash: a file edited in the new folder here and moved into the held one on OneDrive": {
			choice: choiceEmptyYields, moot: renameX2, want: "P/ x/ x2/f=edited z", same: "P/f>x2/f",
		},
		"name clash on a volume that folds case: a file edited in the new folder here and moved into the held one on OneDrive": {
			choice: choiceEmptyYields, moot: renameX2, want: "P/ x/ x2/f=edited z", same: "P/f>x2/f",
		},
		"two folders moved into each other, one on each side, the file moved up here": {
			choice: choiceFolderNames, want: "x/P/ x.conflict-*=P/f z", same: "x/>x/ P/>x/P/ P/f>x.conflict-* z>z",
		},
		"two folders moved into each other, one on each side, another file onto the freed path here": {
			choice: choiceFolderNames, want: "P/f P/x/ P.conflict-*=z", same: "x/>P/x/ P/>P/ P/f>P/f z>P.conflict-*",
		},
		"a folder replaced by a file here, another moved onto its path on OneDrive": {
			choice: "none needed: the past fix left an empty folder behind, which OneDrive had moved away",
			want:   "moved-a.txt=d/a.txt e/b.txt=new-b e.conflict-*=file-e", same: "d/>e/",
		},
	}
}
