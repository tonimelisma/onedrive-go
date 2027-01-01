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
	// made counts the files written, whose contents are all different, synced is what OneDrive has
	// of a file by what the file holds now, places is where each path on OneDrive is here, as the
	// folders it is in were moved since, and gone are the
	// contents that the user deleted, wrote over or put where twins stood already when sync last
	// ran, twins by their stored paths: that is out of sight, as what is moved out of the sync
	// folder is.
	made   int
	synced map[string]string
	places map[string]string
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
			r.gone[content] = true
		}
	}
}

// forgetIfOutOfSight is forget of what goes from a path to one where twins stood, or into a folder
// that sync does not go into.
func (r *randomNames) forgetIfOutOfSight(from, to string) {
	if isInFolderNotEntered(to) {
		r.forget(from)
	}
	to = namekey.StoredPath(to)
	if slices.ContainsFunc(r.twins, func(twin string) bool { return to == twin || strings.HasPrefix(to, twin+"/") }) {
		r.forget(from)
	}
}

// isInFolderNotEntered reports whether a path is in a folder that sync does not go into.
func isInFolderNotEntered(at string) bool {
	return strings.Contains(at, "/"+ignoredName+"/") || strings.Contains(at, "/"+refusedName+"/")
}

// forgetMovedAndEdited has the files that were moved and then written over be new ones: where the disk
// says no more of a file than its number, nothing tells them from those (R-2.17.1).
func (r *randomNames) forgetMovedAndEdited(here, there map[string]string) {
	stood := map[string]string{}
	for at, content := range there {
		stood[content] = nameOnline(r.places[at])
	}
	for file, is := range here {
		if was := r.synced[is]; is != was && nameOnline(file) != stood[was] {
			r.synced[is] = ""
		}
	}
}

// isSavedAnew reports whether a new file is at the place of a synced one, and so is that
// file (R-6.2.14): at its path, or where that is since a folder it is in was moved.
func (r *randomNames) isSavedAnew(here map[string]string, online string) bool {
	for file, is := range here {
		at := nameOnline(file)
		if r.synced[is] == "" && (at == nameOnline(r.places[online]) || at == nameOnline(filepath.Join(r.root, online))) {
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
	switch choice := r.rand.IntN(12); {
	case choice < 3:
		r.sync()
	case choice < 5 && isFree:
		r.note("mkdir", at)
		require.NoError(r.t, os.Mkdir(at, 0o700))
	case choice < 8 && (isFree || info.Mode().IsRegular()):
		r.write(at, choice == 5)
	case choice == 8 && !isFree:
		r.note("rm", at)
		r.forget(at)
		require.NoError(r.t, os.RemoveAll(at))
	default:
		r.moveSomethingTo(at, isFree)
	}
}

// write writes a file, as another one than was there if isAnew.
func (r *randomNames) write(at string, isAnew bool) {
	r.t.Helper()
	r.note(map[bool]string{true: "save", false: "write"}[isAnew], at)
	r.forget(at)
	r.made++
	content := fmt.Sprintf("content %d\n", r.made)
	if old, err := localpath.ReadFile(at); err == nil && isAnew {
		require.NoError(r.t, os.Remove(at))
	} else if err == nil {
		r.synced[content] = r.synced[string(old)]
	}
	require.NoError(r.t, os.WriteFile(at, []byte(content), 0o600))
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

// rename renames an entry, and the places in it with it.
func (r *randomNames) rename(from, to string) {
	r.t.Helper()
	require.NoError(r.t, os.Rename(from, to))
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
	_, here := r.entries()
	there := r.remote.tree()
	if r.hasNoBirthTimes {
		r.forgetMovedAndEdited(here, there)
	}
	expireRetryWork(r.t, r.eng)
	runScenarioPass(r.t, r.eng)
	_, hereNow := r.entries()
	require.ElementsMatch(r.t, slices.Collect(maps.Values(here)), slices.Collect(maps.Values(hereNow)),
		"sync changed what is here\n%s", strings.Join(r.log, "\n"))
	thereNow := r.remote.tree()
	kept := slices.Collect(maps.Values(thereNow))
	for at, content := range there {
		for file, is := range here { // it was moved into a folder that was moved on since the last sync
			r.gone[content] = r.gone[content] || r.synced[is] == content && isInFolderNotEntered(file) && r.places[at] != file
		}
		require.True(r.t, slices.Contains(kept, content) || r.isSavedAnew(here, at) || r.gone[content] || content == syncfixture.ModelFolderSentinel,
			"%+q is gone on OneDrive, deleted by nobody\n%s", at, strings.Join(r.log, "\n"))
	}
	maps.DeleteFunc(r.synced, func(_, online string) bool { return !slices.Contains(kept, online) })
	for _, content := range kept {
		r.synced[content] = content
	}
	maps.DeleteFunc(r.places, func(at, _ string) bool { _, isThere := thereNow[at]; return !isThere })
	for at := range thereNow {
		r.places[at] = cmp.Or(r.places[at], filepath.Join(r.root, at))
	}
	r.noteTwins()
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
