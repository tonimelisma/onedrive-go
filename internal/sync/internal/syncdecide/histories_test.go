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
// fix promised or, for the histories syncfixture.SyncHistoryEndsByItem names, the one a general
// rule of this design gives.
func TestHistories_EndAsPromisedOrByAListedChoice(t *testing.T) {
	t.Parallel()

	otherwise := syncfixture.SyncHistoryEndsByItem()
	used := map[string]bool{}
	histories := syncfixture.SyncHistories()
	for i := range histories {
		h := &histories[i]
		end := syncfixture.SyncHistoryEnd{Want: h.Want, Same: h.Same}
		if other, listed := otherwise[h.Name]; listed {
			used[h.Name] = true
			require.NotEmpty(t, other.Choice)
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

func playHistory(t *testing.T, h *syncfixture.SyncHistory, seed int64, end *syncfixture.SyncHistoryEnd) {
	t.Helper()

	p := newPlay(t, seed, h.Start)
	p.w.noBirthTimes = slices.Contains(h.Needs, "no-birth-times")
	for i, step := range h.Steps {
		switch {
		case step == end.Moot:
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
	want := end.Want
	if want == "" {
		want = entriesOf(there) // the history names contents alone
	}
	p.requireEnd(want, end.Same)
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
