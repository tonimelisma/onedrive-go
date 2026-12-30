package syncdecide

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// mix is one kind of random history.
type mix struct {
	name string
	// oneSide has one side change at a time, which must win exactly.
	oneSide bool
	// crash is how often sync dies at any one moment, meddle how often the
	// user changes something then.
	crash, meddle float64
	modes, holds, holes, stale, refuses, alters, losesStore,
	links, reuses, noBirthTimes, noIdentity, slips bool
	// forgets has OneDrive lose things of its own, and the tree here let go and synced again.
	forgets bool
	// cuts has the user swap things often, sync die while something stands aside here, and
	// the scans that lack something lack just that.
	cuts bool
	// follows has links to folders made here, which sync follows. In the rounds only the
	// user here changes anything then: what each such history ends as is known, while two
	// names of one file that OneDrive changes apart have no end. After them OneDrive moves
	// things, one at a time (oneDriveMoves).
	follows bool
	// nests has many of them lead to a folder that holds others.
	nests bool
	// setsBack has the clock set back before the last round by far more than
	// the rounds that round may take.
	setsBack bool
}

func mixes() []mix {
	return []mix{
		{name: "both sides"},
		{name: "crashes", crash: 0.05, meddle: 0.1},
		{name: "one side", oneSide: true},
		{name: "one-way", modes: true},
		{name: "one-way crashes", modes: true, crash: 0.05, meddle: 0.1},
		{name: "holds and holes", holds: true, holes: true},
		{
			name: "everything", crash: 0.05, meddle: 0.1, holds: true, holes: true, stale: true, refuses: true,
			links: true, reuses: true, losesStore: true,
		},
		{name: "lost and let go", crash: 0.05, meddle: 0.1, refuses: true, forgets: true},
		{name: "altered", alters: true},
		{name: "links", links: true, reuses: true},
		{name: "no birth times", reuses: true, noBirthTimes: true, links: true},
		{name: "no identity", noIdentity: true},
		{name: "one side, links", oneSide: true, links: true, reuses: true},
		{name: "followed links", oneSide: true, follows: true},
		{name: "followed links and hard links", oneSide: true, follows: true, links: true, reuses: true},
		{name: "followed links, no birth times", oneSide: true, follows: true, links: true, reuses: true, noBirthTimes: true},
		{name: "nested followed links", oneSide: true, follows: true, nests: true},
		{name: "one side, altered", oneSide: true, alters: true},
		{name: "clock set back", crash: 0.05, meddle: 0.1, stale: true, setsBack: true},
		{name: "one side, slips", oneSide: true, slips: true},
		{name: "slips and crashes", slips: true, crash: 0.05, meddle: 0.1, stale: true, refuses: true},
		{name: "swaps cut short", slips: true, cuts: true, crash: 0.05, meddle: 0.1, refuses: true},
	}
}

func (m *mix) isCalm() bool {
	return m.crash+m.meddle == 0 && !m.modes && !m.holds && !m.holes && !m.stale && !m.refuses && !m.losesStore && !m.slips
}

// ending is what one random history came to.
type ending struct {
	bad string // what must never be
	// returned are contents the user removed that are there, twice those that
	// are there more than once, both without a listed cause.
	returned, twice []string
	// unfilled says that an empty file is there which the user did not make:
	// OneDrive was asked for it and its answer went unheard.
	unfilled bool
	rules    map[string]bool
}

type randomRun struct {
	mix
	w      *fakeWorld
	user   *modelUser
	sync   *modelSync
	rounds int
	// storeLost says that a new store took over: a file OneDrive had been
	// asked for and not yet filled is then an empty file like any other.
	storeLost bool
	letGo     bool // the tree here was let go
	trace     func(string, ...any)
}

const (
	randomRounds = 3
	randomEdits  = 4
	followRounds = 6
	movesAtLinks = 3
	nestRounds   = 8
	forgetRounds = 6
	forgetLooks  = 8
	pRefuse      = 0.1
	pLoseStore   = 0.02
	pLoseThing   = 0.2
	pLetGo       = 0.2
	pLetGoOne    = 0.8
	pCut         = 0.4
	clockSetBack = 100 * maxRounds
)

func newRandomRun(m *mix, seed int64) *randomRun {
	r := &randomRun{mix: *m, w: newFakeWorld(seed), rounds: randomRounds, trace: func(string, ...any) {}}
	r.w.noBirthTimes, r.w.noIdentity, r.w.reuses, r.w.alters = m.noBirthTimes, m.noIdentity, m.reuses, m.alters
	r.user, r.sync = newModelUser(r.w), newModelSync(r.w)
	if m.follows {
		r.rounds = followRounds // a link matters once both it and the folder have synced
	}
	if m.nests {
		r.rounds = nestRounds // it takes several to nest them
	}
	if m.forgets {
		r.rounds = forgetRounds // what is forgotten is named by what several rounds moved
	}
	r.user.links, r.user.follows, r.user.nests, r.sync.wide = m.links, m.follows, m.nests, true
	r.user.swaps, r.sync.cuts = m.cuts, m.cuts
	r.sync.destroyed = r.mayDestroy
	r.sync.onMove = func(s *fakeSide, t *thing) { noteAllIn(r.user.carried[s.side], s, t) }
	r.sync.onWrite = r.user.becomes
	r.sync.onLook = r.user.looked
	r.sync.onCut = func(step *runningStep) { r.user.cut[step.origin] = true }
	r.sync.stable = m.isCalm()
	if m.setsBack {
		r.w.clock += clockSetBack
	}

	return r
}

// mayDestroy reports whether the content was removed by the user or is
// somewhere else too.
func (r *randomRun) mayDestroy(content string) bool {
	n := 0
	for _, s := range r.w.sides {
		for _, t := range s.things {
			if plain(t.content) == content {
				n++
			}
		}
	}

	return n > 1 || r.user.isRemoved(content)
}

func (r *randomRun) play() (end *ending) {
	end = &ending{rules: r.sync.rules}
	for round := range r.rounds {
		last := round == r.rounds-1
		var err error
		if r.oneSide {
			err = r.oneSideRound()
		} else {
			err = r.round(last)
		}
		if err != nil {
			end.bad = err.Error()

			return end
		}
	}
	if r.follows {
		err := r.mended()
		for i := 0; i < movesAtLinks && err == nil; i++ {
			err = r.oneDriveMoves()
		}
		if err != nil {
			end.bad = err.Error()

			return end
		}
	}
	r.judge(end)

	return end
}

func (r *randomRun) edits(side Side) {
	for range r.w.rnd.Intn(randomEdits + 1) {
		r.user.act(side)
	}
}

//nolint:gocyclo // one switch per kind of trouble
func (r *randomRun) round(last bool) error {
	if last && r.setsBack {
		r.trace("the clock is set back")
		r.w.clock -= clockSetBack
		r.w.sides[OneDrive].past, r.sync.lastSeen = nil, 0 // the numbers of before order nothing now
	}
	r.edits(Here)
	r.edits(OneDrive)
	noisy := !last
	if last {
		r.user.renameTwins()
	}
	r.sync.mode = syncdomain.SyncBidirectional
	if r.modes && noisy {
		r.sync.mode = []syncdomain.SyncMode{
			syncdomain.SyncBidirectional, syncdomain.SyncUploadOnly, syncdomain.SyncDownloadOnly,
		}[r.w.rnd.Intn(3)]
	}
	disk := r.w.sides[Here]
	disk.dark = map[string]bool{}
	if r.holes && noisy {
		for _, id := range slices.Sorted(maps.Keys(disk.things)) {
			if disk.things[id].folder && r.w.rnd.Intn(5) == 0 {
				disk.dark[id] = true
				r.trace("dark %q", disk.pathOf(id))
			}
		}
	}
	r.sync.confirm, r.sync.stale, r.sync.slips = last, r.stale && noisy, r.slips && (noisy || r.cuts)
	r.sync.refuses = func(*Step) bool { return r.refuses && noisy && r.w.rnd.Float64() < pRefuse }
	if r.forgets && noisy {
		r.refuseFolders()
	}
	r.sync.crash = func() bool {
		p := r.crash
		if r.cuts && r.w.sides[Here].aside() != "" {
			p = pCut
		}

		return noisy && r.w.rnd.Float64() < p
	}
	r.sync.between = func() {
		if noisy && r.w.rnd.Float64() < r.meddle {
			r.user.act(Side(r.w.rnd.Intn(int(sides))))
		}
	}
	if r.holds && noisy && len(disk.dark) == 0 && r.w.rnd.Intn(3) == 0 {
		if err := r.vanish(); err != nil {
			return err
		}
	}
	err := r.settle(noisy)
	r.user.seen(r.sameTrees(nil) == nil)
	if err == nil && last {
		err = r.sameTrees(nil)
	}

	return err
}

// vanish has the disk show nothing for a while, as a drive that is not there.
func (r *randomRun) vanish() error {
	r.sync.gone = true
	defer func() { r.sync.gone = false }()
	r.trace("the disk shows nothing")
	if err := r.sync.decide(); err != nil {
		return fmt.Errorf("vanished: %w", err)
	}
	if slices.ContainsFunc(r.sync.work.Ready(), func(s Step) bool { return s.Kind == Delete && s.Side == OneDrive }) {
		return errors.New("a vanished disk deletes")
	}

	return nil
}

// stuckError says what is left to do though nothing changes any more.
type stuckError struct{ left []Left }

func (e *stuckError) Error() string { return fmt.Sprintf("stuck: %+v", e.left) }

// unsettle has the store be lost, or a side forget what it had, in some histories.
func (r *randomRun) unsettle() {
	if r.losesStore && r.w.rnd.Float64() < pLoseStore {
		r.trace("the store is lost")
		r.storeLost = true
		r.user.unmatch()
		clear(r.user.itemOf)
		r.sync.loseStore()
	}
	if r.forgets {
		r.forget()
	}
}

func (r *randomRun) settle(noisy bool) error {
	looks := maxRounds
	if noisy && r.forgets {
		looks = forgetLooks // the folders that are refused are for the whole round
	}
	for range looks {
		if noisy {
			r.unsettle()
		}
		if err := r.sync.decide(); err != nil {
			return fmt.Errorf("decide: %w", err)
		}
		tried, err := r.sync.carryOut()
		if len(r.sync.breaches) > 0 {
			return fmt.Errorf("breach: %s", r.sync.breaches[0])
		}
		if err == nil && tried == 0 && (noisy || !r.sync.slipped) { // what moved while it was read is seen to change
			left := r.sync.work.Left()
			switch {
			case noisy:
				return nil
			case len(r.sync.decision.seen.Lacks()) > 0: // what else the engine looks again for by itself
				r.w.clock++
			case len(left) == 0:
				return nil
			default:
				return &stuckError{left: left}
			}
		}
	}
	if noisy {
		return nil // refusals and old listings can go on
	}

	return errors.New("never settles")
}

// sighting is what OneDrive has at a path, and what is at that path here, if that can
// be told.
type sighting struct {
	item, content string
	body          *body
}

// isOf says that b is what the item stood for, where that is known.
func (s sighting) isOf(b *body) bool { return s.body != nil && s.body == b }

// onOneDriveOf is what OneDrive has of each thing here and of all in it, by their paths
// in it.
func (r *randomRun) onOneDriveOf() map[string]map[string]sighting {
	here, there := r.w.sides[Here], r.w.sides[OneDrive]
	if !r.follows {
		return nil
	}
	bodies := map[string]*body{}
	for id, t := range here.things {
		if !t.broken {
			bodies[namekey.StoredPath(here.pathOf(id))] = t.body
		}
	}
	had := map[string]map[string]sighting{}
	for id := range here.things {
		had[id] = map[string]sighting{}
		at := namekey.StoredPath(here.pathOf(id))
		for item, twin := range there.things {
			stands := namekey.StoredPath(there.pathOf(item))
			if in, isIn := strings.CutPrefix(stands+"/", at+"/"); isIn {
				had[id][in] = sighting{item: item, content: twin.content, body: bodies[stands]}
			}
		}
	}

	return had
}

// passesFor says that b is what the item stood for, or a new folder or equal file that
// nothing tells from it: on a disk without birth times it can have the number of a deleted
// one.
func (r *randomRun) passesFor(b *body, was sighting) bool {
	if was.body == nil || b == nil || was.isOf(b) {
		return was.isOf(b)
	}

	return r.w.noBirthTimes && b.number == was.body.number && b.folder == was.body.folder && (b.folder || b.content == was.content)
}

// brokenLinksKeepTheirItems checks what OneDrive has of each link that leads nowhere
// here. That stays as it was, or its item is that of another place that shows the same
// folder, or the same link in it. Nothing tells which of two new places of a renamed
// folder is the folder's own, so the link's item can be taken for either, and the link
// can get the item of another place that showed what it led to. It then takes the place of
// no other: each thing with that identity still has the item it had, at one of its places.
func (r *randomRun) brokenLinksKeepTheirItems(had, has map[string]map[string]sighting) error {
	here := r.w.sides[Here]
	shows := map[string]*body{} // what is here now where each item stands
	for id, t := range here.things {
		shows[has[id][""].item] = t.body
	}
	stoodFor := map[string]*body{}
	for _, was := range had {
		stoodFor[was[""].item] = was[""].body
	}
	taken, links := map[*body]bool{}, map[string]bool{} // links are the items that broken ones had
	for id, t := range here.things {
		was, stood := had[id]
		if !t.broken || !stood {
			continue
		}
		links[was[""].item] = true
		at, went := has[id][""].item, shows[was[""].item]
		if at != was[""].item && (r.passesFor(went, was[""]) || went == t.body || was[""].isOf(stoodFor[at])) {
			taken[was[""].body] = true // and what is in the item is what the other place shows

			continue
		}
		stayed := func(was, is sighting) bool { return is.item == was.item && is.content == was.content }
		if !maps.EqualFunc(was, has[id], stayed) {
			return fmt.Errorf("the broken link %s is %+v on OneDrive, and was %+v", here.pathOf(id), has[id], was)
		}
	}

	return r.noneIsDisplaced(had, has, shows, taken, links)
}

// noneIsDisplaced fails when what the item of a broken link was taken for has lost its own.
// That can have stayed at its place, for another file with the content that it has. And what
// was at two places that are both gone can have the item of either.
func (r *randomRun) noneIsDisplaced(
	had, has map[string]map[string]sighting, shows map[string]*body, taken map[*body]bool, links map[string]bool,
) error {
	here := r.w.sides[Here]
	for id, t := range here.things {
		was := had[id][""]
		now := shows[was.item]
		stayed := now != nil && !now.folder && plain(now.content) == plain(was.content)
		item := has[id][""].item
		if taken[t.body] && was.body == t.body && !was.isOf(now) && !stayed && (item == "" || links[item]) {
			return fmt.Errorf("the item %s of %s is not there any more, and a broken link's took its place", was.item, here.pathOf(id))
		}
	}

	return nil
}

// waitsForLinks says that all that is left to do waits for a link that leads nowhere: what
// was in such a link can be taken for what is at a new place, which has to wait then.
func (r *randomRun) waitsForLinks(err error) bool {
	var stuck *stuckError
	if !errors.As(err, &stuck) {
		return false
	}
	broken := slices.ContainsFunc(slices.Collect(maps.Values(r.w.sides[Here].things)), func(t *thing) bool { return t.broken })

	return broken && !slices.ContainsFunc(stuck.left, func(l Left) bool { return l.Reason != NotSeen && l.Reason != Waits })
}

// mended has every link lead somewhere again, or go, after which the sides are alike.
func (r *randomRun) mended() error {
	r.user.mendLinks(r.w.sides[Here])
	want := r.w.sides[Here].tree()
	if err := r.settle(false); err != nil {
		return err
	}
	if got := r.w.sides[Here].tree(); !maps.Equal(want, got) {
		return fmt.Errorf("wrong tree once the links are mended: %v instead of %v", got, want)
	}

	return r.sameTrees(nil)
}

// oneDriveMoves has OneDrive move something to a free name, also into a link here that leads back and
// out of one. Neither side loses anything, and the sides are alike but for what waits here because
// OneDrive has it in a link, or because it is a link, which is relative and would lead elsewhere.
// What is in a link that leads to another folder is not moved: it is only what the link shows.
func (r *randomRun) oneDriveMoves() error {
	there := r.w.sides[OneDrive]
	folders, movable := []string{""}, []*thing{}
	for _, id := range slices.Sorted(maps.Keys(there.things)) {
		if !r.partsLink(id) && !r.isShown(id) {
			movable = append(movable, there.things[id])
		}
		if link := r.linkAround(id); there.things[id].folder && (link == nil || r.w.sides[Here].leadsBack(link.id)) {
			folders = append(folders, id)
		}
	}
	if len(movable) == 0 {
		return nil
	}
	t, folder := movable[r.w.rnd.Intn(len(movable))], folders[r.w.rnd.Intn(len(folders))]
	name := modelNames()[r.w.rnd.Intn(len(modelNames()))]
	if there.at(folder, name) != nil || there.isIn(folder, t.id) {
		return nil
	}
	r.user.moveTo(there, t, folder, name)
	there.remember()
	r.sync.stable = false // what a step moves here goes from the links that show it, which only the next look sees

	return r.losesNothing()
}

// partsLink says that a link here would lead to nothing, or to something it is not in any more, once
// OneDrive moves the item: it leads to that file, or back to a folder that stays. Then what is in it
// goes on OneDrive with the user's leave, as in the rounds before.
func (r *randomRun) partsLink(id string) bool {
	here, t := r.w.sides[Here], r.hereAt(id)
	if t == nil {
		return false
	}
	for link, l := range here.things {
		if l.leadsTo == t.id && !t.folder {
			return true
		}
		if !here.isIn(link, t.id) || !here.leadsBack(link) {
			continue
		}
		up := here.things[l.parent]
		for up.body != l.body {
			up = here.things[up.parent]
		}
		if !here.isIn(up.id, t.id) {
			return true
		}
	}

	return false
}

// losesNothing syncs, and fails when a side lost something, or differs in more than what waits.
func (r *randomRun) losesNothing() error {
	here, there := r.w.sides[Here], r.w.sides[OneDrive]
	had, files := map[string]string{}, map[string]bool{}
	for id, t := range there.things {
		if !r.isShown(id) {
			had[id] = t.content
		}
	}
	for _, t := range here.things {
		files[t.content] = true
	}
	stuck := &stuckError{}
	if err := r.settle(false); err != nil && !errors.As(err, &stuck) {
		return err
	}
	wait, err := r.waitingAtLinks(stuck)
	if err != nil {
		return err
	}
	for id, content := range had {
		if t := there.things[id]; t == nil || t.content != content {
			return fmt.Errorf("OneDrive lost %s with %q", id, content)
		}
	}
	for _, t := range here.things {
		delete(files, t.content)
	}
	if len(files) > 0 {
		return fmt.Errorf("lost here: %v", files)
	}

	return r.sameTreesBut(nil, wait)
}

// waitingAtLinks are the places of what waits, on each side, which has to be for a link.
func (r *randomRun) waitingAtLinks(stuck *stuckError) (wait [sides][]string, err error) {
	causes := r.sync.work.Causes()
	for _, l := range stuck.left {
		end := causes[l.ItemSide]
		id, _ := r.sync.idOf(end.Item, OneDrive)
		link := r.linkAround(id)
		if end.Reason == BehindLink { // or what is here is in one, or is one
			for up := r.hereAt(id); up != nil && link == nil; up = r.w.sides[Here].things[up.parent] {
				link = r.w.sides[Here].things[up.leadsTo]
			}
		}
		if link == nil || l.Side != Here || end.Reason != BehindLink && end.Reason != NotSeen {
			return wait, fmt.Errorf("something waits for no link after a move on OneDrive: %w", stuck)
		}
		for side := range wait {
			if id, known := r.sync.idOf(l.Item, Side(side)); known {
				wait[side] = append(wait[side], r.w.sides[side].pathOf(id))
			}
		}
	}

	return wait, nil
}

// linkAround is the first link here on the way to an item on OneDrive, or that is the item, if any.
func (r *randomRun) linkAround(id string) (link *thing) {
	for up := id; up != ""; up = r.w.sides[OneDrive].things[up].parent {
		if t := r.hereAt(up); t != nil && t.leadsTo != "" {
			link = t
		}
	}

	return link
}

// isShown reports whether the item on OneDrive is only what a link here shows of another folder.
func (r *randomRun) isShown(id string) bool {
	t := r.hereAt(id)

	return t != nil && t.seenBy
}

// hereAt is what is here of an item on OneDrive, as sync knows it.
func (r *randomRun) hereAt(id string) *thing {
	for _, x := range r.sync.decision.seen.rows {
		if x.Sides[OneDrive].Facts.ID == id {
			at, _ := r.sync.idOf(x.Key, Here)

			return r.w.sides[Here].things[at]
		}
	}

	return nil
}

// linksBackKeepWhatIsInThem checks what OneDrive has in each link here that leads back to a
// folder it is in, and to the one it led to before. No scan goes into it, so none of that is
// known to be gone, at any depth: it is in there as it was, or somewhere else. Or it went
// from a folder that is somewhere else.
func (r *randomRun) linksBackKeepWhatIsInThem(had, has map[string]map[string]sighting) error {
	here, there := r.w.sides[Here], r.w.sides[OneDrive]
	for id, t := range here.things {
		if !here.leadsBack(id) || had[id][""].body != t.body {
			continue
		}
		for in, was := range had[id] {
			if is := has[id][in]; is.item == was.item && is.content == was.content || is.item != was.item && there.things[was.item] != nil {
				continue
			}
			up := in
			for up != "" && there.things[had[id][up].item] == nil {
				up, _ = path.Split(strings.TrimSuffix(up, "/"))
			}
			if has[id][up].item == had[id][up].item {
				return fmt.Errorf("the link %s leads back, and %q in it is %+v on OneDrive, and was %+v", here.pathOf(id), in, has[id][in], was)
			}
		}
	}

	return nil
}

// sameTrees fails when the sides differ in anything but the links that lead nowhere here,
// what is in those that lead back to a folder they are in,
// and the items of before where OneDrive takes their name for such a link's, in another
// case too. Nothing new may be there.
func (r *randomRun) sameTrees(before map[string]bool) error {
	return r.sameTreesBut(before, [sides][]string{})
}

// sameTreesBut is sameTrees without what is at the places that wait.
func (r *randomRun) sameTreesBut(before map[string]bool, wait [sides][]string) error {
	here, there := r.w.sides[Here].tree(), r.w.sides[OneDrive].tree()
	for side, tree := range [sides]map[string]string{Here: here, OneDrive: there} {
		for _, at := range wait[side] {
			maps.DeleteFunc(tree, func(in, _ string) bool { return strings.HasPrefix(in+"/", namekey.StoredPath(at)+"/") })
		}
	}
	for id, t := range r.w.sides[Here].things {
		link := r.w.sides[Here].pathOf(id)
		if t.broken {
			delete(here, namekey.StoredPath(link))
		} else if !r.w.sides[Here].leadsBack(id) {
			continue
		}
		for item := range r.w.sides[OneDrive].things {
			at := r.w.sides[OneDrive].pathOf(item)
			isIt := before[item] && t.broken || !t.broken && (before == nil || before[item]) && namekey.OfPath(at) != namekey.OfPath(link)
			if isIt && namekey.OfPath(at).HasPrefix(namekey.OfPath(link)) {
				delete(there, namekey.StoredPath(at))
			}
		}
	}
	if !maps.Equal(here, there) {
		return fmt.Errorf("the sides differ: %v and %v", here, there)
	}

	return nil
}

func (r *randomRun) oneSideRound() error {
	there := r.w.sides[OneDrive]
	before, items := map[int]string{}, map[string]bool{}
	for id, t := range there.things {
		items[id] = true
		if _, linked := before[t.origin]; linked {
			id = "" // two names here of one file: either may be either item
		}
		before[t.origin] = id
	}
	s := r.w.sides[r.w.rnd.Intn(int(sides))]
	if r.follows {
		s = r.w.sides[Here]
	}
	stood := r.itemsHere()
	clear(r.user.anew)
	r.user.seen(true)
	had := r.onOneDriveOf()
	if r.follows {
		r.user.mendLinks(s)
	}
	r.edits(s.side)
	want := s.tree()
	r.sync.confirm, r.sync.slips = true, r.slips
	err := r.settle(false)
	if err != nil && !r.waitsForLinks(err) {
		return err
	}
	if got := s.tree(); !maps.Equal(want, got) {
		return fmt.Errorf("wrong tree: %v instead of %v", got, want)
	}
	if err != nil {
		return r.mended()
	}
	has := r.onOneDriveOf()
	if err := r.brokenLinksKeepTheirItems(had, has); err != nil {
		return err
	}
	if err := r.linksBackKeepWhatIsInThem(had, has); err != nil {
		return err
	}
	if err := r.sameTrees(items); err != nil {
		return err
	}
	if s.side == OneDrive || r.slips { // a new file where a missing one was is that file, saved
		return nil
	}

	return r.sameItems(stood, before)
}

// sameItems fails when something that is where and what it was, or was moved here, is
// another item on OneDrive now: stood is itemsHere before, and before the item of each
// origin, "" for one that may be either of two.
func (r *randomRun) sameItems(stood map[string]string, before map[int]string) error {
	for at, item := range r.itemsHere() {
		if was, stands := stood[at]; stands && was != item {
			return fmt.Errorf("another item: %s is %s", was, item)
		}
	}
	if r.follows {
		return nil // what a link shows has the origin of what is in the folder
	}
	for id, t := range r.w.sides[OneDrive].things {
		if was := before[t.origin]; was != "" && was != id && !r.user.linked[plain(t.content)] && !r.user.anew[t.origin] {
			return fmt.Errorf("another item: %s is %s", was, id)
		}
	}

	return nil
}

// itemsHere is OneDrive's item for everything here, by what each folder on the way
// to it is and is called: what is the same in all of that is the same item.
func (r *randomRun) itemsHere() map[string]string {
	here, there := r.w.sides[Here], r.w.sides[OneDrive]
	items := map[string]string{}
	for id := range there.things {
		items[namekey.StoredPath(there.pathOf(id))] = id
	}
	found := map[string]string{}
	for id := range here.things {
		at := ""
		for t := here.things[id]; t != nil; t = here.things[t.parent] {
			at = fmt.Sprintf("%s/%d-%d%s", t.name, t.number, t.born, at)
		}
		if item := items[namekey.StoredPath(here.pathOf(id))]; item != "" {
			found[at] = item
		}
	}

	return found
}

//nolint:gocyclo // every way an end can be wrong
func (r *randomRun) judge(end *ending) {
	if r.oneSide {
		return // compared with the exact tree
	}
	count := map[string]int{}
	for entry, content := range r.w.sides[Here].tree() {
		// A new store knows no temporary name, nor does sync what the user moved of a tree let go.
		if strings.Contains(entry, asidePrefix) && !r.storeLost && !r.letGo {
			end.bad = "a temporary name is left: " + entry
		}
		if content != "/" {
			count[content]++
		}
	}
	for content := range r.user.alive {
		if wanted := len(r.user.holders[content]); count[content] < min(wanted, 1) || !r.user.linked[content] && count[content] < wanted {
			end.bad = fmt.Sprintf("lost: %s is there %d times of %d", content, count[content], wanted)
		}
	}
	for content, n := range count {
		extra := n - len(r.user.holders[content])
		switch {
		case content == "" && (r.storeLost || r.crash > 0):
			end.unfilled = true
		case !r.user.alive[content]:
			end.bad = "made up: " + content
		case extra <= 0 || r.user.linked[content]:
		case r.whyBack(content) != "" || r.whyTwice(content) != "":
		case r.user.isRemoved(content):
			end.returned = append(end.returned, content)
		default:
			end.twice = append(end.twice, content)
		}
	}
}

// whyBack is what may have brought a content back that the user removed.
func (r *randomRun) whyBack(content string) string {
	for _, removal := range r.user.removals {
		if removal.content == content && removal.why != "" {
			return removal.why
		}
	}

	return ""
}

func (r *randomRun) whyTwice(content string) string {
	for _, t := range r.w.sides[OneDrive].things {
		if why := r.user.unknowable(t.origin); plain(t.content) == content && why != "" {
			return why
		}
	}

	return ""
}

const storeReadsOneIn = 16

// Validates: R-2.3.1, R-2.17.1, R-2.17.2, R-2.17.3, R-2.17.4, R-2.17.6, R-6.10.25
//
// Random histories: whatever happens, nothing the user made is lost, no
// temporary name stays, and the sides end alike.
// The store costs twenty times the rest, so it reads for one decision of
// storeReadsOneIn, for another one with each seed.
// ONEDRIVE_GO_DECIDE_MIX plays one mix alone.
func TestModel_RandomHistories(t *testing.T) {
	t.Parallel()

	only := os.Getenv("ONEDRIVE_GO_DECIDE_MIX")
	for _, seed := range syncfixture.DecideModelSeeds(t) {
		t.Run("seed="+strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()

			syncfixture.LogSeedReplayOnFailure(t, syncfixture.DecideModelSeedEnv, seed)
			for _, m := range mixes() {
				if only != "" && only != m.name {
					continue
				}
				r := newRandomRun(&m, int64(seed))
				r.sync.oneIn, r.sync.decided = storeReadsOneIn, int(seed%storeReadsOneIn)
				end := r.playSafely()
				assert.Empty(t, end.bad, m.name)
				assert.Empty(t, end.returned, "%s: removed, and there for no listed cause", m.name)
				assert.Empty(t, end.twice, "%s: there twice for no listed cause", m.name)
			}
		})
	}
}

// Validates: R-6.10.25
//
// The user deletes one of two equal files on OneDrive and swaps the two here.
// Sync, which goes by content, deletes the other and keeps the first in its
// place: one file is what the user wants, and nothing is lost.
func TestModel_OneOfTwoEqualFilesStandsForTheOther(t *testing.T) {
	t.Parallel()

	const seed = 74017823
	all := mixes()
	m := &all[slices.IndexFunc(all, func(m mix) bool { return m.name == "clock set back" })]
	assert.Empty(t, newRandomRun(m, seed).playSafely().bad)
}

// playSafely turns a panic into a bad ending, with the seed that made it.
func (r *randomRun) playSafely() (end *ending) {
	defer func() {
		if p := recover(); p != nil {
			end = &ending{bad: fmt.Sprint("panic: ", p)}
		}
	}()

	return r.play()
}
