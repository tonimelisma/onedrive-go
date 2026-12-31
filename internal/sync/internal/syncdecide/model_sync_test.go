package syncdecide

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// modelSync is the smallest engine around the decision: it looks, decides,
// saves, and runs steps side by side against the fake sides. Its store is
// what a crash leaves, and as in the engine all that a note is written to: the
// work under way is told only how a step ended.
type modelSync struct {
	w     *fakeWorld
	store modelStore
	next  Key
	looks int64
	// dark is the look at which each folder went out of sight, of those that
	// were when the last decision was saved, and knownHere the last one before
	// which sync saw a thing here or changed it.
	dark      map[string]int64
	knownHere map[int]int64
	// inFront are the folders of the last look that stood in front of another.
	inFront []string
	// knownIn is the folder each thing here was in when sync last saw or changed it.
	knownIn map[*thing]string
	// notMissed are the things the last look here showed, or showed the folder of
	// out of sight.
	notMissed []*thing

	mode    syncdomain.SyncMode
	confirm bool // the user confirms every held delete
	gone    bool // the disk does not show anything
	stale   bool // OneDrive answers with old listings
	// slips says that a look here can lack what moves meanwhile (Listing.IsUnsettled,
	// Lost and Unsure), and cuts that this is what stands under a temporary name.
	slips, cuts bool
	slipped     bool // the last look here did, by a change that has another one follow
	// releasing says that the tree here was let go, until sync has decided again.
	releasing bool
	lastSeen  int64
	serve     *Listing // what OneDrive answers next, if set
	reads     []Read   // the direct reads of the last look
	refuses   func(*Step) bool
	// between runs before each thing that happens, and crash says whether the
	// process dies there.
	between func()
	crash   func() bool
	// stable says to check after each step that a new look decides the same.
	stable bool
	// without is what to leave out of the part of the drive that a decision is
	// made from again.
	without omission
	// oneIn is of how many decisions one is made again from what the store reads
	// for it, 0 for each; decided counts them.
	oneIn, decided int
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
	// halves says that a move here links the file to its new name first.
	halves bool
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
		w: w, store: modelStore{}, next: 1, rules: map[string]bool{}, knownHere: map[int]int64{}, knownIn: map[*thing]string{},
		refuses: func(*Step) bool { return false }, between: func() {}, crash: func() bool { return false },
		onStep: func(*Step) {}, onWrite: func(_, _ int) {}, onMove: func(*fakeSide, *thing) {}, onCut: func(*runningStep) {}, trace: func(string, ...any) {},
	}
}

// modelNow dates the conflict names.
func modelNow() time.Time { return time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC) }

// loseStore has a new store take over.
func (m *modelSync) loseStore() {
	m.store, m.next, m.dark = modelStore{}, 1, nil
}

func (m *modelSync) known() Known {
	k := Known{NextKey: m.next, Releasing: m.releasing}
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
	m.looks++
	m.inFront = nil
	look[Here].Began, look[Here].Unread = m.looks, 0
	for _, since := range m.unread() {
		look[Here].Unread = max(look[Here].Unread, since)
	}
	slipped := m.slip(&look[Here])
	m.slipped = len(slipped) > 0
	m.notMissed = nil
	for id, t := range m.w.sides[Here].things {
		if slipped[id] {
			continue
		}
		if !m.w.sides[Here].isDark(id) {
			m.knownIn[t] = t.parent
		}
		if !m.isMissed(t) {
			m.notMissed = append(m.notMissed, t)
		}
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

// whatSlips is what the look will lack, empty when it lacks nothing.
func (m *modelSync) whatSlips(look *Listing) string {
	switch {
	case !m.slips || m.w.rnd.Intn(2) != 0:
		return ""
	case m.cuts:
		return m.w.sides[Here].aside()
	case len(look.Entries) == 0:
		return ""
	default:
		return look.Entries[m.w.rnd.Intn(len(look.Entries))].Ref
	}
}

// slip has a look here lack one thing and all in it, as when it moves behind the back of the
// scan, and returns their IDs. The look is unsettled, or a file it lacks is Lost
// and what is synced there Unsure, as when the file is gone once it is to be hashed.
func (m *modelSync) slip(look *Listing) map[string]bool {
	ref := m.whatSlips(look)
	if ref == "" {
		return nil
	}
	slipped := map[string]bool{ref: true}
	for n := 0; n < len(slipped); {
		n = len(slipped)
		for i := range look.Entries {
			if slipped[look.Entries[i].Parent] {
				slipped[look.Entries[i].Ref] = true
			}
		}
	}
	for id, t := range m.w.sides[Here].things {
		for other, twin := range m.w.sides[Here].things {
			if slipped[id] && !slipped[other] && twin.body == t.body { // seen at its other name
				return nil
			}
		}
	}
	isFile := !slices.ContainsFunc(look.Entries, func(e Entry) bool { return e.Ref == ref && e.Type != syncdomain.ItemTypeFile })
	if look.IsUnsettled = m.cuts || !isFile || m.looks%2 == 0; !look.IsUnsettled {
		look.Unsure = m.unsure(look.Entries, slipped)
		look.Lost = identitiesOf(look.Entries, slipped)
	}
	look.Entries = slices.DeleteFunc(look.Entries, func(e Entry) bool { return slipped[e.Ref] })

	return slipped
}

// identitiesOf are the identities of the files that slipped, where the disk tells them.
func identitiesOf(entries []Entry, slipped map[string]bool) (lost []synctree.FileIdentity) {
	for i := range entries {
		if e := &entries[i]; slipped[e.Ref] && e.Facts.HasIdentity {
			lost = append(lost, e.Facts.Identity)
		}
	}

	return lost
}

// unsure are the IDs of what is synced at the place of a file that slipped, as a scan tells them.
func (m *modelSync) unsure(entries []Entry, slipped map[string]bool) map[string]bool {
	ids, refs := map[string]bool{}, map[Key]string{Root: ""}
	items := m.known().Items
	for range items { // a folder can come after what is in it
		for i := range items {
			x := &items[i]
			parent, known := refs[x.Sides[Here].Place.Parent]
			for j := range entries {
				e := &entries[j]
				if known && x.Sides[Here].Presence == Has && x.Sides[Here].Place.Name == e.Name && parent == e.Parent {
					refs[x.Key] = e.Ref
					if slipped[e.Ref] && x.Agreed != nil {
						ids[x.Sides[OneDrive].Facts.ID] = true
					}
				}
			}
		}
	}

	return ids
}

// isMissed reports whether a look here lacks the thing: neither it nor the folder
// it was known in is where sync can see it. What is known in a folder that is
// there and cannot be read is not missed before the folder is.
func (m *modelSync) isMissed(t *thing) bool {
	s := m.w.sides[Here]
	for t != nil && s.isDark(t.id) {
		in, known := m.knownIn[t]
		if !known || !s.dark[in] && !s.isDark(in) {
			return true
		}
		t = s.things[in]
	}

	return t == nil
}

// unread is the look at which each folder that cannot be read went out of sight.
func (m *modelSync) unread() map[string]int64 {
	dark := map[string]int64{}
	for id := range m.w.sides[Here].dark {
		if dark[id] = m.looks; m.dark[id] != 0 {
			dark[id] = m.dark[id]
		}
	}
	for _, id := range m.inFront {
		dark[id] = cmp.Or(m.dark[id], m.looks)
	}

	return dark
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
	m.next, m.decision, m.dark, m.releasing = d.nextKey(), d, m.unread(), false
	m.work = OpenWork(d, m.mode)
	for _, note := range d.Notes {
		m.rules[note.Rule] = true
	}
	if m.onLook != nil {
		m.onLook(m.shown())
	}
	for _, t := range m.notMissed { // by the items sync takes them for
		m.knownHere[t.origin] = m.looks
	}
	m.traceDecision()
	m.checkFolders()

	return nil
}

// shown are the things sync has for each item.
func (m *modelSync) shown() map[Key]*taken {
	shown := map[Key]*taken{}
	for _, x := range m.decision.seen.rows {
		it := &taken{}
		for side, s := range m.w.sides {
			// Another thing can have the name of an item that is out of sight.
			if id, known := m.idOf(x.Key, Side(side)); known && id != "" {
				if t := s.things[id]; t != nil && t.folder != x.isFile() {
					it.on[side] = t
				}
			}
			it.has[side] = x.Sides[side].Presence == Has
			if held := &x.Sides[side]; x.Agreed != nil && held.Version == x.Agreed.Version && held.Facts.Hash != "" {
				it.common = plain(held.Facts.Hash)
			}
		}
		it.alike = x.Sides[Here].Version == x.Sides[OneDrive].Version
		it.together = it.has[OneDrive] && it.has[Here] && x.Sides[Here].Facts.ChangeTime <= m.lastSeen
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
		s, reads, err := m.recognize(&known, &look)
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
	m.checkAsksAgain(seen, &look[Here])
	policy := &Policy{Now: modelNow(), Approved: map[ItemDelete]bool{}}
	if m.confirm {
		for _, x := range seen.rows {
			policy.Approved[x.deleteOn(Here)] = true
			policy.Approved[x.deleteOn(OneDrive)] = true
		}
	}
	d, err := Decide(seen, policy)
	if err != nil {
		return nil, err
	}

	if slices.ContainsFunc(d.Held, func(held HeldDelete) bool { return held.ID == "" }) {
		return nil, errors.New("a held delete names no item of OneDrive's")
	}

	m.decided++
	if m.oneIn > 0 && m.decided%m.oneIn != 0 {
		return d, nil
	}
	if syncfixture.RaceDetectorEnabled && m.without == nothing && m.decided%64 != 0 {
		return d, nil // a history is one goroutine's
	}

	return d, sameFromPart(&known, &look, policy, d, m.without)
}

// recognize recognizes the items, again where a folder stands in front of a synced one.
func (m *modelSync) recognize(known *Known, look *Look) (*Seen, []Read, error) {
	for {
		seen, reads, err := Recognize(*known, look)
		if err != nil || len(reads) > 0 || len(seen.OutOfSight) == 0 {
			return seen, reads, err
		}
		m.hide(&look[Here], seen.OutOfSight)
	}
}

// hide marks the folders that stand in front of another, as the engine has the store do.
func (m *modelSync) hide(here *Listing, refs []string) {
	m.inFront = append(m.inFront, refs...)
	for i := range here.Entries {
		e := &here.Entries[i]
		e.LeftAlone = e.LeftAlone || slices.ContainsFunc(m.inFront, func(id string) bool { return m.w.sides[Here].isIn(e.Ref, id) })
		if slices.Contains(m.inFront, e.Ref) {
			e.Facts, e.InFront = Facts{}, true
		}
	}
	for _, since := range m.unread() {
		here.Unread = max(here.Unread, since)
	}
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
		m.trace("  %d %v want %v lives %v held %v frozen %v agreed %v", x.Key, x.Type, x.want, x.lives, x.held, x.frozen(), x.Agreed)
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
	for _, left := range m.work.Left() {
		if left.Reason == Running {
			m.breachf("item %d %v is left as being done, and nothing runs", left.Item, left.Side)
		}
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
	x := m.decision.seen.by[step.Item] // the work has its own copy by now, and forgets what is done
	x.Item = x.After(&step.Step, step.result)
	m.store.change(step.Item, func(item *Item) { *item = item.After(&step.Step, step.result) })
	m.checkFolders()
	if after := m.wrong(); step.Kind != SetAside && after >= before && step.nameLeft == nil {
		m.breachf("step %v leaves %d things wrong of %d", step.Step, after, before)
	}
}

// checkFolders checks that whatever has or had a place here has it in a folder with one, so
// that a path leads to it: a delete on OneDrive looks there whether its item is back. A file
// that was only told its place can have it in a folder that is still to be made here.
func (m *modelSync) checkFolders() {
	item := func(key Key) (*Item, error) {
		if x := m.decision.seen.by[key]; x != nil {
			return &x.Item, nil
		}

		return nil, ErrNoPath
	}
	for _, x := range m.decision.seen.rows {
		for side := range x.Sides {
			if _, err := PathOf(item, Side(side), x.Sides[side].On()); err != nil {
				m.breachf("item %d %v: %v", x.Key, Side(side), err)
			}
		}
		place := x.Sides[Here].Place
		if place.Name == "" || place.Parent == Root || x.isFile() && x.Sides[Here].Presence == None {
			continue
		}
		if !hasPlaceHere(m.decision.seen.by[place.Parent]) {
			m.breachf("item %d has a place here in %d, which has none", x.Key, place.Parent)
		}
	}
}

// hasPlaceHere reports whether a folder has a place here, if only under a temporary name. One that
// is remembered here and that this look did not find may have given its place up (givePlaces), and
// is looked for where OneDrive has it.
func hasPlaceHere(folder *row) bool {
	if folder == nil {
		return false
	}
	isMissing := folder.unmet && folder.Sides[Here].Presence == Has && folder.Sides[OneDrive].Presence != None

	return isMissing || folder.Sides[Here].On().Name != ""
}

// checkAsksAgain checks that the next look is asked for when this one left open what became of an
// item here, and nothing that could not be read says so.
func (m *modelSync) checkAsksAgain(seen *Seen, here *Listing) {
	lacks := seen.Lacks()
	for _, x := range seen.rows {
		isOpen := x.unmet && x.Sides[Here].Presence == Has && !x.elsewhere(Here) && !x.leftAlone(Here)
		if isOpen && here.Unread == 0 && !lacks[Read{Here: x.Key}] {
			m.breachf("nothing asks what became of item %d here", x.Key)
		}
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
	// As the engine: an earlier step of the item can have changed what it has.
	x := m.work.Item(step.Item)
	step.Before, step.Source = x.Sides[step.Side], x.Sides[step.Side.Other()]
	for side, s := range m.w.sides {
		if id, known := m.idOf(step.Item, Side(side)); known && s.things[id] != nil {
			step.origin = s.things[id].origin
		}
	}
	m.trace("begin %v %d %v to %v", step.Kind, step.Item, step.Side, step.To)
	if second, has := step.Before.SecondName(); has && second != step.To {
		// As an executor, before the step's own note replaces the one that names it.
		id, known := m.idOf(step.Item, step.Side)
		if t := m.w.sides[step.Side].things[id]; !known || t == nil || !m.removeOtherHalf(step, t) {
			step.acted = true // it ends here, and leaves the note that knows the second name

			return
		}
	}
	step.halves = step.Kind == Move && step.Side == Here && step.Type == syncdomain.ItemTypeFile && !m.w.noIdentity && m.w.rnd.Intn(4) == 0
	facts := Facts{Hash: step.Source.Facts.Hash, Size: step.Source.Facts.Size}
	switch {
	case step.Kind == Delete || step.Kind == Move:
		facts = Facts{ID: step.Before.Facts.ID}
	case step.Side == OneDrive:
		facts.ID = step.Before.Facts.ID
	case step.Type == syncdomain.ItemTypeFile && !m.w.noIdentity:
		// The file is written beside its name first, so its identity is known.
		b := m.w.newBody(false, "")
		parent, _ := m.idOf(step.To.Parent, Here)
		facts.Identity.Device, facts.Identity.Inode, facts.HasIdentity = m.w.sides[Here].deviceIn(m.w.sides[Here].things[parent]), b.number, true
		if facts.Identity.BirthTime = b.born; m.w.noBirthTimes {
			facts.Identity.BirthTime = 0
		}
	}
	m.note(step, &facts, m.w.clock+1)
}

func (m *modelSync) note(step *runningStep, known *Facts, at int64) {
	step.begun = Begun{Kind: step.Kind, To: step.To, Version: step.Version, Facts: *known, At: at}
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
	if step.Side == Here {
		m.knownHere[step.origin] = m.looks
		for _, t := range m.w.sides[Here].things {
			if t.origin == step.origin {
				m.knownIn[t] = t.parent
			}
		}
	}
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
		// The system neither removes nor renames the folder of a disk.
		if t = s.things[id]; !known || t == nil || !m.isAsBefore(step, t) || t.disk != nil && step.Kind != Write {
			return Facts{}, 0, false
		}
	}
	switch step.Kind {
	case Delete:
		if len(s.inside(t.id)) > 0 {
			return Facts{}, 0, false
		}
		s.takeForEqual(t, step.origin)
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
	if step.halves && s.at(parent, step.To.Name) == nil { // in two halves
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
	s.move(t, parent, step.To.Name)
	m.removeOtherHalf(step, t)
	m.onMove(s, t)

	return s.facts(t, t.body), step.Before.Version, true
}

// takeForEqual lets t be the file of the item that is deleted when the user put
// it where an equal one of that item was, which is still there too. On a disk that
// does not tell the two apart a delete proves the content, which is what a file is
// (ADR 0004), and not which of two equal files it takes.
func (s *fakeSide) takeForEqual(t *thing, item int) {
	for _, id := range slices.Sorted(maps.Keys(s.things)) {
		if other := s.things[id]; !t.folder && !other.folder && t.origin != item && other.origin == item && other.content == t.content {
			t.origin, other.origin = item, t.origin
		}
	}
}

// removeOtherHalf takes away the second name a half-done move left, if it is there.
func (m *modelSync) removeOtherHalf(step *runningStep, t *thing) bool {
	second, has := step.Before.SecondName()
	if !has {
		return false
	}
	s := m.w.sides[step.Side]
	parent, known := m.idOf(second.Parent, step.Side)
	other := s.at(parent, second.Name)
	if !known || other == nil || other == t || other.body != t.body {
		return false
	}
	s.remove(other.id)

	return true
}

// isAsBefore is the live check: the item is where and what sync last knew. As the
// executor does, it refuses another entry that was put at the name of a known one, and a
// file here whose inode changed since, unless it is to be deleted: its content decides then.
func (m *modelSync) isAsBefore(step *runningStep, t *thing) bool {
	s := m.w.sides[step.Side]
	place := step.Before.On()
	parent, known := m.idOf(place.Parent, step.Side)
	was, is := &step.Before.Facts, s.facts(t, t.body)
	if was.HasIdentity && is.HasIdentity && !synctree.SameIdentity(was.Identity, is.Identity) {
		return false
	}
	if !t.folder && step.Side == Here && step.Kind != Delete && was.ChangeTime != is.ChangeTime {
		return false
	}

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
		m.note(step, &known, step.begun.At)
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
		if step.Kind == Delete && step.Side == OneDrive && other.origin == t.origin && m.wentDark(id, t.origin) {
			m.breachf("%v of %d deletes %q on OneDrive, which is out of sight here", step.Kind, step.Item, t.content)
		}
	}
}

// wentDark reports whether the thing is in a folder that went out of sight
// after the last look here that did not lack the item: the two may have gone
// together. An item is missing from the look that first shows it so (R-2.4.12). What was
// moved into a folder that has long been unreadable loses nothing. It is still
// here, and goes up again once the folder can be read.
func (m *modelSync) wentDark(id string, origin int) bool {
	s := m.w.sides[Here]
	if !s.isDark(id) {
		return false
	}
	for t := s.things[id]; t != nil; t = s.things[t.parent] {
		if s.dark[t.id] && m.dark[t.id] <= m.knownHere[origin] {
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
