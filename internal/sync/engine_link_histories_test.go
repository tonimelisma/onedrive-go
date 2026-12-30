package sync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	slashpath "path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

const (
	linkHistoryRounds = 5
	linkHistoryEdits  = 3
	// linkHistoryQuiet is how many syncs without a change may pass until both sides are alike.
	linkHistoryQuiet = 8
	// linkHistoryWait is the time between two syncs.
	linkHistoryWait = time.Hour
	// pMeddle is how often something changes here just before a delete on OneDrive.
	pMeddle = 0.5
	// pNoDeletes is how often OneDrive answers no delete during a sync.
	pNoDeletes = 0.3
	// pTouch is how often the scan of a sync has a file to hash, where OneDrive moves things, and
	// pAtHash how often that one is saved anew or deleted just then.
	pTouch, pAtHash = 0.6, 0.8
	// pLeadBack is how often a link is moved into the folder it leads to between two syncs, and
	// pTakeOut how often OneDrive moves something out of a link that leads back, where it does so.
	pLeadBack, pTakeOut = 0.4, 0.6
)

// conflictName is what the name of a conflict copy has more than the name before.
var conflictName = regexp.MustCompile(`\.conflict-\d{8}-\d{6}`)

// shownFolder is a folder that a link leads to, and the paths in it.
type shownFolder struct {
	is  synctree.FileIdentity
	has map[string]bool
}

// linkHistory is a random history of a synced drive whose followed links lead into the
// sync folder and out of it. Things change between two syncs, and between the look of a
// sync and its deletes on OneDrive, which OneDrive does not answer in some syncs.
type linkHistory struct {
	t      *testing.T
	rnd    *rand.Rand
	remote *moveScenarioRemote
	eng    *testEngine
	clock  *syncfixture.ManualClock
	// root is the sync folder, outside what links lead to beside it, and trash what was
	// taken away and may come back.
	root, outside, trash string
	made                 int
	// away are the folders of outside that are not there, as when a disk is not mounted.
	away map[string]string
	gone []removed
	// looked is what the running sync could know to stand here when it began, by path.
	looked map[string]synctree.FileIdentity
	// shows is what each link showed at the last look that found it leading to a folder it is
	// not in, by linksTo: a link that another link shows too can lead back in one place only.
	shows map[string]shownFolder
	// led are the folders that each link was seen to lead to when a sync began, by path.
	led map[string][]synctree.FileIdentity
	// takesOut says that OneDrive moves things out of links that lead back (takeOut), and
	// takenOut are the places it got there.
	takesOut bool
	takenOut []string
	// unshown are the items, by ID, that OneDrive took out of a link that led back, until they came
	// here, or sync moved them after what is here: as long as the link leads there, nothing the
	// user did can have deleted one.
	unshown map[string]leadingBack
	// atHash runs once when the next scan is about to hash the file touched. It is chosen before,
	// since how many files a scan hashes is no matter of the seed.
	atHash  func()
	touched string
	// steps are where the items to delete on OneDrive would be here, by their IDs, and
	// users the contents that the user has here.
	steps  map[string]string
	users  map[string]bool
	meddle bool
	// noDeletes says that OneDrive answers no delete now.
	noDeletes bool
	log       []string
	wrong     []string
}

type removed struct{ from, to string }

// leadingBack is a link in the sync folder that led back, the folder it leads to, and where
// OneDrive put an item that it had in there.
type leadingBack struct{ link, folder, put string }

func newLinkHistory(t *testing.T, seed uint64) *linkHistory {
	t.Helper()

	h := &linkHistory{
		t: t, rnd: rand.New(rand.NewPCG(seed, 1)), //nolint:gosec // a seeded history
		remote:  newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)),
		outside: t.TempDir(), trash: t.TempDir(), away: map[string]string{}, steps: map[string]string{},
		led:   map[string][]synctree.FileIdentity{},
		shows: map[string]shownFolder{}, unshown: map[string]leadingBack{},
	}
	client := h.remote.client(t)
	getItem, deleteItem := client.GetItemFn, client.DeleteItemIfMatchFn
	client.GetItemFn = func(ctx context.Context, drive driveid.ID, item string) (*graph.Item, error) {
		answer, err := getItem(ctx, drive, item)
		if h.meddle && h.rnd.Float64() < pMeddle {
			h.showTakenOut()
			h.edit("meanwhile: ")
			h.users = h.contentsHere()
		}

		return answer, err
	}
	client.DeleteItemIfMatchFn = func(ctx context.Context, drive driveid.ID, item, eTag string) error {
		h.judgeDelete(item)
		if h.noDeletes {
			h.notef("OneDrive does not answer")

			return &graph.GraphError{StatusCode: 503, Err: graph.ErrServerError}
		}

		return deleteItem(ctx, drive, item, eTag)
	}
	h.eng, h.root = newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{FollowSymlinks: true}
		in.CheckWorkers = 1
		in.hooks.observe.HashFile = func(ctx context.Context, path string, hash func(context.Context) (string, error)) (string, error) {
			if is, err := filepath.EvalSymlinks(path); err == nil && h.atHash != nil && is == h.touched {
				h.atHash()
				h.atHash = nil
				h.users = h.contentsHere()
			}

			return hash(ctx)
		}
	})
	h.eng.hooks.dispatchOrder, h.eng.hooks.serializeWorkers = dispatchOrderShuffle(seed), true
	h.clock = syncfixture.NewManualClock(time.Now())
	h.eng.hooks.clock = h.clock
	h.eng.hooks.recordFrontier = func(work *syncexec.StepWork) { h.steps[work.ItemID()] = work.Path }
	h.eng.hooks.oneShotPassLimit = 1 // so that each has the look of its beginning
	for _, folder := range []string{"a", "b/in", "b/in/tn", "c/in/un/tn"} {
		require.NoError(t, os.MkdirAll(filepath.Join(h.root, folder), 0o700))
		h.put(filepath.Join(h.root, folder))
	}
	for _, folder := range []string{"x/in", "x/in/tn", "y"} {
		require.NoError(t, os.MkdirAll(filepath.Join(h.outside, folder), 0o700))
		h.put(filepath.Join(h.outside, folder))
	}
	require.NoError(t, os.Symlink(filepath.Join(h.outside, "x"), filepath.Join(h.root, "l")))
	require.NoError(t, os.Symlink(filepath.Join(h.root, "b"), filepath.Join(h.root, "a", "m")))

	return h
}

func (h *linkHistory) notef(format string, args ...any) {
	line := fmt.Sprintf(format, args...)
	h.log = append(h.log, strings.NewReplacer(h.root, "ROOT", h.outside, "OUT", h.trash, "TRASH").Replace(line))
}

func (h *linkHistory) put(folder string) {
	h.made++
	name := "f" + strconv.Itoa(h.made)
	h.must(os.WriteFile(filepath.Join(folder, name), []byte("content "+name), 0o600))
}

func (h *linkHistory) must(err error) {
	if err != nil {
		h.wrong = append(h.wrong, "the history itself failed: "+err.Error())
	}
}

// found are the real things in the sync folder and beside it, a link as itself.
type found struct{ folders, files, links []string }

func (h *linkHistory) find() (f found) {
	for _, top := range []string{h.root, h.outside} {
		h.must(filepath.WalkDir(top, func(p string, d fs.DirEntry, err error) error {
			switch {
			case err != nil:
				return err
			case p == h.outside:
			case d.IsDir():
				f.folders = append(f.folders, p)
			case d.Type()&fs.ModeSymlink != 0:
				f.links = append(f.links, p)
			default:
				f.files = append(f.files, p)
			}

			return nil
		}))
	}

	return f
}

// pick is one of from, empty when there is none.
func (h *linkHistory) pick(from []string) string {
	if len(from) == 0 {
		return ""
	}

	return from[h.rnd.IntN(len(from))]
}

// take puts what is at p into the trash, or deletes it, so that a new file or folder can
// get its file number.
func (h *linkHistory) take(p string) {
	if h.rnd.IntN(2) == 0 {
		h.must(os.RemoveAll(p))

		return
	}
	h.made++
	to := filepath.Join(h.trash, strconv.Itoa(h.made))
	h.must(os.Rename(p, to))
	h.gone = append(h.gone, removed{from: p, to: to})
}

// edit changes one thing here, or nothing where the change it picks cannot be made.
func (h *linkHistory) edit(when string) {
	edits := []func(when string, f *found){
		h.putFile, h.putFile, h.remove, h.remove, h.remove, h.bringBack, h.bringBack,
		h.move, h.link, h.unmountOrMount, h.unmountOrMount, h.replace, h.replaceByInner,
	}
	f := h.find()
	edits[h.rnd.IntN(len(edits))](when, &f)
}

// movable is all that is no folder which a link leads to from the start.
func (h *linkHistory) movable(f *found) []string {
	return slices.DeleteFunc(slices.Concat(f.files, f.folders, f.links), func(p string) bool {
		return p == h.root || filepath.Dir(p) == h.outside
	})
}

// newPath is a path in some folder that nothing has, or empty.
func (h *linkHistory) newPath(f *found) string {
	p := filepath.Join(h.pick(f.folders), string(rune('p'+h.rnd.IntN(6)))+"n")
	if _, err := os.Lstat(p); err == nil {
		return ""
	}

	return p
}

func (h *linkHistory) putFile(when string, f *found) {
	folder := h.pick(f.folders)
	h.notef("%sput a file in %s", when, folder)
	h.put(folder)
}

func (h *linkHistory) remove(when string, f *found) {
	if at := h.pick(h.movable(f)); at != "" {
		h.notef("%srm %s", when, at)
		h.take(at)
	}
}

func (h *linkHistory) bringBack(when string, _ *found) {
	if len(h.gone) == 0 {
		return
	}
	back := h.gone[len(h.gone)-1]
	h.gone = h.gone[:len(h.gone)-1]
	if _, err := os.Lstat(back.from); err == nil || !isFolderAt(filepath.Dir(back.from)) {
		return
	}
	h.notef("%sbring back %s", when, back.from)
	h.must(os.Rename(back.to, back.from))
}

func (h *linkHistory) move(when string, f *found) {
	at, to := h.pick(h.movable(f)), h.newPath(f)
	if at == "" || to == "" || strings.HasPrefix(to+"/", at+"/") {
		return
	}
	h.notef("%smv %s %s", when, at, to)
	h.must(os.Rename(at, to))
}

// link makes a link, or has one that is there lead elsewhere.
func (h *linkHistory) link(when string, f *found) {
	target, at := h.pick(f.folders), h.newPath(f)
	if had := h.pick(f.links); had != "" && h.rnd.IntN(2) == 0 {
		at = had
		h.must(os.Remove(at))
	}
	if at == "" {
		return
	}
	h.notef("%sln -s %s %s", when, target, at)
	h.must(os.Symlink(target, at))
}

// replace puts another file, or a folder, in a file's place.
func (h *linkHistory) replace(when string, f *found) {
	at := h.pick(f.files)
	if at == "" {
		return
	}
	h.notef("%sreplace %s", when, at)
	h.take(at)
	if h.rnd.IntN(2) == 0 {
		h.must(os.Mkdir(at, 0o700))

		return
	}
	h.made++
	h.must(os.WriteFile(at, []byte("anew "+strconv.Itoa(h.made)), 0o600))
}

// replaceByInner puts a folder in the place of one that is two or more above it, with an
// entry that has the name of the one between them: a folder, or a link.
func (h *linkHistory) replaceByInner(when string, f *found) {
	folder := h.pick(slices.DeleteFunc(h.movable(f), func(p string) bool { return !isFolderAt(p) }))
	inner := h.pick(slices.DeleteFunc(slices.Clone(f.folders), func(p string) bool {
		return folder == "" || !strings.HasPrefix(filepath.Dir(p), folder+"/")
	}))
	if inner == "" {
		return
	}
	from := strings.TrimPrefix(inner, folder+"/")
	name, _, _ := strings.Cut(from, "/")
	if at := filepath.Join(inner, name); isNothingAt(at) {
		if h.rnd.IntN(2) == 0 {
			h.notef("%smkdir %s", when, at)
			h.must(os.Mkdir(at, 0o700))
		} else {
			target := h.pick(f.folders)
			h.notef("%sln -s %s %s", when, target, at)
			h.must(os.Symlink(target, at))
		}
	}
	h.made++
	old := filepath.Join(h.trash, strconv.Itoa(h.made))
	h.notef("%sput %s in the place of %s", when, inner, folder)
	h.must(os.Rename(folder, old))
	h.must(os.Rename(filepath.Join(old, from), folder))
}

func isNothingAt(p string) bool {
	_, err := os.Lstat(p)

	return errors.Is(err, fs.ErrNotExist)
}

func isFolderAt(p string) bool {
	info, err := os.Lstat(p)

	return err == nil && info.IsDir()
}

// unmountOrMount takes a folder beside the sync folder away, with an empty one in its
// place or none, or has it back.
func (h *linkHistory) unmountOrMount(when string, _ *found) {
	disk := filepath.Join(h.outside, []string{"x", "y"}[h.rnd.IntN(2)])
	if was, isAway := h.away[disk]; isAway {
		h.mount(when, disk, was)

		return
	}
	h.made++
	h.away[disk] = filepath.Join(h.trash, strconv.Itoa(h.made))
	h.notef("%s%s goes away", when, disk)
	h.must(os.Rename(disk, h.away[disk]))
	if h.rnd.IntN(2) == 0 {
		h.notef("%s an empty folder is in its place", when)
		h.must(os.Mkdir(disk, 0o700))
	}
}

func (h *linkHistory) mount(when, disk, was string) {
	if left, err := os.ReadDir(disk); err == nil && len(left) > 0 {
		h.take(disk)
	} else if err == nil {
		h.must(os.Remove(disk))
	}
	h.notef("%s%s is back", when, disk)
	h.must(os.Rename(was, disk))
	delete(h.away, disk)
}

// seen is what a scan can see here, by path: each folder and file as what it is, through
// links that lead somewhere. It is written without the client's own walk.
func (h *linkHistory) seen() (all map[string]synctree.FileIdentity, contents map[string]string) {
	all, contents = map[string]synctree.FileIdentity{}, map[string]string{}
	var into func(at, rel string, in []string)
	into = func(at, rel string, in []string) {
		entries, err := os.ReadDir(at)
		h.must(err)
		for _, entry := range entries {
			p, sub := filepath.Join(at, entry.Name()), slashpath.Join(rel, entry.Name())
			info, err := os.Stat(p)
			if err != nil {
				continue // a link that leads nowhere
			}
			all[sub], _ = synctree.IdentityFromFileInfo(info)
			if !info.IsDir() {
				data, readErr := os.ReadFile(p) //nolint:gosec // the test's own folders
				h.must(readErr)
				contents[sub] = string(data)

				continue
			}
			contents[sub] = syncfixture.ModelFolderSentinel
			resolved, err := filepath.EvalSymlinks(p)
			h.must(err)
			if !slices.Contains(in, resolved) {
				into(p, sub, append(slices.Clone(in), resolved))
			}
		}
	}
	resolved, err := filepath.EvalSymlinks(h.root)
	h.must(err)
	into(h.root, "", []string{resolved})

	return all, contents
}

// look notes what a sync that starts now can see here. Behind a link that leads nowhere it
// sees nothing, and what an earlier one saw there is still the last that is known.
func (h *linkHistory) look() {
	links := h.find().links
	maps.DeleteFunc(h.unshown, func(_ string, was leadingBack) bool {
		leadsTo, err := filepath.EvalSymlinks(filepath.Join(h.root, was.link))

		return err != nil || leadsTo != was.folder || !h.leadsBack(was.link) || slices.ContainsFunc(links, func(p string) bool {
			// Another link shows a folder that was in the first, and what is not in there any more.
			shows, err := filepath.EvalSymlinks(p)

			return err == nil && p != filepath.Join(h.root, was.link) && strings.HasPrefix(shows+"/", was.folder+"/")
		})
	})
	before := h.looked
	h.looked, _ = h.seen()
	for p, is := range h.looked {
		h.led[p] = append(h.led[p], is)
		itself, err := os.Lstat(filepath.Join(h.root, p))
		h.must(err)
		if itself.Mode()&fs.ModeSymlink == 0 || h.leadsBack(p) {
			continue
		}
		folder := shownFolder{is: is, has: map[string]bool{}}
		for in := range h.looked {
			if rest, isIn := strings.CutPrefix(in, p+"/"); isIn {
				folder.has[rest] = true
			}
		}
		h.shows[h.linksTo(p)] = folder
	}
	for p, was := range before {
		for at := p; at != "."; at = slashpath.Dir(at) {
			full := filepath.Join(h.root, at)
			if _, err := os.Lstat(full); err != nil {
				continue
			}
			if _, err := os.Stat(full); err != nil {
				h.looked[p] = was
			}
		}
	}
}

// judgeDelete says what is wrong with deleting the item on OneDrive now: something came to
// where it would be here, or that cannot be known, since a link on the way leads nowhere or
// where no sync has seen it lead. A link that leads again to the folder an earlier sync
// went through is no stranger: what is not in there is gone.
func (h *linkHistory) judgeDelete(item string) {
	at := h.steps[item]
	h.remote.mu.Lock()
	there := h.remote.pathOf(item)
	isFile := !h.remote.items[item].IsFolder
	h.notef("delete %s on OneDrive, here %s", there, at)
	// The folder it is in may still have the place there that it had here.
	other, isHeld := h.remote.itemAt(at)
	beside, isBeside := h.remote.itemAt(slashpath.Join(slashpath.Dir(there), slashpath.Base(at)))
	h.remote.mu.Unlock()
	if isHeld && other.ID != item || isBeside && beside.ID != item {
		return // another item has the place, so whatever stands there keeps its copy
	}
	why := h.whyNotGone(at, isFile)
	// Known here under another path, the folder that it is in was found there, without it.
	if was, is := h.unshown[item]; is && there == was.put && (at == there || strings.HasPrefix(at, was.link+"/")) {
		why = "it was in " + was.link + ", which leads back, and never came here from there"
	}
	if why != "" {
		h.notef("WRONG: %s", why)
		h.wrong = append(h.wrong, "deleted "+at+" on OneDrive: "+why)
	}
}

// whyNotGone goes down to a path by the rules of a scan, and is empty when what stood
// there is surely gone. A folder is no sign of a file.
func (h *linkHistory) whyNotGone(at string, isFile bool) string {
	resolved, err := filepath.EvalSymlinks(h.root)
	h.must(err)
	in, p, down := []string{resolved}, h.root, ""
	names := strings.Split(at, "/")
	for i, name := range names {
		p, down = filepath.Join(p, name), slashpath.Join(down, name)
		itself, err := os.Lstat(p)
		if err != nil {
			return ""
		}
		isLink := itself.Mode()&fs.ModeSymlink != 0
		info, err := os.Stat(p)
		if err != nil {
			return "the link " + down + " leads nowhere"
		}
		is, _ := synctree.IdentityFromFileInfo(info)
		was, stood := h.looked[down]
		if !stood { // sync gave it a conflict copy's name since
			was, stood = h.looked[conflictName.ReplaceAllString(down, "")]
		}
		isAsLooked := stood && synctree.SameIdentity(is, was)
		if i == len(names)-1 {
			if isAsLooked || isFile && info.IsDir() {
				return ""
			}

			return "something came there since the look"
		}
		if isLink && !h.hasLedTo(down, is) {
			return "the link " + down + " leads elsewhere now"
		}
		if !info.IsDir() {
			return ""
		}
		if resolved, err = filepath.EvalSymlinks(p); err != nil || slices.Contains(in, resolved) {
			h.must(err)

			return h.whyUntoldIn(down, slashpath.Join(names[i+1:]...), is)
		}
		in = append(in, resolved)
	}

	return ""
}

// whyUntoldIn says of a folder that leads back, where no scan goes, whether the last look into
// it saw the path in it: then that is not known to be gone.
func (h *linkHistory) whyUntoldIn(link, in string, folder synctree.FileIdentity) string {
	shown := h.shows[h.linksTo(link)]
	if !shown.has[in] || !synctree.SameIdentity(shown.is, folder) {
		return ""
	}

	return "the link " + link + " leads back to the folder that it showed"
}

// hasLedTo reports whether a sync that began saw the link lead to this folder, also before
// the link got a conflict copy's name.
func (h *linkHistory) hasLedTo(link string, folder synctree.FileIdentity) bool {
	led := slices.Concat(h.led[link], h.led[conflictName.ReplaceAllString(link, "")])

	return slices.ContainsFunc(led, func(is synctree.FileIdentity) bool { return synctree.SameIdentity(is, folder) })
}

// contentsHere are the contents of all files the user has here.
func (h *linkHistory) contentsHere() map[string]bool {
	all := map[string]bool{}
	for _, p := range h.find().files {
		data, err := os.ReadFile(p) //nolint:gosec // the test's own folders
		h.must(err)
		all[string(data)] = true
	}

	return all
}

// sync syncs once, and reports whether all it left are changes here that would go through a
// link: those wait for the user, and status says so.
func (h *linkHistory) sync(meddle bool) (waitsAtLinks bool) {
	h.look()
	h.users = h.contentsHere()
	h.meddle = meddle
	h.clock.Advance(linkHistoryWait) // a step that failed is due again
	h.notef("sync")
	clear(h.steps)
	report, err := h.eng.RunOnce(h.t.Context(), syncdomain.SyncBidirectional, RunOptions{ConfirmDeletes: true})
	h.meddle, h.atHash = false, nil
	h.must(err)
	h.showTakenOut()
	is := h.contentsHere()
	for content := range h.users {
		if !is[content] {
			h.wrong = append(h.wrong, "the sync took "+content+" away here")
		}
	}

	if report == nil {
		return false
	}

	return report.Failed > 0 && len(report.Errors) == report.Failed &&
		!slices.ContainsFunc(report.Errors, func(err error) bool { return !errors.Is(err, syncexec.ErrBehindLink) })
}

// leadBack moves a link into the folder of the sync folder that it leads to.
func (h *linkHistory) leadBack() {
	f := h.find()
	link := h.pick(f.links)
	folder, err := filepath.EvalSymlinks(link)
	to := filepath.Join(folder, "back"+strconv.Itoa(h.made))
	if err != nil || !slices.Contains(f.folders, folder) || !strings.HasPrefix(folder, h.root+"/") || !isNothingAt(to) {
		return
	}
	h.made++
	h.notef("mv %s %s", link, to)
	h.must(os.Rename(link, to))
}

// takeOut moves something on OneDrive that it has in a link that leads back here to a place
// that the link has nothing to do with.
func (h *linkHistory) takeOut() {
	there := h.remote.tree()
	kept := h.withoutUntold(maps.Clone(there))
	var untold []string
	for _, at := range slices.Sorted(maps.Keys(there)) {
		if _, isTold := kept[at]; !isTold {
			untold = append(untold, at)
		}
	}
	if len(untold) == 0 {
		return
	}
	at, to := h.pick(untold), "out"+strconv.Itoa(len(h.takenOut))
	h.notef("on OneDrive: mv %s %s", at, to)
	link := h.linkBackAround(at)
	folder, err := filepath.EvalSymlinks(filepath.Join(h.root, link))
	h.must(err)
	h.remote.moveAt(h.t, at, to)
	h.takenOut = append(h.takenOut, to)
	h.remote.mu.Lock()
	defer h.remote.mu.Unlock()
	for id := range h.remote.items {
		if p := h.remote.pathOf(id); p == to || strings.HasPrefix(p, to+"/") {
			h.unshown[id] = leadingBack{link: link, folder: folder, put: p}
		}
	}
}

// showTakenOut ends unshown for what is here now where OneDrive has it.
func (h *linkHistory) showTakenOut() {
	here, _ := h.seen()
	h.remote.mu.Lock()
	defer h.remote.mu.Unlock()
	maps.DeleteFunc(h.unshown, func(id string, _ leadingBack) bool {
		if h.remote.items[id] == nil {
			return true
		}
		_, isHere := here[h.remote.pathOf(id)]

		return isHere
	})
}

// touch has the next scan hash a file whose content is as it was. While it does, the file may be
// saved anew, as editors do, or deleted.
func (h *linkHistory) touch() {
	f := h.find()
	at, does := h.pick(f.files), h.rnd.Float64()
	if at == "" {
		return
	}
	info, err := os.Stat(at)
	h.must(err)
	h.notef("touch %s", at)
	h.must(os.Chtimes(at, info.ModTime(), info.ModTime()))
	h.made++
	saved, content := filepath.Join(h.trash, strconv.Itoa(h.made)), "saved "+strconv.Itoa(h.made)
	h.touched, err = filepath.EvalSymlinks(at)
	h.must(err)
	h.atHash = func() {
		switch {
		case does < pAtHash/2:
			h.notef("rm %s when it is hashed", at)
			h.must(os.Remove(at))
		case does < pAtHash:
			h.notef("save %s when it is hashed", at)
			h.must(os.WriteFile(saved, []byte(content), 0o600))
			h.must(os.Rename(saved, at))
		}
	}
}

// settle has every disk back and every link lead somewhere, and syncs until both sides
// are alike.
func (h *linkHistory) settle() {
	for _, disk := range slices.Sorted(maps.Keys(h.away)) {
		h.mount("", disk, h.away[disk])
	}
	for _, link := range h.find().links {
		if _, err := os.Stat(link); err != nil {
			h.notef("rm the broken %s", link)
			h.must(os.Remove(link))
		}
	}
	var here, there map[string]string
	for range linkHistoryQuiet {
		left := h.sync(false)
		_, here = h.seen()
		there = h.withoutUntold(h.remote.tree())
		if maps.Equal(here, there) || left && h.isAllToldOf(here, there) {
			return
		}
	}
	h.wrong = append(h.wrong, fmt.Sprintf("the sides differ: here %v, on OneDrive %v", here, there))
}

// isAllToldOf reports whether sync says that a link is why each content that is only here is not
// on OneDrive, and why something that OneDrive took out of a link, or that is in it, is not here where
// OneDrive has it.
func (h *linkHistory) isAllToldOf(here, there map[string]string) bool {
	rows, err := h.eng.store.ListRetryWork(h.t.Context())
	h.must(err)
	waits := func(at string) bool {
		return slices.ContainsFunc(rows, func(row syncstore.RetryWorkRow) bool {
			return row.ConditionType == syncdomain.IssueLocalBehindLink && (at == row.Path || strings.HasPrefix(at, row.Path+"/"))
		})
	}
	has := map[string]bool{syncfixture.ModelFolderSentinel: true}
	for _, content := range there {
		has[content] = true
	}
	for at, content := range here {
		if !has[content] && !waits(at) {
			return false
		}
	}

	for at := range there {
		isTakenOut := slices.ContainsFunc(h.takenOut, func(out string) bool { return at == out || strings.HasPrefix(at, out+"/") })
		if isTakenOut && here[at] == "" && !waits(at) {
			return false
		}
	}

	return true
}

// linksTo names the link at a path by the links on the way to it and by itself, which is the
// same after it, or a folder on the way, was moved.
func (h *linkHistory) linksTo(at string) string {
	links, p := "", h.root
	for name := range strings.SplitSeq(at, "/") {
		p = filepath.Join(p, name)
		itself, err := os.Lstat(p)
		h.must(err)
		if itself.Mode()&fs.ModeSymlink != 0 {
			is, _ := synctree.IdentityFromFileInfo(itself)
			links += fmt.Sprint(is.Device, is.Inode, is.BirthTime, "/")
		}
	}

	return links
}

// withoutUntold is what OneDrive has, but for what it has in links that lead back to a folder
// they are in: no scan goes into those, so that stays as it was.
func (h *linkHistory) withoutUntold(there map[string]string) map[string]string {
	maps.DeleteFunc(there, func(at, _ string) bool { return h.linkBackAround(at) != "" })

	return there
}

// linkBackAround is the link around a path that leads back to a folder it is in, or empty.
func (h *linkHistory) linkBackAround(at string) string {
	for link := slashpath.Dir(at); link != "."; link = slashpath.Dir(link) {
		if h.leadsBack(link) {
			return link
		}
	}

	return ""
}

func (h *linkHistory) leadsBack(link string) bool {
	leadsTo, err := filepath.EvalSymlinks(filepath.Join(h.root, link))
	if err != nil {
		return false
	}
	for in := slashpath.Dir(link); ; in = slashpath.Dir(in) {
		is, err := filepath.EvalSymlinks(filepath.Join(h.root, in))
		h.must(err)
		if is == leadsTo {
			return true
		}
		if in == "." {
			return false
		}
	}
}

func (h *linkHistory) play() {
	h.sync(false)
	for range linkHistoryRounds {
		for range 1 + h.rnd.IntN(linkHistoryEdits) {
			h.edit("")
		}
		if h.takesOut && h.rnd.Float64() < pLeadBack {
			h.leadBack()
		}
		if h.takesOut && h.rnd.Float64() < pTakeOut {
			h.takeOut()
		}
		if h.takesOut && h.rnd.Float64() < pTouch {
			h.touch()
		}
		h.noDeletes = h.rnd.Float64() < pNoDeletes
		h.sync(true)
		h.noDeletes = false
	}
	h.settle()
}

// Validates: R-2.4.6, R-2.4.12, R-2.17.1
//
// Random histories of a drive with followed links: nothing is deleted on OneDrive that
// is here, or that a link broken or led elsewhere since the look hides, no sync takes
// away anything here, and once every link leads somewhere both sides are alike but for
// what sync would have to change through a link, and what OneDrive has in a link that
// leads back to a folder it is in.
func TestFollowSymlinks_RandomHistories(t *testing.T) {
	t.Parallel()

	// In the first two a link leads again to what an earlier sync saw it lead to, and in
	// the third one comes to lead back to a folder it is in. In the last a file that only such a
	// link showed must not keep a delete waiting.
	playLinkHistories(t, false, 3003092, 2000002022, 61, 20528)
}

// Validates: R-2.4.6, R-2.4.12
//
// The same, and the user moves links into the folders they lead to, while OneDrive moves things
// out of links that lead back. Those come here, wherever they were seen before, also while the
// user saves or deletes a file that the scan is hashing.
func TestFollowSymlinks_RandomHistoriesThatOneDriveMovesThingsIn(t *testing.T) {
	t.Parallel()

	// Taken in turn: what was in a folder that comes here anew is not missed in it; the place in the
	// link of one that OneDrive has elsewhere is none; no delete waits for an upload into the link;
	// what was in a folder that this side never had is in the link all the same; and a file is saved
	// as it is hashed while the folder that a link showed it in comes here anew.
	playLinkHistories(t, true, 1329, 21737, 21864, 21279, 1452, 9910503)
}

func playLinkHistories(t *testing.T, takesOut bool, fixed ...uint64) {
	t.Helper()

	vars := syncfixture.SeedVars{
		Single: "ONEDRIVE_GO_LINK_SEED", Count: "ONEDRIVE_GO_LINK_SEEDS", Start: "ONEDRIVE_GO_LINK_SEED_START",
	}
	seeds := syncfixture.SeedsFromEnv(t, vars, 8)
	if !vars.SetIn(os.Getenv) {
		seeds = append(seeds, fixed...)
	}
	for _, seed := range seeds {
		t.Run("seed="+strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()

			h := newLinkHistory(t, seed)
			h.takesOut = takesOut
			h.play()
			require.Empty(t, h.wrong, "%s=%d plays it again:\n%s", vars.Single, seed, strings.Join(h.log, "\n"))
		})
	}
}
