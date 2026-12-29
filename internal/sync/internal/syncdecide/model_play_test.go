package syncdecide

import (
	"fmt"
	"maps"
	"math"
	"path"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
)

// play runs written histories on the fake sides. A tree is entries parted by
// spaces: "d/" a folder, "d/a" a file whose content is its own path, "d/a=x"
// one that holds "x". A step is "here: mv a b; rm c", "onedrive: put a =x" or
// "sync".
type play struct {
	t    testing.TB
	w    *fakeWorld
	sync *modelSync
	// ids are the OneDrive items by their path at the start.
	ids map[string]string
	// inodes are the inode numbers of the files deleted here.
	inodes map[string]uint64
}

// Words of the written steps that more than one place reads.
const (
	stepSync       = "sync"
	editLink       = "ln"
	editMakeFolder = "mkdir"
	// editFollow makes a link to a folder, which sync follows.
	editFollow = "ln-s"
	// editBreak moves a folder, or with no new name deletes it, away from the links
	// that lead to it.
	editBreak = "break"
)

func newPlay(tb testing.TB, seed int64, start string) *play {
	tb.Helper()

	return newPlayOn(tb, newFakeWorld(seed), start)
}

func newPlayOn(tb testing.TB, w *fakeWorld, start string) *play {
	tb.Helper()

	p := &play{t: tb, w: w, ids: map[string]string{}, inodes: map[string]uint64{}}
	p.sync = newModelSync(p.w)
	p.sync.wide = true
	p.sync.oneIn = math.MaxInt // the store reads for what the test is about
	tree := readTree(start)
	for _, entry := range slices.Sorted(maps.Keys(tree)) {
		p.put(OneDrive, entry, tree[entry], tree[entry] == "/")
	}
	p.settle()
	p.sync.oneIn = 0
	p.sync.confirm = true // a written tree is small: nothing in it is a mass delete
	p.rememberItems()
	require.Equal(tb, tree, p.w.sides[Here].tree())

	return p
}

// rememberItems notes which item each path not seen before is.
func (p *play) rememberItems() {
	there := p.w.sides[OneDrive]
	for id := range there.things {
		if entry := there.pathOf(id); p.ids[entry] == "" {
			p.ids[entry] = id
		}
	}
}

func readTree(entries string) map[string]string {
	tree := map[string]string{}
	for entry := range strings.FieldsSeq(entries) {
		name, content, given := strings.Cut(entry, "=")
		folder := strings.HasSuffix(name, "/")
		name = strings.TrimSuffix(name, "/")
		for dir := path.Dir(name); dir != "."; dir = path.Dir(dir) {
			tree[dir] = "/"
		}
		switch {
		case folder:
			tree[name] = "/"
		case given:
			tree[name] = content
		default:
			tree[name] = name
		}
	}

	return tree
}

func (p *play) parent(s *fakeSide, entry string) string {
	p.t.Helper()
	dir := path.Dir(entry)
	if dir == "." {
		return ""
	}
	t := s.find(dir)
	require.NotNil(p.t, t, "%s is not there", dir)

	return t.id
}

func (p *play) put(side Side, entry, content string, folder bool) {
	p.t.Helper()
	s := p.w.sides[side]
	if t := s.find(entry); t != nil {
		if !folder {
			t.content, t.changed = content, p.w.clock+1
		}
		s.remember()

		return
	}
	b := p.w.newBody(folder, content)
	if folder {
		b.content = ""
	}
	s.add(p.parent(s, entry), path.Base(entry), b)
	s.remember()
}

func (p *play) step(step string) {
	p.t.Helper()

	if step == stepSync {
		p.settle()
		p.rememberItems()

		return
	}
	name, edits, _ := strings.Cut(step, ": ")
	side := map[string]Side{"here": Here, "onedrive": OneDrive}[name]
	for edit := range strings.SplitSeq(edits, "; ") {
		p.edit(side, strings.Fields(edit))
	}
}

func (p *play) edit(side Side, words []string) {
	p.t.Helper()

	s := p.w.sides[side]
	content, given := strings.CutPrefix(words[len(words)-1], "=")
	if words[0] == "put" || words[0] == "large" || words[0] == editMakeFolder {
		require.True(p.t, given || words[0] == editMakeFolder)
		p.put(side, words[1], content, words[0] == editMakeFolder)

		return
	}
	if words[0] == "reuse" {
		p.put(side, words[1], content, false)
		s.find(words[1]).number = p.inodes[words[2]]

		return
	}
	t := s.find(words[1])
	require.NotNil(p.t, t, "%v: not there in %v", words, s.tree())
	switch words[0] {
	case "mv":
		if other := s.find(words[2]); other != nil && other != t {
			s.remove(other.id)
		}
		s.move(t, p.parent(s, words[2]), path.Base(words[2]))
	case "share":
		s.alone[t.id] = true // the engine of the shared folder syncs it
	case editBreak:
		p.breakAway(s, t, words[2:])
	case editFollow:
		if link := s.find(words[2]); link != nil {
			link.mend(t)
		} else {
			s.add(p.parent(s, words[2]), path.Base(words[2]), t.body).leadsTo = t.id
		}
	case editLink:
		s.add(p.parent(s, words[2]), path.Base(words[2]), t.body)
	case "rm":
		p.inodes[words[1]] = t.number
		s.remove(t.id)
	default:
		require.Fail(p.t, "unknown edit", strings.Join(words, " "))
	}
	s.remember()
}

// breakAway moves the folder t to the name, or deletes it with none, and the links to it
// lead nowhere then.
func (p *play) breakAway(s *fakeSide, t *thing, name []string) {
	p.t.Helper()
	s.breakLinks(t.id)
	if len(name) == 0 {
		s.remove(t.id)

		return
	}
	s.move(t, p.parent(s, name[0]), path.Base(name[0]))
}

const maxRounds = 100

// settle syncs until nothing is left to do.
func (p *play) settle() {
	p.t.Helper()
	for range maxRounds {
		if p.syncOnce() == 0 {
			if len(p.sync.decision.Held) == 0 { // or what waits for a held delete has no other reason
				p.requireNotStuck()
			}

			break
		}
	}
	require.Empty(p.t, p.sync.breaches)
}

// syncOnce looks once, carries out what it decided and says how many steps it
// tried.
func (p *play) syncOnce() int {
	p.t.Helper()
	require.NoError(p.t, p.sync.decide())
	tried, err := p.sync.carryOut()
	require.NoError(p.t, err)

	return tried
}

// requireNotStuck checks that whatever is left to do waits, in the end, for
// something with a reason of its own.
func (p *play) requireNotStuck() {
	p.t.Helper()
	left := map[ItemSide]Left{}
	for _, l := range p.sync.work.Left() {
		left[l.ItemSide] = l
	}
	for at := range left {
		for range len(left) {
			if left[at].Reason == Waits {
				at = left[at].On
			}
		}
		require.NotEqual(p.t, Waits, left[at].Reason, "stuck: %+v", left)
		require.Contains(p.t, left, at, "waits for what is done")
	}
}

var (
	modelConflictName  = regexp.MustCompile(`\.conflict-\d{8}-\d{6}(-\d+)?`)
	modelTemporaryName = regexp.MustCompile(`\.swap-[0-9a-z]+-[0-9a-z]+-`)
)

func shown(tree map[string]string) map[string]string {
	out := make(map[string]string, len(tree))
	for entry, content := range tree {
		out[modelTemporaryName.ReplaceAllString(modelConflictName.ReplaceAllString(entry, ".conflict-*"), ".swap-*-")] = content
	}

	return out
}

// requireEnd checks the exact tree on both sides, and that the pairs of same
// ("a>b") are one OneDrive item.
func (p *play) requireEnd(want, same string) {
	p.t.Helper()
	p.requireEnds(want, want, same)
}

// requireEnds is requireEnd where the two sides end differently.
func (p *play) requireEnds(want, wantHere, same string) {
	p.t.Helper()

	here, there := shown(p.w.sides[Here].tree()), shown(p.w.sides[OneDrive].tree())
	require.Equal(p.t, readTree(want), there, "on OneDrive")
	require.Equal(p.t, readTree(wantHere), here, "here")
	for pair := range strings.FieldsSeq(same) {
		from, to, _ := strings.Cut(pair, ">")
		require.Equal(p.t, p.ids[strings.TrimSuffix(from, "/")], p.itemAt(strings.TrimSuffix(to, "/")), "the item %s", pair)
	}
}

func (p *play) itemAt(entry string) string {
	there := p.w.sides[OneDrive]
	for id := range there.things {
		at := modelConflictName.ReplaceAllString(namekey.StoredPath(there.pathOf(id)), ".conflict-*")
		if at == entry {
			return id
		}
	}

	return fmt.Sprintf("nothing at %s", entry)
}
