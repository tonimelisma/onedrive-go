package sync

import (
	"cmp"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// randomTwinsAnchor is a file that the user leaves alone: deletes of all there is are held.
const randomTwinsAnchor = "stays.txt"

// randomNames is a user who keeps making, renaming and deleting files and folders under a few
// names, some of which cannot go up, and syncs now and then.
type randomNames struct {
	t      *testing.T
	remote *moveScenarioRemote
	eng    *testEngine
	root   string
	rand   *rand.Rand
	log    []string
	// names are the names used, and outOfReach those among them that cannot go up, or not
	// beside another one.
	names, outOfReach []string
	// hasNoBirthTimes says that the disk does not say when a file was made, and links that the user
	// gives files hard links too.
	hasNoBirthTimes, links bool
	// made counts the files written, whose contents are all different. seen is what each file here
	// holds that is where sync last saw it in its folder, by its path. unseen are the contents that
	// an app saved anew since, and hidden those of files that were out of sight when sync last ran.
	// synced is what OneDrive has of a file by what the file holds now, and given what it had of one
	// that the user gave up by moving it out of sight, and that is still here. places is where each
	// path on OneDrive is here, as the folders it is in were moved since. above are the folders that
	// each file was in when sync last ran, by what OneDrive has of the file, and open those that were
	// synced then. gone are the contents
	// that the user deleted, wrote over or put where twins stood already when sync last ran, twins
	// by their stored paths: that is out of sight, as what is moved out of the sync folder is, or
	// into a folder that sync does not go into.
	made   int
	seen   map[string]string
	unseen map[string]bool
	hidden map[string]bool
	synced map[string]string
	given  map[string]string
	places map[string]string
	above  map[string][]fs.FileInfo
	open   []fs.FileInfo
	gone   map[string]bool
	twins  []string
}

// entries are the paths on disk of all that is here, folders before what is in them, and
// contents those of the files.
func (r *randomNames) entries() (entries []string, contents map[string]string) {
	r.t.Helper()
	contents = map[string]string{}
	require.NoError(r.t, filepath.WalkDir(r.root, func(at string, entry fs.DirEntry, err error) error {
		if err != nil || at == r.root || entry.Name() == randomTwinsAnchor {
			return err
		}
		entries = append(entries, at)
		if !entry.IsDir() {
			data, err := localpath.ReadFile(at)
			require.NoError(r.t, err)
			contents[at] = string(data)
		}

		return nil
	}))

	return entries, contents
}

// place is a path for an entry, in the sync folder or in a folder there.
func (r *randomNames) place() string {
	folders := []string{r.root}
	entries, contents := r.entries()
	for _, at := range entries {
		if _, isFile := contents[at]; !isFile && strings.Count(at[len(r.root):], "/") < 3 {
			folders = append(folders, at)
		}
	}

	return filepath.Join(folders[r.rand.IntN(len(folders))], r.names[r.rand.IntN(len(r.names))])
}

// nameOnline is what OneDrive goes by in a path: it ignores an emoji in a name.
func nameOnline(at string) string {
	return strings.ReplaceAll(namekey.StoredPath(at), synctest.Emoji, "")
}

func (r *randomNames) note(what, at string) {
	r.log = append(r.log, fmt.Sprintf("%s %+q", what, strings.TrimPrefix(at, r.root+"/")))
}

// forget notes that the user gives up all that is at a path, but for what has a hard link elsewhere that
// sync can see.
func (r *randomNames) forget(at string) {
	_, contents := r.entries()
	isIn := func(file, _ string) bool { return file == at || strings.HasPrefix(file, at+"/") }
	isLeft := func(file, _ string) bool { return isIn(file, "") || slices.ContainsFunc(r.folders(file), isClosed) }
	elsewhere := maps.Clone(contents)
	maps.DeleteFunc(elsewhere, isLeft)
	kept := slices.Collect(maps.Values(elsewhere))
	for file, content := range contents {
		if isIn(file, content) && !slices.Contains(kept, content) {
			r.giveUp(content)
		}
	}
}

// giveUp notes that the user gives up a content, and what OneDrive has of its file.
func (r *randomNames) giveUp(content string) {
	r.gone[content], r.gone[r.synced[content]] = true, true
	r.given[content] = cmp.Or(r.synced[content], r.given[content])
	r.synced[content] = ""
}

// forgetIfOutOfSight is forget of what goes from a path to one where twins stood.
func (r *randomNames) forgetIfOutOfSight(from, to string) {
	if r.isAtTwins(to) {
		r.forget(from)
	}
}

// isAtTwins reports whether a path is that of twins when sync last ran, or in one of them.
func (r *randomNames) isAtTwins(at string) bool {
	at = namekey.StoredPath(at)

	return slices.ContainsFunc(r.twins, func(twin string) bool { return at == twin || strings.HasPrefix(at, twin+"/") })
}

// isNotSeen reports whether sync leaves out what has a name, and goes into no folder with it.
func isNotSeen(name string) bool { return name == ignoredName || name == refusedName }

// isClosed reports whether sync does not go into a folder.
func isClosed(folder fs.FileInfo) bool { return isNotSeen(folder.Name()) }

// folders are the folders in the sync folder that a path is in.
func (r *randomNames) folders(at string) (folders []fs.FileInfo) {
	r.t.Helper()
	for folder := filepath.Dir(at); folder != r.root; folder = filepath.Dir(folder) {
		info, err := os.Lstat(folder)
		require.NoError(r.t, err)
		folders = append(folders, info)
	}

	return folders
}

// isOutOfSight reports whether a file went, since the last sync, into a folder that sync does not go
// into: one that it was in before, when sync could see it there, took it along. What went into one that
// was synced until then is no such file: OneDrive keeps it, as sync knows that it can be in there.
func (r *randomNames) isOutOfSight(file string) bool {
	above := r.above[r.synced[r.contentOf(file)]]

	return slices.ContainsFunc(r.folders(file), func(folder fs.FileInfo) bool {
		isIt := func(was fs.FileInfo) bool { return os.SameFile(was, folder) }

		return isClosed(folder) && !slices.ContainsFunc(above, isIt) && !slices.ContainsFunc(r.open, isIt)
	})
}

func (r *randomNames) contentOf(file string) string {
	r.t.Helper()
	content, err := localpath.ReadFile(file)
	require.NoError(r.t, err)

	return string(content)
}

// forgetMovedAndEdited has the files that were moved and then written over be new ones: where the disk
// says no more of a file than its number, nothing tells them from those (R-2.17.1).
func (r *randomNames) forgetMovedAndEdited(here, there map[string]string) {
	stood := map[string]string{}
	for at, content := range there {
		stood[content] = nameOnline(r.places[at])
	}
	for file, is := range here {
		if was := r.synced[is]; is != was && nameOnline(file) != stood[was] && !r.isSeenAt(file) {
			r.giveUp(is)
		}
	}
}

// placesOf are the paths here at which a new file has the place of what OneDrive has at a path: that path,
// where it is since a folder it is in was moved, and its name in each place of that folder.
func (r *randomNames) placesOf(online string) []string {
	if online == "." {
		return []string{namekey.StoredPath(r.root)}
	}
	places := []string{namekey.StoredPath(r.places[online])}
	for _, folder := range r.placesOf(filepath.Dir(online)) {
		places = append(places, filepath.Join(folder, filepath.Base(online)))
	}

	return places
}

// atPlaces says of what OneDrive has of each file what is at the place of that here, its path or where that
// is since a folder it is in was moved: itself are the files that are the synced one, edited or not, and
// anew is what a new one there holds (R-6.2.14). One with a name
// that OneDrive only takes for the same is not there. New is one too that was synced before another took
// its place, a hard link of one that is at its own place, and whatever is there when the synced one is in
// one of twins, where the scan does not see it.
func (r *randomNames) atPlaces(here, there map[string]string) (itself map[string][]string, anew map[string]string) {
	itself, anew = map[string][]string{}, map[string]string{}
	others := map[string][]string{}
	for online, content := range there {
		for _, file := range slices.Sorted(maps.Keys(here)) {
			if !slices.Contains(r.placesOf(online), namekey.StoredPath(file)) {
				continue
			}
			if is := here[file]; r.synced[is] == content {
				itself[content] = append(itself[content], file)
			} else {
				others[content] = append(others[content], is)
			}
		}
	}
	hidden := map[string]bool{}
	for file, is := range here {
		hidden[r.synced[is]] = hidden[r.synced[is]] || r.isAtTwins(filepath.Dir(file))
	}
	for content, contents := range others {
		for _, is := range contents {
			if was := r.synced[is]; was == "" || r.gone[was] || len(itself[was]) > 0 || hidden[content] {
				anew[content] = cmp.Or(anew[content], is)
			}
		}
	}

	return itself, anew
}

// isTheItem reports whether what an app saves over the file at a path is what sync goes by for what
// OneDrive has of it: neither another link of it nor a new file is at the place of that, and when it is not
// there itself it has no other link, which is where the file is then.
func (r *randomNames) isTheItem(at, content string) bool {
	_, here := r.entries()
	itself, anew := r.atPlaces(here, r.remote.tree())
	stands := itself[r.synced[content]]

	return anew[r.synced[content]] == "" && (len(stands) == 0 && linksOf(here)[content] == 1 || slices.Contains(stands, at))
}

// linksOf counts the files that have each content, which are hard links of one.
func linksOf(here map[string]string) map[string]int {
	links := map[string]int{}
	for _, is := range here {
		links[is]++
	}

	return links
}

// noteTwins notes where twins stand.
func (r *randomNames) noteTwins() {
	r.twins = nil
	entries, _ := r.entries()
	for _, at := range entries {
		for _, form := range namekey.OtherNormalForms(filepath.Base(at)) {
			if slices.Contains(entries, filepath.Join(filepath.Dir(at), form)) {
				r.twins = append(r.twins, namekey.StoredPath(at))
			}
		}
	}
}

func (r *randomNames) step() {
	r.t.Helper()
	at := r.place()
	info, err := os.Lstat(at)
	isFree := err != nil
	choices := 13
	if r.links {
		choices = 15
	}
	switch choice := r.rand.IntN(choices); {
	case choice < 3:
		r.sync()
	case choice < 5 && isFree:
		r.note("mkdir", at)
		require.NoError(r.t, os.Mkdir(at, 0o700))
	case choice < 8 && (isFree || info.Mode().IsRegular()):
		r.write(at, choice == 5)
	case choice > 12 && isFree:
		r.link(at)
	case choice == 12 && len(r.filesOutOfReach()) > 0:
		files := r.filesOutOfReach()
		r.write(files[r.rand.IntN(len(files))], true)
		r.sync()
	case choice == 8 && !isFree:
		r.note("rm", at)
		r.forget(at)
		require.NoError(r.t, os.RemoveAll(at))
	default:
		r.moveSomethingTo(at, isFree)
	}
}

// link gives a file a hard link at a free path.
func (r *randomNames) link(at string) {
	r.t.Helper()
	_, contents := r.entries()
	files := slices.Sorted(maps.Keys(contents))
	if len(files) == 0 {
		return
	}
	from := files[r.rand.IntN(len(files))]
	r.note("ln", from)
	r.note("to", at)
	require.NoError(r.t, os.Link(from, at))
}

// filesOutOfReach are the files whose names cannot go up, each at its path when sync last ran.
func (r *randomNames) filesOutOfReach() (files []string) {
	entries, contents := r.entries()
	for _, at := range entries {
		if _, isFile := contents[at]; isFile && slices.Contains(r.outOfReach, filepath.Base(at)) && r.isSeenAt(at) {
			files = append(files, at)
		}
	}

	return files
}

// write writes a file, as another one than was there if isAnew. What is saved anew where sync saw the
// file is that file still, unless a new one is at the place of that by now.
func (r *randomNames) write(at string, isAnew bool) {
	r.t.Helper()
	r.note(map[bool]string{true: "save", false: "write"}[isAnew], at)
	r.made++
	content := fmt.Sprintf("content %d\n", r.made)
	old, err := localpath.ReadFile(at)
	isIt := err == nil && (!isAnew || r.isSeenAt(at) && r.isTheItem(at, string(old)))
	if isIt {
		for seen, is := range r.seen { // in each hard link of the file
			if is == string(old) && (!isAnew || seen == at) {
				r.seen[seen] = content
			}
		}
		r.hidden[content], r.given[content] = r.hidden[string(old)], r.given[string(old)]
		r.synced[content], r.unseen[content] = r.synced[string(old)], isAnew || r.unseen[string(old)]
	} else {
		r.forget(at)
	}
	if err == nil && isAnew {
		require.NoError(r.t, os.Remove(at))
	}
	require.NoError(r.t, os.WriteFile(at, []byte(content), 0o600))
}

// isSeenAt reports whether sync last saw a file where it is, also if an app saved it anew since.
func (r *randomNames) isSeenAt(file string) bool {
	return r.seen[file] == r.contentOf(file)
}

// moveSomethingTo moves an entry to a path, and what is there to where that was.
func (r *randomNames) moveSomethingTo(at string, isFree bool) {
	r.t.Helper()
	entries, _ := r.entries()
	if len(entries) == 0 {
		return
	}
	from := entries[r.rand.IntN(len(entries))]
	if from == at || strings.HasPrefix(at, from+"/") || strings.HasPrefix(from, at+"/") {
		return
	}
	r.note("mv", from)
	r.note("to", at)
	r.forgetIfOutOfSight(from, at)
	if isFree {
		r.rename(from, at)

		return
	}
	r.forgetIfOutOfSight(at, from) // the two change places
	aside := filepath.Join(r.root, "aside")
	r.rename(at, aside)
	r.rename(from, at)
	r.rename(aside, from)
}

// rename renames an entry, and the places in it with it. A file that was saved anew and then moved
// before sync saw it is a new one.
func (r *randomNames) rename(from, to string) {
	r.t.Helper()
	if content, err := localpath.ReadFile(from); err == nil && r.unseen[string(content)] {
		r.giveUp(string(content))
	}
	require.NoError(r.t, os.Rename(from, to))
	delete(r.seen, from)
	for at, is := range maps.Clone(r.seen) {
		if in, isIn := strings.CutPrefix(at, from+"/"); isIn {
			delete(r.seen, at)
			r.seen[filepath.Join(to, in)] = is
		}
	}
	for online, at := range r.places {
		if in, isIn := strings.CutPrefix(at, from+"/"); isIn {
			r.places[online] = filepath.Join(to, in)
		}
	}
}

// sync runs one sync, and asserts that it deletes nothing here and nothing on OneDrive
// that the user did not give up.
func (r *randomNames) sync() {
	r.t.Helper()
	r.note("sync", "")
	require.Empty(r.t, r.lostInSync(), "gone on OneDrive, deleted by nobody\n%s", strings.Join(r.log, "\n"))
}

// lostInSync are the paths of what one sync deleted on OneDrive that the user did not give up.
func (r *randomNames) lostInSync() (lost []string) {
	r.t.Helper()
	_, here := r.entries()
	there := r.remote.tree()
	if r.hasNoBirthTimes {
		r.forgetMovedAndEdited(here, there)
	}
	r.forgetOutOfSight(here)
	r.noteTwins()
	_, anew := r.atPlaces(here, there) // before the sync: what that does excuses nothing
	expireRetryWork(r.t, r.eng)
	runScenarioPass(r.t, r.eng)
	r.noteTwins()
	_, hereNow := r.entries()
	r.dropCopies(here, hereNow, there)
	require.ElementsMatch(r.t, slices.Collect(maps.Values(here)), slices.Collect(maps.Values(hereNow)),
		"sync changed what is here\n%s", strings.Join(r.log, "\n"))
	thereNow := r.remote.tree()
	kept := slices.Collect(maps.Values(thereNow))
	for _, is := range kept { // the user wrote it over what OneDrive had
		if was := r.synced[is]; was != is {
			r.gone[was] = true
		}
	}
	for at, content := range there {
		if !slices.Contains(kept, content) && !r.gone[content] && anew[content] == "" && content != syncfixture.ModelFolderSentinel {
			lost = append(lost, at)
		}
	}
	r.noteSynced(hereNow, thereNow)
	r.followNew(hereNow, anew)

	return lost
}

// forgetOutOfSight gives up what is where sync does not see it, of a file with hard links when all are there.
func (r *randomNames) forgetOutOfSight(here map[string]string) {
	r.t.Helper()
	inSight := map[string]bool{}
	for file, is := range here {
		inSight[r.synced[is]] = inSight[r.synced[is]] || !r.isOutOfSight(file)
	}
	for online, isInSight := range inSight {
		if online != "" && !isInSight {
			r.gone[online] = true
		}
	}
}

// followNew notes the new files that sync goes by from now on, unless it still sees the old one, or
// another hard link of that, or OneDrive has the new one by now.
func (r *randomNames) followNew(hereNow, anew map[string]string) {
	links, isSeen := linksOf(hereNow), map[string]bool{}
	for file, is := range hereNow {
		isSeen[is] = isSeen[is] || !isNotSeen(filepath.Base(file))
	}
	for _, is := range hereNow {
		was := r.synced[is]
		by := anew[was]
		if isSeen[is] || by == "" || by == is || links[by] == 1 && r.synced[by] == by {
			continue
		}
		r.synced[is] = ""
		if links[by] == 1 || r.synced[by] == "" {
			r.synced[by] = was
		} else { // a hard link of another synced file, that the user can delete
			r.gone[was] = true
		}
	}
}

// dropCopies deletes each file in a folder that is out of reach that came here again where OneDrive has
// it, as one does that was moved there before the folder went and that OneDrive had not moved yet
// (TestRunOnce_WhatWasMovedIntoAFolderWhoseNameCannotGoUpIsNotDeleted). There is no reason for a
// copy of one that OneDrive has in that very folder.
func (r *randomNames) dropCopies(here, hereNow, there map[string]string) {
	r.t.Helper()
	more, isInPlace := linksOf(hereNow), map[string]bool{}
	for _, is := range here {
		more[is]--
	}
	for online, content := range there {
		isInPlace[content] = r.synced[here[r.places[online]]] == content
	}
	for file, is := range here {
		copied := cmp.Or(r.synced[is], r.given[is]) // the user can have edited the file since
		if more[copied] <= 0 || isInPlace[copied] || hereNow[file] != is {
			continue
		}
		isAway := r.hidden[is] || r.isAtTwins(filepath.Dir(file)) || slices.ContainsFunc(r.folders(file), func(folder fs.FileInfo) bool {
			return slices.Contains(r.outOfReach, folder.Name())
		})
		if isAway {
			r.note("rm the copy", file)
			require.NoError(r.t, os.Remove(file))
			delete(hereNow, file)
			here[file] = copied
			more[copied]--
		}
	}
}

// noteSynced notes what sync left on the two sides.
func (r *randomNames) noteSynced(hereNow, thereNow map[string]string) {
	r.t.Helper()
	kept := slices.Collect(maps.Values(thereNow))
	maps.DeleteFunc(r.synced, func(_, online string) bool { return !slices.Contains(kept, online) })
	unseen := r.unseen
	r.seen, r.unseen, r.hidden = map[string]string{}, map[string]bool{}, map[string]bool{}
	links := linksOf(hereNow)
	for file, is := range hereNow {
		if links[is] > 1 && thereNow[namekey.StoredPath(strings.TrimPrefix(file, r.root+"/"))] != is {
			continue // sync follows one name of a file: what an app saves anew at another one is a new file
		}
		if !slices.ContainsFunc(r.folders(file), isClosed) && !r.isAtTwins(file) {
			r.seen[file] = is
		} else {
			r.unseen[is], r.hidden[is] = unseen[is], true
		}
	}
	for _, content := range kept {
		r.synced[content] = content
	}
	r.above = map[string][]fs.FileInfo{}
	for _, file := range slices.Sorted(maps.Keys(hereNow)) { // where sync sees it, of two hard links
		is, above := r.synced[hereNow[file]], r.folders(file)
		if _, isKnown := r.above[is]; !isKnown || !slices.ContainsFunc(above, isClosed) {
			r.above[is] = above
		}
	}
	maps.DeleteFunc(r.places, func(at, _ string) bool { _, isThere := thereNow[at]; return !isThere })
	onDisk := map[string]string{}
	entries, _ := r.entries()
	r.open = nil
	for _, at := range entries {
		online := namekey.StoredPath(strings.TrimPrefix(at, r.root+"/"))
		if thereNow[online] == syncfixture.ModelFolderSentinel && hereNow[at] == "" {
			r.open = append(r.open, r.folders(filepath.Join(at, "in"))[0])
		}
		onDisk[online] = at
	}
	for at := range thereNow {
		r.places[at] = cmp.Or(r.places[at], onDisk[at], filepath.Join(r.root, at))
	}
}

// settle gives all that cannot go up a name of its own, and asserts that both sides are the same then.
func (r *randomNames) settle() {
	r.t.Helper()
	r.sync()
	for n := 0; ; n++ {
		entries, _ := r.entries()
		left := ""
		for _, at := range entries {
			if slices.Contains(r.outOfReach, filepath.Base(at)) {
				left = at
			}
		}
		if left == "" {
			break
		}
		to := filepath.Join(filepath.Dir(left), fmt.Sprintf("own-%d", n))
		r.note("mv", left)
		r.note("to", to)
		require.NoError(r.t, os.Rename(left, to))
	}
	for range 4 {
		r.sync()
	}
	want := map[string]string{randomTwinsAnchor: "stays\n"}
	entries, contents := r.entries()
	for _, at := range entries {
		want[namekey.StoredPath(strings.TrimPrefix(at, r.root+"/"))] = syncfixture.ModelFolderSentinel
	}
	for at, content := range contents {
		want[namekey.StoredPath(strings.TrimPrefix(at, r.root+"/"))] = content
	}
	assert.Equal(r.t, want, maps.Clone(r.remote.tree()), strings.Join(r.log, "\n"))
	requireScenarioQuietPlan(r.t, r.eng)
}

// ignoredName is the name that the users of these tests have ignored, and refusedName one that
// OneDrive refuses.
const (
	ignoredName = ".x"
	refusedName = "a|b"
)

// runRandomNames has users do 40 things with the names, in an order that a seed gives, and then
// name all so that it can go up: each on a disk that says when a file was made, and on one that does
// not, where a new file with the number of a deleted one looks like that one. kept are the seeds of
// histories in which sync did harm once, which the first 30 do not show.
func runRandomNames(t *testing.T, names, outOfReach []string, links bool, kept ...uint64) {
	t.Helper()
	for seed := range uint64(30) {
		kept = append(kept, seed)
	}
	for _, seed := range kept {
		for disk, hasNoBirthTimes := range map[string]bool{"with birth times": false, "without birth times": true} {
			t.Run(fmt.Sprintf("%d %s", seed, disk), func(t *testing.T) {
				t.Parallel()
				(&randomNames{names: names, outOfReach: outOfReach, hasNoBirthTimes: hasNoBirthTimes, links: links}).run(t, seed)
			})
		}
	}
}

func (r *randomNames) run(t *testing.T, seed uint64) {
	t.Helper()
	shim := synctest.NewIdentityShim()
	if r.hasNoBirthTimes {
		shim = synctest.NewIdentityShimWithoutBirthTimes()
	}
	r.t, r.synced, r.places, r.gone = t, map[string]string{}, map[string]string{}, map[string]bool{}
	r.given = map[string]string{}
	r.seen, r.unseen, r.hidden = map[string]string{}, map[string]bool{}, map[string]bool{}
	r.rand = rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a seeded test
	r.remote = newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	r.eng, r.root = newTestEngineInDirWith(t, t.Context(), r.remote.client(t), t.TempDir(), func(in *engineInputs) {
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true}
		in.hooks.interposeSyncTree = shim.Wrap
	})
	syncfixture.WriteLocalFile(t, r.root, randomTwinsAnchor, "stays\n")
	for range 40 {
		r.step()
	}
	r.settle()
}

// Validates: R-2.13.2, R-2.4.12
//
// Whatever entries with one stored form stand beside each other, synced or not, and whatever
// becomes of them, sync deletes nothing that the user did not delete, and syncs all of it once
// each has a name of its own.
func TestRandomTwins_DeleteNothing(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	runRandomNames(t, []string{syncfixture.NfcCafe, syncfixture.NfdCafe, syncfixture.NfcCafe, syncfixture.NfdCafe, "x"},
		[]string{syncfixture.NfdCafe}, false)
}

// Validates: R-6.2.14
//
// So with names that OneDrive refuses, that are ignored and that OneDrive takes for another's, and
// whatever takes the place of what is renamed so.
func TestRandomNamesOutOfReach_DeleteNothing(t *testing.T) {
	t.Parallel()

	outOfReach := []string{refusedName, ignoredName, "x" + synctest.Emoji}
	// A name alike after a move out of sight, and after a delete; a file with the name of one that waits;
	// a folder that waits at the place of another in one that goes.
	runRandomNames(t, append([]string{"x", "y", "z", "x", "y"}, outOfReach...), outOfReach, false, 34, 200282, 210063, 90380)
}

// Validates: R-6.2.14
//
// So with files that have hard links, of which each can have a name that goes up, one that cannot, or
// one that OneDrive takes for another's.
func TestRandomHardLinksOutOfReach_DeleteNothing(t *testing.T) {
	t.Parallel()
	synctest.SkipWithoutHardLinks(t)

	outOfReach := []string{refusedName, ignoredName, "x" + synctest.Emoji}
	// Two links that each have the other for their new name; a file saved where a folder was that waits.
	runRandomNames(t, append([]string{"x", "y", "z", "x", "y"}, outOfReach...), outOfReach, true, 210530, 1206)
}
