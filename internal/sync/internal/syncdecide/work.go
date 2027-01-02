package syncdecide

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Reason says why something a decision wants is not done.
type Reason string

// The reasons. Waits is for another item, which Left names; the rest end on
// their own or by the user.
const (
	Waits       Reason = "waits for another item"
	Running     Reason = "is being done"
	HeldBack    Reason = "its delete waits for a confirmation"
	Vanished    Reason = "everything on that side is gone, which waits for a confirmation"
	NotSeen     Reason = "it can't be read, or is something that sync leaves alone"
	Missing     Reason = "it was not found, and may be in what can't be read"
	Unplaced    Reason = "this look could not say where it is"
	NameTaken   Reason = "something else has the name"
	BehindLink  Reason = "it would go through a symbolic link, or lead a relative one elsewhere"
	HoldsOthers Reason = "the folder holds something that sync leaves alone"
	HoldsHeld   Reason = "the folder holds something whose delete waits for a confirmation"
	OtherWay    Reason = "this run does not change that side"
	SameName    Reason = "this run does not give it another name than one that OneDrive takes for the same"
	Refused     Reason = "the step was refused"
	Stays       Reason = "it stays where it is"
)

// Left is one thing a decision wants that is not done.
type Left struct {
	ItemSide

	Reason Reason
	// On is the item waited for when Reason is Waits, the link when it is BehindLink, what can't be
	// seen when it is NotSeen, Missing or Unplaced, the one that has the name when it is NameTaken,
	// none for something sync leaves alone, and when it is SameName the one whose name is the same.
	On ItemSide
	// ForName says that the item On is waited for because it has the name.
	ForName bool
	// At is where something is in the way that is no item: what has the name when Reason is
	// NameTaken, and one thing in the folder, if its name is known, when it is HoldsOthers.
	At Place
	// Kind is what is to be done.
	Kind StepKind
	// otherWay says that it is on the side that a one-way run does not change.
	otherWay bool
}

// Fate is what comes of something left when the run is over.
type Fate int

// The fates.
const (
	Blocked     Fate = iota // it stays undone until what it waits for has changed
	Unconfirmed             // a delete that waits for the user, which the run says itself
	OtherSide               // it is on the side that the run does not change, which the run says too
	Later                   // the next look or a retry can do it
	Settled                 // nothing is to be done: the folder stays for what sync leaves alone in it
)

// Fate is that of l, which comes to end (Work.Causes). What the run or the hold of deletes
// keeps back itself is one thing, and what waits for such a thing is another: that is blocked. So is what would be blocked in a
// run in both directions too.
func (l *Left) Fate(end *Left) Fate {
	if l.Reason == HeldBack {
		return Unconfirmed
	}
	fate := Blocked
	switch end.Reason { //nolint:exhaustive // the rest does not end by itself, in whatever direction the run goes
	case HoldsOthers:
		if l.Kind == Delete {
			return Settled
		}

		return Blocked
	case Running, Refused, Unplaced:
		fate = Later
	case OtherWay, SameName, Waits:
	default:
		return Blocked
	}
	if l.otherWay {
		return OtherSide
	}

	return fate
}

// Work hands out the steps of a decision that are safe now. Every item and
// side that is not as decided has one step, which either can run or waits for
// one other item and side. Work has one owner; it does no locking.
type Work struct {
	Seen

	mode syncdomain.SyncMode
	// at are the items by where they stand, in the folders what is in one.
	at [sides]map[slot]Key
	in [sides]map[Key]map[Key]bool
	// deletes says that an item goes, which looks at who has its name and its
	// content. Without one a file is forgotten once both sides are as decided:
	// a first sync has one for every file of the drive.
	deletes bool
	// unwritten are the living files by content that a side has yet to get. One whose delete is held
	// is not among them: the side that lost it gets nothing (row.isDone), and the other keeps its copy.
	unwritten [sides]map[string][]Key
	open      map[ItemSide]state
	waiters   map[ItemSide][]ItemSide
	// ready are the steps that could run when they were last looked at.
	ready   []ItemSide
	refused map[ItemSide]StepKind
	// busy are the running steps by the name here each uses (Step.nameHere).
	busy map[slot]ItemSide
	// transfers are the steps that Resume took over: they take or read the names they
	// were begun with.
	transfers []*Step
}

// state is what became of one open item and side.
type state struct {
	kind   StepKind // of a step that can run or runs
	reason Reason   // empty when the step can run
	on     ItemSide
	// forName says that it waits for the name the other item stands at.
	forName bool
	at      Place // Left.At
	// uses is the name here that a running step has in Work.busy.
	uses slot
}

// OpenWork starts carrying out a decision, which it does not change. mode names
// the side a one-way run does not change.
func OpenWork(d *Decision, mode syncdomain.SyncMode) *Work {
	w := &Work{
		Seen: *d.seen, mode: mode, open: make(map[ItemSide]state, len(d.seen.rows)), waiters: map[ItemSide][]ItemSide{},
		refused: map[ItemSide]StepKind{}, busy: map[slot]ItemSide{},
	}
	w.by, w.rows = maps.Clone(w.by), slices.Clone(w.rows)
	w.goWithLinks()
	w.index()
	for _, x := range w.rows {
		w.weigh(ItemSide{Item: x.Key, Side: Here})
		w.weigh(ItemSide{Item: x.Key, Side: OneDrive})
	}
	w.rows, w.known = nil, Known{} // by has what is still needed

	return w
}

// Resume takes over a step that an earlier decision began, which moves content
// and has changed nothing yet, before the first Ready. It holds its item and its
// name until it is Done. wanted is false when the content does not belong on the
// side any more, or what the step writes into is gone from there, the file or the folder
// of a new one: the step has to be ended, and then looked again.
func (w *Work) Resume(step *Step) (wanted bool) {
	at := ItemSide{Item: step.Item, Side: step.Side}
	s, open := w.open[at]
	x, into := w.by[at.Item], step.Item
	if step.Kind == Make {
		into = step.To.Parent
	}
	target := w.by[into]
	wanted = open && s.reason != HeldBack && s.reason != Vanished && x.lives && x.want.Version == step.Version &&
		(into == Root || target != nil && target.Sides[at.Side].Presence == Has)
	w.run(step)
	w.transfers = append(w.transfers, step)

	return wanted
}

// isDone reports whether the side is as decided.
func (x *row) isDone(side Side) bool {
	held := &x.Sides[side]
	if !x.lives {
		return held.Presence != Has
	}
	if x.held {
		return held.Presence == Gone
	}

	return x.isPlaced(side) && (!x.isFile() || held.Version == x.want.Version)
}

// isPlaced reports whether the side has the item where it belongs, and there
// alone.
func (x *row) isPlaced(side Side) bool {
	held := &x.Sides[side]
	_, second := held.SecondName()

	return held.Presence == Has && held.Aside == "" && samePlace(held.Place, x.want.Place) && !second
}

func (w *Work) index() {
	w.deletes = slices.ContainsFunc(w.rows, func(x *row) bool { return !x.lives })
	for side := range Side(sides) {
		w.at[side], w.in[side], w.unwritten[side] = make(map[slot]Key, len(w.rows)), map[Key]map[Key]bool{}, map[string][]Key{}
		for _, x := range w.rows {
			w.stand(x, side)
			waits := w.deletes && x.lives && !x.elsewhere(Here) && x.isFile() && !x.isDone(side) && !x.isWritten(side)
			if source := &x.Sides[side.Other()].Facts; waits && source.Hash != "" {
				w.unwritten[side][source.Hash] = append(w.unwritten[side][source.Hash], x.Key)
			}
		}
	}
}

func (x *row) isWritten(side Side) bool {
	return x.Sides[side].Presence == Has && x.Sides[side].Version == x.want.Version
}

func (w *Work) stand(x *row, side Side) {
	if !x.hasName(side) {
		return
	}
	for _, place := range x.standsAt(side) {
		w.at[side][slotOf(place)] = x.Key
		if w.in[side][place.Parent] == nil {
			w.in[side][place.Parent] = map[Key]bool{}
		}
		w.in[side][place.Parent][x.Key] = true
	}
}

func (w *Work) leave(x *row, side Side) {
	for _, place := range x.standsAt(side) {
		if w.at[side][slotOf(place)] == x.Key {
			delete(w.at[side], slotOf(place))
		}
		delete(w.in[side][place.Parent], x.Key)
	}
}

// standsAt is where the side has x: at two names after a half-done move.
func (x *row) standsAt(side Side) []Place {
	held := &x.Sides[side]
	if second, has := held.SecondName(); has {
		return []Place{second, held.On()}
	}

	return []Place{held.On()}
}

// maxRunning bounds the steps handed out at once: more than any run has workers
// for, and few beside a drive.
const maxRunning = 1000

// Ready returns steps that can run, a folder before what goes into it, and
// marks them as running; Done takes the result of each. There are more while
// it returns any and after each Done. When every item left waits for another
// and nothing runs, one of a ring of waiting items is put aside.
func (w *Work) Ready() []Step {
	steps := w.take()
	if len(steps) == 0 && len(w.busy) == 0 {
		w.breakRings()
		steps = w.take()
	}

	return steps
}

func (w *Work) take() (steps []Step) {
	for ; len(w.ready) > 0 && len(w.busy) < maxRunning; w.ready = w.ready[1:] {
		at := w.ready[0]
		if s := w.open[at]; s.kind != "" && s.reason == "" { // it may have changed since
			step := w.step(at, s.kind)
			if by, busy := w.busy[step.nameHere()]; busy { // its turn comes when that is done
				w.waiters[by] = append(w.waiters[by], at)

				continue
			}
			if s.kind == Move { // others may have started since it was looked at
				if between := w.folderBetween(w.by[at.Item], at.Side); between != nil {
					s = waitFor(between, at.Side)
					s.kind = Move
					w.open[at] = s
					w.waiters[s.on] = append(w.waiters[s.on], at)

					continue
				}
			}
			w.run(&step)
			steps = append(steps, step)
		}
	}

	return steps
}

// run marks a step as running, with the name here that it uses.
func (w *Work) run(step *Step) {
	at, name := ItemSide{Item: step.Item, Side: step.Side}, step.nameHere()
	w.open[at] = state{kind: step.Kind, reason: Running, uses: name}
	w.busy[name] = at
}

// nameHere is the name on this computer that the step uses. A step on OneDrive
// reads its item here, or for a delete looks whether it is back, so nothing else
// may come to the item's name meanwhile.
func (s *Step) nameHere() slot {
	if s.Side == Here {
		return slotOf(s.To)
	}

	return slotOf(s.Source.On())
}

// Done records how a step ended. Only what waited for the step is looked at
// again; Ready has what it freed. A nil result is a step that was refused: a
// note of it stays, and the next look settles what it may have done. The name
// that is free again is the one the step started with: a step on OneDrive can
// have a newer one by now, from a move of its item here that ended meanwhile.
func (w *Work) Done(step *Step, result *Result) {
	at := ItemSide{Item: step.Item, Side: step.Side}
	x := w.by[step.Item]
	delete(w.busy, w.open[at].uses)
	if result == nil || result.NameLeft != nil {
		w.refused[at] = step.Kind
	}
	if result != nil {
		w.leave(x, at.Side)
		after := *x
		after.Item = x.After(step, result)
		w.by[x.Key] = &after
		w.stand(&after, at.Side)
	}
	freed := w.waiters[at]
	delete(w.waiters, at)
	for _, other := range append(freed, at, ItemSide{Item: at.Item, Side: at.Side.Other()}) {
		if w.open[other].reason != Running || other == at {
			w.weigh(other)
		}
	}
}

// KeepFolder notes that a folder stays here for what sync ignores in it, which its delete found.
func (w *Work) KeepFolder(folder Key) { w.litter(Here, folder, "") }

// Left is everything that is not as decided and why, in a fixed order. When
// it is empty the sync is finished.
func (w *Work) Left() []Left {
	left := make([]Left, 0, len(w.open))
	for _, at := range w.sorted() {
		left = append(left, w.left(at))
	}

	return left
}

func (w *Work) left(at ItemSide) Left {
	if s, isOpen := w.open[at]; isOpen {
		return Left{
			ItemSide: at, Reason: cmp.Or(s.reason, Running), On: s.on, ForName: s.forName, At: s.at, Kind: s.kind,
			otherWay: w.forbids(at.Side),
		}
	}
	switch x := w.by[at.Item]; { // something waits for its name, and nothing is to be done with it
	case x != nil && x.held: // it is gone there, and comes back only if the user wants that
		return Left{ItemSide: at, Reason: x.whyHeld(at.Side).reason}
	case x != nil && x.sight[Here] != 0:
		return Left{ItemSide: at, Reason: x.whyUnseen()}
	}

	return Left{ItemSide: at, Reason: Stays}
}

// Causes says of everything left what it comes to: itself, or what is at the end of
// what it waits for. A ring that nothing breaks comes to one of it, which waits.
func (w *Work) Causes() map[ItemSide]Left {
	causes := make(map[ItemSide]Left, len(w.open))
	for at := range w.open {
		w.cause(at, causes)
	}

	return causes
}

func (w *Work) cause(at ItemSide, causes map[ItemSide]Left) Left {
	if _, known := causes[at]; !known {
		causes[at] = w.left(at) // a ring leads back here
		if on := causes[at]; on.Reason == Waits {
			causes[at] = w.cause(on.On, causes)
		}
	}

	return causes[at]
}

// playOut carries out what is left as if every step went well. The transfers that run
// go on, and so does each step that has to wait for one: it stays Running. Beside them no
// ring comes apart, as in Ready.
func (w *Work) playOut() {
	for steps := w.Ready(); len(steps) > 0; steps = w.Ready() {
		for i := range steps {
			if !slices.ContainsFunc(w.transfers, func(s *Step) bool { return w.Collide(s, &steps[i]) }) {
				w.Done(&steps[i], steps[i].WentWell())
			}
		}
	}
}

// Collide reports whether two steps must not run at once: they are of one item, which
// a move changes the tag of on OneDrive, or one moves or deletes a folder that the other
// has a path through.
func (w *Work) Collide(a, b *Step) bool {
	return a.Item == b.Item || w.disturbs(a, b) || w.disturbs(b, a)
}

// disturbs reports whether folder, a step that moves or deletes a folder,
// changes a path the other step uses.
func (w *Work) disturbs(folder, other *Step) bool {
	if folder.Type != syncdomain.ItemTypeFolder || folder.Kind == Make {
		return false
	}

	return w.isIn(other.Item, folder) || other.Side == folder.Side && w.isIn(other.To.Parent, folder)
}

func (w *Work) isIn(key Key, folder *Step) bool {
	x := w.by[key]
	for n := 0; x != nil && x.Key != folder.Item && n < MaxFolders; n++ {
		x = w.by[x.Sides[folder.Side].On().Parent]
	}

	return x != nil && x.Key == folder.Item
}

// Item is what is known now of an item, nil when the work does not have it.
func (w *Work) Item(key Key) *Item {
	if x := w.by[key]; x != nil {
		return &x.Item
	}

	return nil
}

// StandsHere is the item known to stand at a path here, or else the file that
// stands at one of the folders above it, below which nothing can be, with the
// path it stands at. It is nil when nothing known is there. What is not here
// any more has no say: a folder deleted here can have left its name to another.
func (w *Work) StandsHere(path string) (*Item, string) {
	parent, end := Root, 0
	for name := range strings.SplitSeq(path, "/") {
		end += len(name)
		x := w.by[w.at[Here][slotOf(Place{Parent: parent, Name: name})]]
		if x == nil {
			return nil, ""
		}
		if x.isFile() || end == len(path) {
			return &x.Item, path[:end]
		}
		parent = x.Key
		end++ // the slash
	}

	return nil, ""
}

func (w *Work) sorted() []ItemSide {
	return slices.SortedFunc(maps.Keys(w.open), func(a, b ItemSide) int {
		return cmp.Or(cmp.Compare(a.Item, b.Item), cmp.Compare(a.Side, b.Side))
	})
}

// weigh works out the step of an item and side and what it waits for.
func (w *Work) weigh(at ItemSide) {
	x := w.by[at.Item]
	if x == nil || x.isDone(at.Side) {
		delete(w.open, at)
		if x != nil && !w.deletes && x.needsName() && x.isFile() && x.isDone(at.Side.Other()) {
			w.leave(x, Here)
			w.leave(x, OneDrive)
			delete(w.by, x.Key)
		}

		return
	}
	if at.Side == Here && x.leftAlone(OneDrive) {
		return // it stays here as it is, since nothing comes here from where OneDrive has it
	}
	kind := x.kind(at.Side)
	s := w.next(x, at.Side, kind)
	s.kind = cmp.Or(s.kind, kind)
	w.open[at] = s
	if s.reason == Waits {
		w.waiters[s.on] = append(w.waiters[s.on], at)
	}
	if s.reason == "" {
		w.ready = append(w.ready, at)
	}
}

// kind is what is to be done to the item on a side that is not as decided.
func (x *row) kind(side Side) StepKind {
	switch {
	case !x.lives:
		return Delete
	case x.isPlaced(side):
		return Write
	case x.Sides[side].Presence == Has:
		return Move
	default:
		return Make
	}
}

func waitFor(x *row, side Side) state {
	return state{reason: Waits, on: ItemSide{Item: x.Key, Side: side}}
}

func (w *Work) next(x *row, side Side, kind StepKind) state {
	var s state
	switch {
	case x.held:
		return x.whyHeld(side)
	case x.frozen(): // nothing is done with it, whatever else is in its way
		return state{reason: x.whyUnseen(), on: ItemSide{Item: x.Key, Side: side}}
	case kind == Delete:
		s = w.nextDelete(x, side)
	case kind == Write:
		s = state{kind: Write}
	default:
		s = w.nextPlace(x, side, kind)
	}
	if s.reason != "" {
		return s
	}
	link, unseen := w.linkIn(x, side, s.kind), w.frozenOn(x, side, s.kind)
	switch {
	case w.vanished[side]:
		return state{reason: Vanished}
	case link != nil:
		return state{kind: s.kind, reason: BehindLink, on: ItemSide{Item: link.Key, Side: Here}}
	case unseen != nil:
		return state{reason: unseen.whyUnseen(), on: ItemSide{Item: unseen.Key, Side: side}}
	case w.forbids(side):
		return w.leftByMode(x, side, s.kind)
	case w.refused[ItemSide{Item: x.Key, Side: side}] == s.kind:
		return state{reason: Refused}
	}

	return s
}

// leftByMode is the state of a step on the side that a one-way run does not change. Such a run cannot
// give what was made here another name than one that OneDrive takes for the same: the user has to
// rename one of the two.
func (w *Work) leftByMode(x *row, side Side, kind StepKind) state {
	on := x.Sides[side].On()
	other := w.by[w.at[OneDrive][slotOf(on)]]
	if x.Agreed != nil || other == nil || other.Sides[OneDrive].On().Name == on.Name {
		return state{kind: kind, reason: OtherWay}
	}
	reason := SameName
	if other == x { // nothing else would say so
		reason = NameTaken
	}

	return state{kind: kind, reason: reason, on: ItemSide{Item: other.Key, Side: OneDrive}}
}

// whyHeld is what the delete of a held item waits for.
func (x *row) whyHeld(side Side) state {
	if x.unseen == nil {
		return state{reason: HeldBack}
	}

	return state{kind: Delete, reason: x.unseen.whyUnseen(), on: ItemSide{Item: x.unseen.Key, Side: side}}
}

// whyUnseen is why nothing is done with an item that is frozen.
func (x *row) whyUnseen() Reason {
	switch {
	case x.later():
		return Unplaced
	case x.Sides[Here].Missed != 0:
		return Missing
	default:
		return NotSeen
	}
}

// nextDelete deletes a folder after everything in it, and a file after every
// file with the same content that the side has yet to get (R-2.17.11).
func (w *Work) nextDelete(x *row, side Side) state {
	if inside := w.in[side][x.Key]; len(inside) > 0 {
		return waitFor(w.by[slices.Max(slices.Collect(maps.Keys(inside)))], side)
	}
	if w.holding[side][x.Key] {
		return state{reason: HoldsHeld}
	}
	if w.isLittered(side, x.Key) && (side == OneDrive || x.link() == synctree.NoLink) {
		return state{reason: HoldsOthers, at: Place{Parent: x.Key, Name: w.littered[side][x.Key]}}
	}
	for _, key := range w.unwritten[side][x.Sides[side].Facts.Hash] { // never of a folder or an unknown content
		if other := w.by[key]; !other.isWritten(side) {
			return waitFor(other, side)
		}
	}

	return state{kind: Delete}
}

// nextPlace makes x on the side or moves it to its place: once its folder is
// there, the name is free, and, for a make, the other side holds it at its
// final place.
func (w *Work) nextPlace(x *row, side Side, kind StepKind) state {
	source := &x.Sides[side.Other()]
	if w.linkIn(x, side, kind) != nil { // next says so: it waits for no name and no folder
		return state{kind: x.whereItStays(side, kind)}
	}
	if parent := w.by[x.want.Place.Parent]; parent != nil && parent.Sides[side].Presence != Has {
		return waitFor(parent, side)
	}
	if between := w.folderBetween(x, side); between != nil {
		return waitFor(between, side)
	}
	at := slotOf(x.want.Place)
	if occupant := w.at[side][at]; occupant != Root && occupant != x.Key {
		return state{reason: Waits, on: ItemSide{Item: occupant, Side: side}, forName: true}
	}
	if w.taken[side][at] {
		return state{reason: NameTaken, at: x.want.Place}
	}
	if kind == Move {
		return state{kind: Move}
	}
	if source.Presence == Has && (source.Aside != "" || !samePlace(source.Place, x.want.Place)) {
		return waitFor(x, side.Other())
	}
	if in := w.unplacedIn(x, side); in != nil {
		return state{kind: Make, reason: Unplaced, on: ItemSide{Item: in.Key, Side: side}}
	}

	return state{kind: Make}
}

// unplacedIn is an item remembered in the folder here that the look cannot say the place of, or nil.
// Were the folder made anew before, the next look would miss in it what was never there.
func (w *Work) unplacedIn(folder *row, side Side) *row {
	for _, key := range slices.Sorted(maps.Keys(w.in[side][folder.Key])) {
		if x := w.by[key]; side == Here && x.later() {
			return x
		}
	}

	return nil
}

// whereItStays is the step to take for x when a link keeps it from the one of the kind: a file that
// can't be moved gets its content where it stands.
func (x *row) whereItStays(side Side, kind StepKind) StepKind {
	if kind == Move && x.isFile() && !x.isWritten(side) {
		return Write
	}

	return kind
}

// folderBetween is the folder that x waits for before it can move into the
// folder it belongs in, because that one is inside x or may come to be: of two
// moves that run at once, each right alone, either can end first and put its
// folder into the other's. It is nil when x can move.
func (w *Work) folderBetween(x *row, side Side) *row {
	if x.isFile() || x.Sides[side].Presence != Has {
		return nil // nothing is inside it
	}
	between, _ := w.wayUp(w.by[x.want.Place.Parent], x, side, map[Key]bool{})

	return between
}

// wayUp reports whether x is at or above from, where a folder that is being
// moved is both where it was and where it goes. between is the folder on the
// way that is being moved, or else the lowest that has yet to move.
func (w *Work) wayUp(from, x *row, side Side, seen map[Key]bool) (between *row, found bool) {
	if from == nil || from == x || seen[from.Key] {
		return nil, from == x
	}
	seen[from.Key] = true
	between, found = w.wayUp(w.by[from.Sides[side].Place.Parent], x, side, seen)
	if !found && w.isMoving(from, side) {
		between, found = w.wayUp(w.by[from.want.Place.Parent], x, side, seen)
	}
	if found && !samePlace(from.Sides[side].Place, from.want.Place) && (between == nil || !w.isMoving(between, side)) {
		between = from
	}

	return between, found
}

func (w *Work) isMoving(x *row, side Side) bool {
	s := w.open[ItemSide{Item: x.Key, Side: side}]

	return s.reason == Running && s.kind == Move
}

// StepLeft is the step that is left (Left.Kind).
func (w *Work) StepLeft(left *Left) Step { return w.step(left.ItemSide, left.Kind) }

// step is the step of the kind for an item and side as they are now.
func (w *Work) step(at ItemSide, kind StepKind) Step {
	x := w.by[at.Item]
	step := Step{
		Kind: kind, Item: x.Key, Type: x.Type, Side: at.Side,
		Before: x.Sides[at.Side], Source: x.Sides[at.Side.Other()], To: x.want.Place, Version: x.want.Version,
	}
	switch kind {
	case Make, Move: // to where x belongs
	case SetAside:
		step.To = w.asidePlace(x, at.Side)
	case Write:
		step.To = step.Before.On()
	case Delete:
		step.To, step.Confirmed = step.Before.On(), w.approved[x.deleteOn(at.Side)]
	}

	return step
}

// forbids reports whether a one-way run leaves the side unchanged.
func (w *Work) forbids(side Side) bool {
	return w.mode == syncdomain.SyncUploadOnly && side == Here || w.mode == syncdomain.SyncDownloadOnly && side == OneDrive
}

// frozenOn is what keeps x from being touched because it could not be seen: x, a folder it is in,
// or into, the one that the step is taken in, or one above that. It is nil when all could. A step
// here is taken where that folder is here now, wherever it belongs.
// A folder that is known not to be at its place here (row.elsewhere) says nothing against a step
// on OneDrive for what is here now, whether that is in it there or leaves it.
func (w *Work) frozenOn(x *row, side Side, kind StepKind) *row {
	if x.frozen() {
		return x
	}
	stops := func(up *row) bool { return up.frozen() && (side == Here || !up.elsewhere(Here)) }
	into := x.want.Place.Parent
	if kind == Write { // which goes where x is, also when a link keeps that from where it belongs
		into = x.Sides[side].Place.Parent
	}
	for up := w.by[into]; up != nil; {
		if stops(up) {
			return up
		}
		folder := up.want.Place.Parent
		if side == Here {
			folder = up.folderHere()
		}
		up = w.by[folder]
	}
	if x.Sides[side].Presence != Has {
		return nil
	}
	for up := w.by[x.Sides[side].Place.Parent]; up != nil; up = w.by[up.Sides[side].Place.Parent] {
		if stops(up) {
			return up
		}
	}

	return nil
}

// breakRings finds the rings of items that each wait for the next and puts
// one item of each aside: one that stands at a name the ring wants. A chain
// that ends in something that cannot move, or that comes to the side that a one-way run
// does not change, is no ring and just waits.
func (w *Work) breakRings() {
	done := map[ItemSide]bool{}
	for _, start := range w.sorted() {
		var path []ItemSide
		for at := start; !done[at] && w.open[at].reason == Waits && !w.forbids(at.Side); at = w.open[at].on {
			if from := slices.Index(path, at); from >= 0 {
				w.putAside(path[from:])

				break
			}
			path = append(path, at)
		}
		for _, at := range path {
			done[at] = true
		}
	}
}

// asidePrefix and what makes the name its own (asidePlace) stand before an item's own name
// while it is set aside, for people to see whose it is. The name proves nothing: a
// temporary name is one that sync wrote down (Held.Aside, a begun SetAside).
const asidePrefix = ".swap-"

// putAside opens the step that sets one item of the ring aside, the one known
// longest that can be.
func (w *Work) putAside(ring []ItemSide) {
	slices.SortFunc(ring, func(a, b ItemSide) int { return cmp.Compare(w.open[a].on.Item, w.open[b].on.Item) })
	for _, at := range ring {
		s := w.open[at]
		if s.forName && !w.forbids(s.on.Side) && w.frozenOn(w.by[s.on.Item], s.on.Side, SetAside) == nil && w.refused[s.on] != SetAside {
			w.open[s.on] = state{kind: SetAside}
			w.ready = append(w.ready, s.on)

			return
		}
	}
}

// asidePlace is the temporary name of x in this decision, made of its key and of when the
// decision was made. Nobody is asked whether it is free: where something has it, the step
// is refused, and the next decision has another name. A long name keeps its end: cut there it
// could end in a space or a dot, which no valid name does.
func (w *Work) asidePlace(x *row, side Side) Place {
	mark := asidePrefix + strconv.FormatInt(int64(x.Key), 36) + "-" + strconv.FormatInt(w.takenAt, 36) + "-"
	to := x.Sides[side].Place
	from := max(0, len(mark)+len(to.Name)-syncdomain.MaxLocalNameBytes)
	for from < len(to.Name) && !utf8.RuneStart(to.Name[from]) {
		from++
	}
	to.Name = mark + to.Name[from:]

	return to
}
