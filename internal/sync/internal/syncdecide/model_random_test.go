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

	"github.com/stretchr/testify/require"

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
		{name: "one side, altered", oneSide: true, alters: true},
	}
}

func (m *mix) isCalm() bool {
	return m.crash+m.meddle == 0 && !m.modes && !m.holds && !m.holes && !m.stale && !m.refuses && !m.losesStore
}

// ending is what one random history came to.
type ending struct {
	bad string // what must never be
	// causes counts what is there for a listed cause.
	causes map[string]int
	// returned are contents the user removed that are there, twice those that
	// are there more than once.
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
	pRefuse      = 0.1
	pLoseStore   = 0.02
)

func newRandomRun(m *mix, seed int64) *randomRun {
	r := &randomRun{mix: *m, w: newFakeWorld(seed), rounds: randomRounds, trace: func(string, ...any) {}}
	r.w.noBirthTimes, r.w.noIdentity, r.w.reuses, r.w.alters = m.noBirthTimes, m.noIdentity, m.reuses, m.alters
	r.user, r.sync = newModelUser(r.w), newModelSync(r.w)
	r.user.links, r.sync.wide = m.links, true
	r.sync.destroyed = r.mayDestroy
	r.sync.onMove = func(s *fakeSide, t *thing) { noteAllIn(r.user.carried[s.side], s, t) }
	r.sync.onWrite = r.user.becomes
	r.sync.onLook = r.user.looked
	r.sync.onCut = func(step *runningStep) { r.user.cut[step.origin] = true }
	r.sync.stable = m.isCalm()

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
	end = &ending{rules: r.sync.rules, causes: map[string]int{}}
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
		for id, t := range disk.things {
			if disk.isDark(id) && r.user.moved[Here][t.origin] {
				r.user.unseen[t.origin] = true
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

			return fmt.Errorf("stuck: %+v", left)
		}
	}
	if noisy {
		return nil // refusals and old listings can go on
	}

	return errors.New("never settles")
}

func (r *randomRun) sameTrees() error {
	here, there := r.w.sides[Here].tree(), r.w.sides[OneDrive].tree()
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
	clear(r.user.anew)
	r.user.seen(true)
	r.edits(s.side)
	want := s.tree()
	r.sync.confirm = true
	if err := r.settle(false); err != nil {
		return err
	}
	if err := r.sameTrees(); err != nil {
		return err
	}
	if got := s.tree(); !maps.Equal(want, got) {
		return fmt.Errorf("wrong tree: %v instead of %v", got, want)
	}
	for id, t := range there.things {
		if was := before[t.origin]; s.side == Here && was != "" && was != id && !r.user.linked[plain(t.content)] && !r.user.anew[t.origin] {
			return fmt.Errorf("another item: %s is %s", was, id)
		}
	}

	return nil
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
		case r.whyBack(content) != "":
			end.causes[r.whyBack(content)]++
		case r.whyTwice(content) != "":
			end.causes["twice: "+r.whyTwice(content)]++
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

// Validates: R-2.17.1, R-2.17.2, R-2.17.3, R-2.17.4
//
// Random histories: whatever happens, nothing the user made is lost, no
// temporary name stays, and the sides end alike.
// ONEDRIVE_GO_DECIDE_SEEDS="from count" plays others, and ONEDRIVE_GO_DECIDE_MIX one mix.
func TestModel_RandomHistories(t *testing.T) {
	t.Parallel()

	from, count := int64(0), int64(300)
	if seeds := strings.Fields(os.Getenv("ONEDRIVE_GO_DECIDE_SEEDS")); len(seeds) == 2 {
		var err error
		from, err = strconv.ParseInt(seeds[0], 10, 64)
		require.NoError(t, err)
		count, err = strconv.ParseInt(seeds[1], 10, 64)
		require.NoError(t, err)
	}
	for _, m := range mixes() {
		if only := os.Getenv("ONEDRIVE_GO_DECIDE_MIX"); only != "" && only != m.name {
			continue
		}
		t.Run(m.name, func(t *testing.T) {
			t.Parallel()

			var bad, returned, twice []string
			causes := map[string]int{}
			for seed := from; seed < from+count; seed++ {
				end := newRandomRun(&m, seed).playSafely()
				for cause, n := range end.causes {
					causes[cause] += n
				}
				if end.bad != "" {
					bad = append(bad, fmt.Sprintf("%d: %s", seed, end.bad))
				}
				if len(end.returned) > 0 {
					returned = append(returned, fmt.Sprint(seed, end.returned))
				}
				if len(end.twice) > 0 {
					twice = append(twice, fmt.Sprint(seed, end.twice))
				}
			}
			t.Logf("%d histories: %v, %d returned %.300v, %d twice %.300v", count, causes, len(returned), returned, len(twice), twice)
			require.Empty(t, bad)
			require.Empty(t, returned, "removed, and there for no listed cause")
			require.Empty(t, twice, "there twice for no listed cause")
		})
	}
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
