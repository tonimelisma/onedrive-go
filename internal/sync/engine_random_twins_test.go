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
	// hasNoBirthTimes says that the disk does not say when a file was made.
	hasNoBirthTimes bool
	// made counts the files written, whose contents are all different, seen is where each content is here
	// that is where sync last saw it in its folder, unseen are the contents that an app saved anew since, synced is what OneDrive has
	// of a file by what the file holds now, places is where each path on OneDrive is here, as the
	// folders it is in were moved since, above are the folders that each file was in when sync last
	// ran, by what OneDrive has of the file, and gone are the
	// contents that the user deleted, wrote over or put where twins stood already when sync last
	// ran, twins by their stored paths: that is out of sight, as what is moved out of the sync
	// folder is, or into a folder that sync does not go into.
	made   int
	seen   map[string]string
	unseen map[string]bool
	synced map[string]string
	places map[string]string
	above  map[string][]fs.FileInfo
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

// forget notes that the user gives up all that is at a path.
func (r *randomNames) forget(at string) {
	_, contents := r.entries()
	for file, content := range contents {
		if file == at || strings.HasPrefix(file, at+"/") {
			r.giveUp(content)
		}
	}
}

// giveUp notes that the user gives up a content, and what OneDrive has of its file.
func (r *randomNames) giveUp(content string) {
	r.gone[content], r.gone[r.synced[content]] = true, true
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

// isClosed reports whether sync does not go into a folder.
func isClosed(folder fs.FileInfo) bool {
	return folder.Name() == ignoredName || folder.Name() == refusedName
}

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
// into: one that it was in before, when sync could see it there, took it along.
func (r *randomNames) isOutOfSight(file string) bool {
	above := r.above[r.synced[r.contentOf(file)]]

	return slices.ContainsFunc(r.folders(file), func(folder fs.FileInfo) bool {
		return isClosed(folder) &&
			!slices.ContainsFunc(above, func(was fs.FileInfo) bool { return os.SameFile(was, folder) })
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

// isSavedAnew reports whether a new file is at the place of a synced one, and so is that
// file (R-6.2.14): at its path, or where that is since a folder it is in was moved. New is one too that
// was synced before another took its place.
func (r *randomNames) isSavedAnew(here map[string]string, online string) bool {
	for file, is := range here {
		at := nameOnline(file)
		if was := r.synced[is]; (was == "" || r.gone[was]) && (at == nameOnline(r.places[online]) || at == nameOnline(filepath.Join(r.root, online))) {
			return true
		}
	}

	return false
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
	switch choice := r.rand.IntN(13); {
	case choice < 3:
		r.sync()
	case choice < 5 && isFree:
		r.note("mkdir", at)
		require.NoError(r.t, os.Mkdir(at, 0o700))
	case choice < 8 && (isFree || info.Mode().IsRegular()):
		r.write(at, choice == 5)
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
// file is that file still.
func (r *randomNames) write(at string, isAnew bool) {
	r.t.Helper()
	r.note(map[bool]string{true: "save", false: "write"}[isAnew], at)
	r.made++
	content := fmt.Sprintf("content %d\n", r.made)
	old, err := localpath.ReadFile(at)
	isIt := err == nil && (!isAnew || r.isSeenAt(at))
	if isIt {
		if r.isSeenAt(at) {
			r.seen[content] = at
		}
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
	return r.seen[r.contentOf(file)] == file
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
	for content, at := range r.seen {
		if in, isIn := strings.CutPrefix(at, from+"/"); isIn {
			r.seen[content] = filepath.Join(to, in)
		} else if at == from {
			delete(r.seen, content)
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
	for file, is := range here {
		if online := r.synced[is]; online != "" && r.isOutOfSight(file) {
			r.gone[online] = true
		}
	}
	expireRetryWork(r.t, r.eng)
	runScenarioPass(r.t, r.eng)
	r.noteTwins()
	_, hereNow := r.entries()
	r.dropCopies(here, hereNow)
	require.ElementsMatch(r.t, slices.Collect(maps.Values(here)), slices.Collect(maps.Values(hereNow)),
		"sync changed what is here\n%s", strings.Join(r.log, "\n"))
	thereNow := r.remote.tree()
	kept := slices.Collect(maps.Values(thereNow))
	for _, is := range kept { // the user wrote it over what OneDrive had
		if was := r.synced[is]; was != is {
			r.gone[was] = true
		}
	}
	for at, content := range there { // the new file is the item, whatever became of the old one
		r.gone[content] = r.gone[content] || r.isSavedAnew(here, at)
	}
	for at, content := range there {
		if !slices.Contains(kept, content) && !r.gone[content] && content != syncfixture.ModelFolderSentinel {
			lost = append(lost, at)
		}
	}
	r.noteSynced(hereNow, thereNow)

	return lost
}

// dropCopies deletes each file in a folder that is out of reach that came here again where OneDrive has
// it, as one does that was moved there before the folder went and that OneDrive had not moved yet
// (TestRunOnce_WhatWasMovedIntoAFolderWhoseNameCannotGoUpIsNotDeleted).
func (r *randomNames) dropCopies(here, hereNow map[string]string) {
	r.t.Helper()
	came := map[string]bool{}
	for file, is := range hereNow {
		came[is] = came[is] || here[file] != is
	}
	for file, is := range here {
		if !came[is] || hereNow[file] != is {
			continue
		}
		isAway := r.isAtTwins(filepath.Dir(file)) || slices.ContainsFunc(r.folders(file), func(folder fs.FileInfo) bool {
			return slices.Contains(r.outOfReach, folder.Name())
		})
		if isAway {
			r.note("rm the copy", file)
			require.NoError(r.t, os.Remove(file))
			delete(hereNow, file)
		}
	}
}

// noteSynced notes what sync left on the two sides.
func (r *randomNames) noteSynced(hereNow, thereNow map[string]string) {
	r.t.Helper()
	kept := slices.Collect(maps.Values(thereNow))
	maps.DeleteFunc(r.synced, func(_, online string) bool { return !slices.Contains(kept, online) })
	r.seen, r.unseen = map[string]string{}, map[string]bool{}
	for file, is := range hereNow {
		if !slices.ContainsFunc(r.folders(file), isClosed) && !r.isAtTwins(file) {
			r.seen[is] = file
		}
	}
	for _, content := range kept {
		r.synced[content] = content
	}
	r.above = map[string][]fs.FileInfo{}
	for file, is := range hereNow {
		r.above[r.synced[is]] = r.folders(file)
	}
	maps.DeleteFunc(r.places, func(at, _ string) bool { _, isThere := thereNow[at]; return !isThere })
	onDisk := map[string]string{}
	entries, _ := r.entries()
	for _, at := range entries {
		onDisk[namekey.StoredPath(strings.TrimPrefix(at, r.root+"/"))] = at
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
// not, where a new file with the number of a deleted one looks like that one.
func runRandomNames(t *testing.T, names, outOfReach []string) {
	t.Helper()
	for seed := range uint64(30) {
		for disk, hasNoBirthTimes := range map[string]bool{"with birth times": false, "without birth times": true} {
			t.Run(fmt.Sprintf("%d %s", seed, disk), func(t *testing.T) {
				t.Parallel()
				(&randomNames{names: names, outOfReach: outOfReach, hasNoBirthTimes: hasNoBirthTimes}).run(t, seed)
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
	r.seen, r.unseen = map[string]string{}, map[string]bool{}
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
		[]string{syncfixture.NfdCafe})
}

// Validates: R-6.2.14
//
// So with names that OneDrive refuses, that are ignored and that OneDrive takes for another's, and
// whatever takes the place of what is renamed so.
func TestRandomNamesOutOfReach_DeleteNothing(t *testing.T) {
	t.Parallel()

	outOfReach := []string{refusedName, ignoredName, "x" + synctest.Emoji}
	runRandomNames(t, append([]string{"x", "y", "z", "x", "y"}, outOfReach...), outOfReach)
}
