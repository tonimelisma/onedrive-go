package syncdecide

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// modelSync is the smallest engine around the decision: it looks, decides,
// saves, and runs steps side by side against the fake sides. Its store is
// what a crash leaves, and as in the engine all that a note is written to: the
// work under way is told only how a step ended.
type modelSync struct {
	w     *fakeWorld
	store modelStore
	next  Key
	since int64           // when the store began
	dark  map[string]bool // what could not be read at the last look
	// lag is how far a listing can be behind OneDrive, and isNew says that no
	// decision was made yet from one that is newer than the store all the same.
	lag   int64
	isNew bool
	// darkWhenSeen are the folders that could not be read at the last look
	// that saw an item here, or the first that missed it.
	darkWhenSeen map[int]map[string]bool

	mode     syncdomain.SyncMode
	confirm  bool // the user confirms every held delete
	gone     bool // the disk does not show anything
	stale    bool // OneDrive answers with old listings
	lastSeen int64
	serve    *Listing // what OneDrive answers next, if set
	reads    []Read   // the direct reads of the last look
	refuses  func(*Step) bool
	// between runs before each thing that happens, and crash says whether the
	// process dies there.
	between func()
	crash   func() bool
	// stable says to check after each step that a new look decides the same.
	stable bool
	// without is what to leave out of the part of the drive that every decision
	// is made from again.
	without omission
	// wide says that steps run side by side.
	wide bool

	work     *Work
	decision *Decision
	running  []*runningStep
	rules    map[string]bool // every rule that applied, for coverage
	onStep   func(*Step)
	// onWrite says that one item got the content of what the user takes for another.
	onWrite   func(was, is int)
	onLook    func(map[Key]*taken)
	onMove    func(*fakeSide, *thing)
	onCut     func(*runningStep)
	trace     func(string, ...any)
	breaches  []string
	destroyed func(string) bool // whether the user removed the content
}

type runningStep struct {
	Step

	origin int // the item it works on
	acted  bool
	result *Result
	begun  Begun
	// cut says that the step ended nobody knows how.
	cut bool
	// nameLeft is the old name a move here could not take away.
	nameLeft *Place
}

// modelStore keeps the items as text, as the store does: nothing in it is
// shared with the work under way.
type modelStore map[Key]string

func (s modelStore) save(item *Item) {
	text, err := json.Marshal(item)
	if err != nil {
		panic(err)
	}
	s[item.Key] = string(text)
}

func (s modelStore) item(key Key) (item Item) {
	if err := json.Unmarshal([]byte(s[key]), &item); err != nil {
		panic(err)
	}

	return item
}

func (s modelStore) change(key Key, change func(*Item)) {
	item := s.item(key)
	change(&item)
	s.save(&item)
}

func newModelSync(w *fakeWorld) *modelSync {
	return &modelSync{
		w: w, store: modelStore{}, next: 1, rules: map[string]bool{},
		refuses: func(*Step) bool { return false }, between: func() {}, crash: func() bool { return false },
		onStep: func(*Step) {}, onWrite: func(_, _ int) {}, onMove: func(*fakeSide, *thing) {}, onCut: func(*runningStep) {}, trace: func(string, ...any) {},
	}
}

// modelNow dates the conflict names.
func modelNow() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

// loseStore has a new store take over.
func (m *modelSync) loseStore() {
	m.store, m.next, m.since, m.isNew = modelStore{}, 1, m.w.clock+1, true
}

func (m *modelSync) known() Known {
	k := Known{NextKey: m.next, Since: m.since - m.lag, New: m.isNew}
	for _, key := range slices.Sorted(maps.Keys(m.store)) {
		k.Items = append(k.Items, m.store.item(key))
	}

	return k
}

func (m *modelSync) look() Look {
	there := m.w.sides[OneDrive]
	look := Look{Here: m.w.sides[Here].list(), OneDrive: there.list()}
	if m.gone {
		look[Here].Entries = nil
	}
	look[Here].Hides = len(m.w.sides[Here].dark) > 0
	if m.darkWhenSeen == nil {
		m.darkWhenSeen = map[int]map[string]bool{}
	}
	for id, t := range m.w.sides[Here].things {
		if !m.w.sides[Here].isDark(id) {
			m.darkWhenSeen[t.origin] = maps.Clone(m.w.sides[Here].dark)
		}
	}
	for id := range m.w.sides[Here].dark {
		look[Here].HidesMore = look[Here].HidesMore || !m.dark[id]
	}
	leaveTwinsAlone(look[Here].Entries)
	if m.stale && m.w.rnd.Intn(2) == 0 {
		var can []int
		for i, past := range there.past {
			if past.at >= m.lastSeen {
				can = append(can, i)
			}
		}
		if len(can) > 0 {
			look[OneDrive] = there.listOld(can[m.w.rnd.Intn(len(can))])
		}
	}
	if m.serve != nil {
		look[OneDrive], m.serve = *m.serve, nil
	}
	m.lastSeen = look[OneDrive].Began - 1

	return look
}

// leaveTwinsAlone marks the entries here whose names OneDrive takes for one,
// as the scan does (R-2.12.2).
func leaveTwinsAlone(entries []Entry) {
	at := map[string]int{}
	for i := range entries {
		key := entries[i].Parent + "/" + string(nameKeyOf(entries[i].Name))
		if first, twin := at[key]; twin {
			entries[i].LeftAlone, entries[first].LeftAlone = true, true
		}
		at[key] = i
	}
}

const maxReadRounds = 50

// decide looks at both sides and saves what it takes in.
func (m *modelSync) decide() error {
	d, err := m.workOut()
	if err != nil {
		return err
	}
	for i := range d.Items {
		m.store.save(d.Items[i])
	}
	for _, key := range d.Removed {
		delete(m.store, key)
	}
	m.isNew = m.isNew && d.seen.began < m.since
	m.next, m.decision, m.dark = d.nextKey(), d, maps.Clone(m.w.sides[Here].dark)
	m.work = openWork(d, m.mode)
	for _, note := range d.Notes {
		m.rules[note.Rule] = true
	}
	if m.onLook != nil {
		m.onLook(m.shown())
	}
	m.traceDecision()

	return nil
}

// shown are the things sync has for each item.
func (m *modelSync) shown() map[Key]*taken {
	shown := map[Key]*taken{}
	for _, x := range m.decision.seen.rows {
		it := &taken{}
		for side, s := range m.w.sides {
			if id, known := m.idOf(x.Key, Side(side)); known && id != "" {
				it.on[side] = s.things[id]
			}
			if held := &x.Sides[side]; x.Agreed != nil && held.Version == x.Agreed.Version && held.Facts.Hash != "" {
				it.common = plain(held.Facts.Hash)
			}
		}
		shown[x.Key] = it
	}

	return shown
}

// workOut is a decision on the sides as they are now.
func (m *modelSync) workOut() (*Decision, error) {
	known, look := m.known(), m.look()
	m.reads = nil
	var seen *Seen
	for round := 0; ; round++ {
		s, reads, err := Recognize(known, &look)
		if err != nil {
			return nil, err
		}
		if len(reads) == 0 {
			seen = s

			break
		}
		if round > maxReadRounds {
			return nil, errors.New("endless direct reads")
		}
		m.reads = append(m.reads, reads...)
		for _, read := range reads {
			look[OneDrive].Answers[read] = m.w.sides[OneDrive].answer(read)
		}
	}
	policy := &Policy{Now: modelNow(), Approved: map[ItemSide]bool{}}
	if m.confirm {
		for key := range m.store {
			policy.Approved[ItemSide{Item: key, Side: Here}] = true
			policy.Approved[ItemSide{Item: key, Side: OneDrive}] = true
		}
	}
	d, err := Decide(seen, policy)
	if err != nil {
		return nil, err
	}

	return d, sameFromPart(known, &look, policy, d, m.without)
}

// checkStable checks that a new look decides what is being carried out. Only a
// side that sync has emptied itself looks vanished then, and holds deletes.
func (m *modelSync) checkStable() {
	d, err := m.workOut()
	if err != nil {
		m.breachf("deciding again: %v", err)

		return
	}
	for _, x := range m.decision.seen.rows {
		if len(d.Held) > 0 && d.Held[0].Reason == syncdomain.DeleteSafetyReasonSideVanished {
			return
		}
		was, _ := m.decision.Want(x.Key)
		if now, _ := d.Want(x.Key); was.Lives != now.Lives || was.Lives && (!samePlace(was.Place, now.Place) || was.Version != now.Version) {
			m.breachf("item %d belongs at %+v, then at %+v", x.Key, was, now)
		}
	}
}

func (m *modelSync) traceDecision() {
	m.trace("decided")
	for _, x := range m.decision.seen.rows {
		m.trace("  %d %v want %v lives %v held %v frozen %v agreed %v", x.Key, x.Type, x.want, x.lives, x.held, x.frozen, x.Agreed)
		for side := range x.Sides {
			h := &x.Sides[side]
			m.trace("     %v: %v %v v%d aside %q %s wrote %d begun %+v", Side(side), h.Presence, h.Place, h.Version, h.Aside, h.Facts.ID, h.Wrote, h.Begun)
		}
	}
	for _, left := range m.work.Left() {
		m.trace("  left %+v", left)
	}
}

var errCrashed = errors.New("crashed")

// carryOut runs the decision's steps until none can run, and says how many it tried.
func (m *modelSync) carryOut() (tried int, err error) {
	ready := m.work.Ready()
	for len(ready)+len(m.running) > 0 {
		m.between()
		if m.crash() {
			for _, step := range m.running {
				m.onCut(step)
			}
			m.running = nil

			return tried, errCrashed
		}
		if i := m.startable(ready); i >= 0 && (len(m.running) == 0 || m.wide && m.w.rnd.Intn(2) == 0) {
			step := &runningStep{Step: ready[i]}
			ready = slices.Delete(ready, i, i+1)
			m.running = append(m.running, step)
			m.begin(step)

			continue
		}
		i := m.w.rnd.Intn(len(m.running))
		step := m.running[i]
		if !step.acted {
			m.act(step)
			step.acted = true

			continue
		}
		m.running = slices.Delete(m.running, i, i+1)
		tried++
		m.end(step)
		if m.stable && len(m.running) == 0 {
			m.checkStable()
		}
		ready = append(ready, m.work.Ready()...)
	}

	return tried, nil
}

// end records what a step left, in the store and in the work.
func (m *modelSync) end(step *runningStep) {
	before := m.wrong()
	m.work.Done(&step.Step, step.result)
	if step.result == nil {
		return
	}
	m.store.change(step.Item, func(item *Item) { *item = item.After(&step.Step, step.result) })
	if after := m.wrong(); step.Kind != SetAside && after >= before && step.nameLeft == nil {
		m.breachf("step %v leaves %d things wrong of %d", step.Step, after, before)
	}
}

func (m *modelSync) breachf(format string, args ...any) {
	m.breaches = append(m.breaches, fmt.Sprintf(format, args...))
}

// wrong counts the places, contents and existences that are not as decided.
func (m *modelSync) wrong() int {
	wrong := 0
	for _, x := range m.decision.seen.rows {
		for side := range x.Sides {
			held := &x.Sides[side]
			if _, second := held.SecondName(); second {
				wrong++
			}
			switch {
			case !x.lives || x.held:
				if held.Presence == Has {
					wrong++
				}
			case held.Presence != Has:
				wrong += 2
			default:
				if !samePlace(held.On(), x.want.Place) {
					wrong++
				}
				if held.Version != x.want.Version {
					wrong++
				}
			}
		}
	}

	return wrong
}

// startable picks a ready step that shares no path with a running step which
// moves or deletes a folder here.
func (m *modelSync) startable(ready []Step) int {
	for _, i := range m.w.rnd.Perm(len(ready)) {
		if !slices.ContainsFunc(m.running, func(r *runningStep) bool {
			return m.pathsMeet(&r.Step, &ready[i]) || m.pathsMeet(&ready[i], &r.Step)
		}) {
			return i
		}
	}

	return -1
}

func (m *modelSync) pathsMeet(folder, other *Step) bool {
	if folder.Side != Here || folder.Type != syncdomain.ItemTypeFolder || folder.Kind == Make || folder.Item == other.Item {
		return false
	}
	disk := m.w.sides[Here]
	id, _ := m.idOf(folder.Item, Here)
	mine, known := m.idOf(other.Item, Here)
	if known && disk.things[mine] != nil && disk.things[id] != nil && disk.isIn(mine, id) {
		return true
	}
	to, known := m.idOf(other.To.Parent, Here)

	return other.Side == Here && known && disk.things[to] != nil && disk.isIn(to, id)
}

// idOf is where the item stands on the side: by its ID there, or, on the disk,
// by its names from the synced folder down, as an executor finds it.
func (m *modelSync) idOf(key Key, side Side) (string, bool) {
	if key == Root {
		return "", true
	}
	x := m.decision.seen.by[key]
	if x == nil || x.Sides[side].Presence != Has {
		return "", false
	}
	if side == OneDrive {
		return x.Sides[side].Facts.ID, true
	}
	place := x.Sides[side].On()
	parent, known := m.idOf(place.Parent, side)
	if !known {
		return "", false
	}
	for _, t := range m.w.sides[Here].inside(parent) {
		if t.name == place.Name {
			return t.id, true
		}
	}

	return "", false
}

// begin writes the step down.
//
//nolint:gocyclo // what is known before each kind of step
func (m *modelSync) begin(step *runningStep) {
	for side, s := range m.w.sides {
		if id, known := m.idOf(step.Item, Side(side)); known && s.things[id] != nil {
			step.origin = s.things[id].origin
		}
	}
	m.trace("begin %v %d %v to %v", step.Kind, step.Item, step.Side, step.To)
	halves := step.Kind == Move && step.Side == Here && step.Type == syncdomain.ItemTypeFile && !m.w.noIdentity && m.w.rnd.Intn(4) == 0
	if !step.Kind.NeedsNote() && !halves {
		return
	}
	facts := Facts{Hash: step.Source.Facts.Hash, Size: step.Source.Facts.Size}
	switch {
	case step.Kind == Delete || halves:
		facts = Facts{ID: step.Before.Facts.ID}
	case step.Side == OneDrive:
		facts.ID = step.Before.Facts.ID
	case step.Type == syncdomain.ItemTypeFile && !m.w.noIdentity:
		// The file is written beside its name first, so its identity is known.
		b := m.w.newBody(false, "")
		facts.Identity.Device, facts.Identity.Inode, facts.HasIdentity = 1, b.number, true
		if facts.Identity.BirthTime = b.born; m.w.noBirthTimes {
			facts.Identity.BirthTime = 0
		}
	}
	m.note(step, facts, m.w.clock+1)
}

func (m *modelSync) note(step *runningStep, known Facts, at int64) {
	step.begun = Begun{Kind: step.Kind, To: step.To, Version: step.Version, Facts: known, At: at}
	m.store.change(step.Item, func(item *Item) { item.Sides[step.Side].Begun = &step.begun })
}

// act runs the checks a real executor makes and then the step.
func (m *modelSync) act(step *runningStep) {
	step.nameLeft, step.cut = nil, false
	facts, version, ok := m.tryToAct(step)
	m.trace("act %v %d %v: %v", step.Kind, step.Item, step.Side, ok)
	if !ok {
		if !step.cut { // it is known to have changed nothing
			m.store.change(step.Item, func(item *Item) { item.Sides[step.Side].Begun = step.Before.Begun })
		}

		return
	}
	m.onStep(&step.Step)
	m.w.sides[step.Side].remember()
	step.result = &Result{Facts: facts, Version: version, At: m.w.clock, NameLeft: step.nameLeft}
}

//nolint:gocyclo // the checks of a real executor, in its order
func (m *modelSync) tryToAct(step *runningStep) (Facts, Version, bool) {
	s := m.w.sides[step.Side]
	if m.refuses(&step.Step) {
		step.cut = m.w.rnd.Intn(2) == 0 // nobody knows whether it was done

		return Facts{}, 0, false
	}
	var t *thing
	if step.Before.Presence == Has {
		id, known := m.idOf(step.Item, step.Side)
		if t = s.things[id]; !known || t == nil || !m.isAsBefore(step, t) {
			return Facts{}, 0, false
		}
	}
	switch step.Kind {
	case Delete:
		if len(s.inside(t.id)) > 0 {
			return Facts{}, 0, false
		}
		m.checkDestroyed(step, t)
		m.removeOtherHalf(step, t)
		s.remove(t.id)

		return Facts{}, 0, true
	case Write:
		return m.write(step, t)
	case Make, Move, SetAside:
	}
	parent, known := m.idOf(step.To.Parent, step.Side)
	if !known || parent != "" && (s.things[parent] == nil || !s.things[parent].folder) || s.isDark(parent) || s.dark[parent] || s.alone[parent] {
		return Facts{}, 0, false
	}
	if other := s.at(parent, step.To.Name); other != nil && other != t && (t == nil || other.body != t.body) {
		return Facts{}, 0, false
	}
	if step.Kind == Make {
		return m.make(step, parent)
	}
	if t.folder && parent != "" && s.isIn(parent, t.id) {
		return Facts{}, 0, false
	}
	if step.begun.Kind == Move && s.at(parent, step.To.Name) == nil { // in two halves
		second := s.add(parent, step.To.Name, t.body)
		switch m.w.rnd.Intn(4) {
		case 0:
			step.cut = true
			m.onCut(step)

			return Facts{}, 0, false // stopped between them
		case 1: // the old name could not be taken away
			left := step.Before.On()
			step.nameLeft = &left
			m.removeOtherHalf(step, second)

			return s.facts(second, t.body), step.Before.Version, true
		}
	}
	for _, other := range s.inside(parent) {
		if other != t && other.body == t.body && other.name == step.To.Name {
			s.remove(other.id)
		}
	}
	t.parent, t.name = parent, step.To.Name
	m.removeOtherHalf(step, t)
	m.onMove(s, t)

	return s.facts(t, t.body), step.Before.Version, true
}

// removeOtherHalf takes away the second name a half-done move left.
func (m *modelSync) removeOtherHalf(step *runningStep, t *thing) {
	second, has := step.Before.SecondName()
	if !has {
		return
	}
	s := m.w.sides[step.Side]
	parent, known := m.idOf(second.Parent, step.Side)
	if other := s.at(parent, second.Name); known && other != nil && other != t && other.body == t.body {
		s.remove(other.id)
	}
}

// isAsBefore is the live check: the item is where and what sync last knew.
func (m *modelSync) isAsBefore(step *runningStep, t *thing) bool {
	s := m.w.sides[step.Side]
	place := step.Before.On()
	parent, known := m.idOf(place.Parent, step.Side)

	return known && t.folder == (step.Type == syncdomain.ItemTypeFolder) && t.parent == parent && t.name == place.Name && !s.isDark(t.id) &&
		(t.folder || t.content == step.Before.Facts.Hash)
}

// source is the content the step carries over, if it is still there.
func (m *modelSync) source(step *runningStep) (*thing, bool) {
	from := m.w.sides[step.Side.Other()]
	id, known := m.idOf(step.Item, step.Side.Other())
	t := from.things[id]

	return t, known && t != nil && !from.isDark(id) && t.content == step.Source.Facts.Hash
}

func (m *modelSync) carried(step *runningStep, content string) string {
	content = plain(content)
	if step.Side == OneDrive && m.w.alters && len(content) > 1 && content[len(content)-1]%2 == 0 {
		return content + alteredMark
	}

	return content
}

func (m *modelSync) make(step *runningStep, parent string) (Facts, Version, bool) {
	s := m.w.sides[step.Side]
	if step.Type == syncdomain.ItemTypeFolder {
		b := m.w.newBody(true, "")
		if t := m.w.sides[step.Side.Other()].things[m.otherID(step)]; t != nil {
			b.origin = t.origin
		}
		t := s.add(parent, step.To.Name, b)

		return s.facts(t, b), step.Version, true
	}
	source, there := m.source(step)
	if !there {
		return Facts{}, 0, false
	}
	b := m.w.newBody(false, m.carried(step, source.content))
	b.origin = source.origin
	version := step.Version
	if step.Side == OneDrive && b.content != "" { // OneDrive takes a new file in two parts
		b.content, version = "", NoContent
	} else if step.Side == Here {
		m.useBegunIdentity(step, b)
	}
	t := s.add(parent, step.To.Name, b)
	if step.Side == OneDrive && m.w.rnd.Intn(2) == 0 { // the answer arrived and was noted
		known := step.begun.Facts
		known.ID = t.id
		m.note(step, known, step.begun.At)
	}

	return s.facts(t, b), version, true
}

func (m *modelSync) otherID(step *runningStep) string {
	id, _ := m.idOf(step.Item, step.Side.Other())

	return id
}

func (m *modelSync) useBegunIdentity(step *runningStep, b *body) {
	if step.begun.Facts.HasIdentity {
		b.number = step.begun.Facts.Identity.Inode
		if !m.w.noBirthTimes {
			b.born = step.begun.Facts.Identity.BirthTime
		}
	}
}

func (m *modelSync) write(step *runningStep, t *thing) (Facts, Version, bool) {
	source, there := m.source(step)
	if !there {
		return Facts{}, 0, false
	}
	m.checkDestroyed(step, t)
	s := m.w.sides[step.Side]
	m.onWrite(t.origin, source.origin)
	if step.Side == OneDrive {
		t.origin = source.origin
		t.content, t.changed = m.carried(step, source.content), m.w.clock+1

		return s.facts(t, t.body), step.Version, true
	}
	b := m.w.newBody(false, plain(source.content))
	b.origin = source.origin
	m.useBegunIdentity(step, b)
	t.body = b

	return s.facts(t, b), step.Version, true
}

// checkDestroyed is replaced by the random runs, which know what the user
// destroyed.
func (m *modelSync) checkDestroyed(step *runningStep, t *thing) {
	if m.destroyed != nil && !t.folder && t.content != "" && !m.destroyed(plain(t.content)) {
		m.breachf("%v of %d on %v destroys %q, which the user still wants", step.Kind, step.Item, step.Side, t.content)
	}
	for id, other := range m.w.sides[Here].things {
		if step.Kind == Delete && step.Side == OneDrive && other.origin == t.origin && m.hidLater(id, t.origin) {
			m.breachf("%v of %d deletes %q on OneDrive, which is out of sight here", step.Kind, step.Item, t.content)
		}
	}
}

// hidLater reports whether the thing is in a folder that went out of sight
// after sync had last seen it.
func (m *modelSync) hidLater(id string, origin int) bool {
	s := m.w.sides[Here]
	if !s.isDark(id) {
		return false
	}
	for t := s.things[id]; t != nil; t = s.things[t.parent] {
		if s.dark[t.id] && m.darkWhenSeen[origin][t.id] {
			return false
		}
	}

	return true
}

// Want is where an item belongs with which content, and whether it does.
type Want struct {
	Place   Place
	Version Version
	Lives   bool
}

// Want returns what was decided for the item.
func (d *Decision) Want(key Key) (Want, bool) {
	x := d.seen.by[key]
	if x == nil {
		return Want{}, false
	}

	return Want{Place: x.want.Place, Version: x.want.Version, Lives: x.lives}, true
}

// nextKey is above every key the decision used.
func (d *Decision) nextKey() Key { return d.seen.known.NextKey }

// openWork carries d out and leaves it whole for the test to look at: the work
// forgets what is done.
func openWork(d *Decision, mode syncdomain.SyncMode) *Work {
	seen, own := *d.seen, *d
	seen.by, own.seen = maps.Clone(seen.by), &seen

	return OpenWork(&own, mode)
}
