package syncdecide

import (
	"errors"
	"fmt"
	"maps"
	"os"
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
	links, reuses, noBirthTimes, noIdentity bool
	// follows has links to folders made here, which sync follows. Only the user
	// here changes anything then: what each such history ends as is known, while two
	// names of one file that OneDrive changes apart have no end.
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
	}
}

func (m *mix) isCalm() bool {
	return m.crash+m.meddle == 0 && !m.modes && !m.holds && !m.holes && !m.stale && !m.refuses && !m.losesStore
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
	trace     func(string, ...any)
}

const (
	randomRounds = 3
	randomEdits  = 4
	followRounds = 6
	nestRounds   = 8
	pRefuse      = 0.1
	pLoseStore   = 0.02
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
	r.user.links, r.user.follows, r.user.nests, r.sync.wide = m.links, m.follows, m.nests, true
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
	r.sync.confirm, r.sync.stale = last, r.stale && noisy
	r.sync.refuses = func(*Step) bool { return r.refuses && noisy && r.w.rnd.Float64() < pRefuse }
	r.sync.crash = func() bool { return noisy && r.w.rnd.Float64() < r.crash }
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
	r.user.seen(r.sameTrees() == nil)
	if err == nil && last {
		err = r.sameTrees()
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

func (r *randomRun) settle(noisy bool) error {
	for range maxRounds {
		if noisy && r.losesStore && r.w.rnd.Float64() < pLoseStore {
			r.trace("the store is lost")
			r.storeLost = true
			r.user.loseStore()
			clear(r.user.itemOf)
			r.sync.loseStore()
		}
		if err := r.sync.decide(); err != nil {
			return fmt.Errorf("decide: %w", err)
		}
		tried, err := r.sync.carryOut()
		if len(r.sync.breaches) > 0 {
			return fmt.Errorf("breach: %s", r.sync.breaches[0])
		}
		if err == nil && tried == 0 {
			left := r.sync.work.Left()
			if noisy || len(left) == 0 {
				return nil
			}
			if slices.ContainsFunc(left, func(l Left) bool { return r.sync.work.Item(l.Item).Sides[OneDrive].Missed != 0 }) {
				r.w.clock++ // the engine looks again once OneDrive must show what sync wrote

				continue
			}

			return fmt.Errorf("stuck: %+v", left)
		}
	}
	if noisy {
		return nil // refusals and old listings can go on
	}

	return errors.New("never settles")
}

// onOneDriveOf is the item and the content that OneDrive has of each folder here and
// of all in it, by their paths in the folder.
func (r *randomRun) onOneDriveOf() map[string]map[string]string {
	here, there := r.w.sides[Here], r.w.sides[OneDrive]
	if !r.follows {
		return nil
	}
	had := map[string]map[string]string{}
	for id, t := range here.things {
		if !t.folder {
			continue
		}
		had[id] = map[string]string{}
		at := namekey.StoredPath(here.pathOf(id))
		for item, twin := range there.things {
			if in, isIn := strings.CutPrefix(namekey.StoredPath(there.pathOf(item))+"/", at+"/"); isIn {
				had[id][in] = item + " " + twin.content
			}
		}
	}

	return had
}

// brokenLinksKeepTheirItems fails when OneDrive has another item or content of a link
// that leads nowhere here than it had before. The one exception is a link whose item went
// to a new place that shows the folder too, which is never the folder's own.
func (r *randomRun) brokenLinksKeepTheirItems(had map[string]map[string]string) error {
	here, has := r.w.sides[Here], r.onOneDriveOf()
	shows := map[string]bool{}
	for id, t := range here.things {
		if t.folder && !t.broken && (t.leadsTo != "" || t.seenBy) {
			shows[has[id][""]] = true
		}
	}
	for id, t := range here.things {
		if t.broken && !maps.Equal(had[id], has[id]) && !shows[had[id][""]] {
			return fmt.Errorf("the broken link %s is %v on OneDrive, and was %v", here.pathOf(id), has[id], had[id])
		}
	}

	return nil
}

// sameTrees fails when the sides differ in anything but what OneDrive has of a link
// that leads nowhere here.
func (r *randomRun) sameTrees() error {
	here, there := r.w.sides[Here].tree(), r.w.sides[OneDrive].tree()
	for id, t := range r.w.sides[Here].things {
		if !t.broken {
			continue
		}
		link := namekey.StoredPath(r.w.sides[Here].pathOf(id))
		for _, tree := range []map[string]string{here, there} {
			maps.DeleteFunc(tree, func(p, _ string) bool { return strings.HasPrefix(p+"/", link+"/") })
		}
	}
	if !maps.Equal(here, there) {
		return fmt.Errorf("the sides differ: %v and %v", here, there)
	}

	return nil
}

func (r *randomRun) oneSideRound() error {
	there := r.w.sides[OneDrive]
	before := map[int]string{}
	for id, t := range there.things {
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
	r.sync.confirm = true
	if err := r.settle(false); err != nil {
		return err
	}
	if got := s.tree(); !maps.Equal(want, got) {
		return fmt.Errorf("wrong tree: %v instead of %v", got, want)
	}
	if err := r.brokenLinksKeepTheirItems(had); err != nil {
		return err
	}
	if err := r.sameTrees(); err != nil {
		return err
	}
	if s.side == OneDrive {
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
		if strings.Contains(entry, asidePrefix) && !r.storeLost { // a new store knows no temporary name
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
