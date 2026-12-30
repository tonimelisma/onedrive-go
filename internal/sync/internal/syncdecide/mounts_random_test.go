package syncdecide

import (
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeDisk is a disk that can be mounted on a folder here. It covers what is in that
// folder until it is unmounted.
type fakeDisk struct {
	// top is that of the disk while it is not mounted, and that of the folder below
	// while it is; in is what is in either.
	top    *body
	in     map[string]*thing
	device uint64
	on     string // the ID of the folder it is mounted on, "" for none
}

// deviceIn is the device of the disk that t, nil for the synced folder, is on.
func (s *fakeSide) deviceIn(t *thing) uint64 {
	for ; t != nil; t = s.things[t.parent] {
		if t.disk != nil {
			return t.disk.device
		}
	}

	return 1
}

// swap puts the disk on the folder, or takes it off: what can be seen changes places
// with what cannot.
func (s *fakeSide) swap(d *fakeDisk, folder *thing) {
	seen := map[string]*thing{}
	for id, t := range s.things {
		if id != folder.id && s.isIn(id, folder.id) {
			seen[id] = t
		}
	}
	for id := range seen {
		delete(s.things, id)
	}
	maps.Copy(s.things, d.in)
	for _, t := range d.in {
		if d.in[t.parent] == nil {
			t.parent = folder.id
		}
	}
	d.in, d.top, folder.body = seen, folder.body, d.top
	if d.on == "" {
		d.on = folder.id
	} else {
		d.on = ""
	}
}

// mountsPlay is a random history of disks that come and go here.
type mountsPlay struct {
	*play

	seed  int64
	disks []*fakeDisk
	// gone are the contents that the user deleted or wrote over.
	gone map[string]bool
	// moved says that the user moved something here since sync looked. A disk that comes
	// or goes over it then hides it before sync knows where it is (docs/safety.md).
	moved bool
	made  int
	steps []string
}

func newMountsPlay(t *testing.T, seed int64) *mountsPlay {
	t.Helper()

	w := newFakeWorld(seed)
	w.noBirthTimes, w.reuses = seed%3 == 0, seed%2 == 0
	w.sides[Here].noMounts = seed%5 == 0
	m := &mountsPlay{seed: seed, play: newPlayOn(t, w, "a/m/f a/m/in/g a/n/ b/m/ b/k c/"), gone: map[string]bool{}}
	m.sync.oneIn, m.sync.confirm = 16, false
	for i := range 2 {
		top := w.newBody(true, "")
		if !w.noBirthTimes {
			top.number = 2 // as that of every ext4
		}
		m.disks = append(m.disks, &fakeDisk{top: top, in: map[string]*thing{}, device: uint64(7 + i)})
		top.disk = m.disks[i]
	}

	return m
}

func (m *mountsPlay) here() *fakeSide { return m.w.sides[Here] }

// pick is one of the things on the side that fit, nil for none.
func (m *mountsPlay) pick(side Side, fits func(*thing) bool) *thing {
	s := m.w.sides[side]
	ids := slices.DeleteFunc(slices.Sorted(maps.Keys(s.things)), func(id string) bool { return !fits(s.things[id]) })
	if len(ids) == 0 {
		return nil
	}

	return s.things[ids[m.w.rnd.Intn(len(ids))]]
}

// hasDisk reports whether a disk is mounted on the thing or in it, or it is on one.
func (m *mountsPlay) hasDisk(t *thing) bool {
	return slices.ContainsFunc(m.disks, func(d *fakeDisk) bool {
		return d.on != "" && (m.here().isIn(d.on, t.id) || m.here().isIn(t.id, d.on))
	})
}

func (m *mountsPlay) tellf(format string, args ...any) {
	m.steps = append(m.steps, fmt.Sprintf(format, args...))
}

// mountOrUnmount has a disk come or go. It can have another device number each time,
// also that of the other disk.
func (m *mountsPlay) mountOrUnmount() {
	if m.moved {
		return
	}
	d := m.disks[m.w.rnd.Intn(len(m.disks))]
	if d.on != "" {
		m.tellf("unmount %d from %s", d.top.number, m.here().pathOf(d.on))
		m.here().swap(d, m.here().things[d.on])

		return
	}
	on := m.pick(Here, func(t *thing) bool { return t.folder && !m.hasDisk(t) })
	if on == nil {
		return
	}
	if d.device = uint64(7 + m.w.rnd.Intn(3)); slices.ContainsFunc(m.disks, func(o *fakeDisk) bool { return o != d && o.device == d.device }) {
		d.device = 20
	}
	m.tellf("mount a disk with number %d on %s", d.device, m.here().pathOf(on.id))
	m.here().swap(d, on)
}

// edit has the user do something with files and folders on a side, though not with a
// folder a disk is mounted on: the system refuses that.
func (m *mountsPlay) edit(side Side) {
	s, name := m.w.sides[side], []string{"m", "n", "f", "g"}[m.w.rnd.Intn(4)]
	parent, up := "", m.pick(side, func(t *thing) bool { return t.folder })
	if up != nil && m.w.rnd.Intn(5) > 0 {
		parent = up.id
	}
	file := m.pick(side, func(t *thing) bool { return !t.folder })
	switch what := m.w.rnd.Intn(8); {
	case what < 4 && s.at(parent, name) == nil:
		m.made++
		content := fmt.Sprintf("%d", m.made)
		isFolder := m.w.rnd.Intn(4) == 0
		if isFolder {
			content = ""
		}
		s.add(parent, name, m.w.newBody(isFolder, content))
		m.tellf("%v: make %s %q", side, path.Join(s.pathOf(parent), name), content)
	case what == 4 && file != nil:
		m.made++
		m.gone[plain(file.content)] = true
		file.content, file.changed = fmt.Sprintf("%d", m.made), m.w.clock+1
		m.tellf("%v: write %s %q", side, s.pathOf(file.id), file.content)
	case what == 5 && file != nil && side == Here:
		m.tellf("%v: delete %s", side, s.pathOf(file.id))
		m.gone[plain(file.content)] = true
		s.remove(file.id)
	case what > 5:
		m.rename(s, parent, name)
	}
	s.remember()
}

// rename moves something within its disk.
func (m *mountsPlay) rename(s *fakeSide, parent, name string) {
	t := m.pick(s.side, func(*thing) bool { return true })
	if t == nil || s.isIn(parent, t.id) || s.at(parent, name) != nil {
		return
	}
	if s.side == Here && (t.disk != nil || s.deviceIn(t) != s.deviceIn(s.things[parent])) {
		return
	}
	if s.side == OneDrive && t.folder {
		return // sync cannot rename the folder that a disk is mounted on
	}
	m.tellf("%v: rename %s to %s", s.side, s.pathOf(t.id), path.Join(s.pathOf(parent), name))
	s.move(t, parent, name)
	m.moved = m.moved || s.side == Here
}

// contents are those of the files that are on the side, on a disk or below one too.
func (m *mountsPlay) contents(side Side) map[string]bool {
	all := map[string]bool{}
	note := func(things map[string]*thing) {
		for _, t := range things {
			if !t.folder {
				all[plain(t.content)] = true
			}
		}
	}
	note(m.w.sides[side].things)
	if side == Here {
		for _, d := range m.disks {
			note(d.in)
		}
	}

	return all
}

// requireKept checks that sync deleted nothing that the user did not.
func (m *mountsPlay) requireKept(had [sides]map[string]bool) {
	m.t.Helper()

	for side := range had {
		now := m.contents(Side(side))
		for content := range had[side] {
			require.True(m.t, now[content] || m.gone[content], "seed %d: %q is gone %v after\n%s", m.seed, content, Side(side), strings.Join(m.steps, "\n"))
		}
	}
}

// Validates: R-6.2.15, R-2.5.9
//
// Whatever disks are mounted here or not, on whatever folder and with whatever device
// number, also while folders are renamed and when a new store takes over, sync deletes
// nothing that the user did not delete where it could be seen. Once no folder stands in
// front of another, both sides are the same again.
func TestModel_DisksThatComeAndGoLoseNothing(t *testing.T) {
	t.Parallel()

	n := int64(4000)
	if testing.Short() {
		n = 400
	}
	// In 5000205 a file is moved online to below a mount point that is gone with the folder above it.
	seeds := []int64{5000205}
	for seed := range n {
		seeds = append(seeds, seed)
	}
	hidden, same := 0, 0
	for _, seed := range seeds {
		m := newMountsPlay(t, seed)
		for range 12 {
			switch m.w.rnd.Intn(20) {
			case 0:
				m.tellf("a new store")
				m.sync.loseStore()
			case 1, 2, 3, 4, 5, 6:
				m.mountOrUnmount()
			case 7, 8, 9:
				m.edit(OneDrive)
			default:
				m.edit(Here)
			}
			if m.w.rnd.Intn(3) == 0 {
				continue
			}
			had := [sides]map[string]bool{m.contents(Here), m.contents(OneDrive)}
			m.tellf("sync")
			m.settle()
			m.moved = false
			m.requireKept(had)
			if len(m.sync.inFront) > 0 {
				hidden++
			} else if !m.here().noMounts && len(m.sync.decision.Held) == 0 {
				same++
				require.Equal(t, m.w.sides[OneDrive].tree(), m.here().tree(), "seed %d after\n%s", seed, strings.Join(m.steps, "\n"))
			}
		}
	}
	assert.Positive(t, hidden)
	assert.Positive(t, same)
}
