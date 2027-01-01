package sync

import (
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
)

// randomTwinsAnchor is a file that the user leaves alone: deletes of all there is are held.
const randomTwinsAnchor = "stays.txt"

// randomTwins is a user who keeps making, renaming and deleting files and folders under
// names with one stored form, and syncs now and then.
type randomTwins struct {
	*syncHarness
	t    *testing.T
	rand *rand.Rand
	log  []string
	// made counts the files written, whose contents are all different, and gone are the
	// contents that the user deleted, wrote over or put where twins stood already when sync last
	// ran, twins by their stored paths: that is out of sight, as what is moved out of the sync
	// folder is.
	made  int
	gone  map[string]bool
	twins []string
}

// entries are the paths on disk of all that is here, folders before what is in them, and
// contents those of the files.
func (r *randomTwins) entries() (entries []string, contents map[string]string) {
	r.t.Helper()
	contents = map[string]string{}
	require.NoError(r.t, filepath.WalkDir(r.syncRoot, func(at string, entry fs.DirEntry, err error) error {
		if err != nil || at == r.syncRoot || entry.Name() == randomTwinsAnchor {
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
func (r *randomTwins) place() string {
	folders := []string{r.syncRoot}
	entries, contents := r.entries()
	for _, at := range entries {
		if _, isFile := contents[at]; !isFile && strings.Count(at[len(r.syncRoot):], "/") < 3 {
			folders = append(folders, at)
		}
	}
	names := []string{syncfixture.NfcCafe, syncfixture.NfdCafe, syncfixture.NfcCafe, syncfixture.NfdCafe, "x"}

	return filepath.Join(folders[r.rand.IntN(len(folders))], names[r.rand.IntN(len(names))])
}

func (r *randomTwins) note(what, at string) {
	r.log = append(r.log, fmt.Sprintf("%s %+q", what, strings.TrimPrefix(at, r.syncRoot+"/")))
}

// forget notes that the user gives up all that is at a path.
func (r *randomTwins) forget(at string) {
	_, contents := r.entries()
	for file, content := range contents {
		if file == at || strings.HasPrefix(file, at+"/") {
			r.gone[content] = true
		}
	}
}

// forgetIfAmongTwins is forget of what goes from a path to one where twins stood.
func (r *randomTwins) forgetIfAmongTwins(from, to string) {
	to = namekey.StoredPath(to)
	if slices.ContainsFunc(r.twins, func(twin string) bool { return to == twin || strings.HasPrefix(to, twin+"/") }) {
		r.forget(from)
	}
}

// noteTwins notes where twins stand.
func (r *randomTwins) noteTwins() {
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

func (r *randomTwins) step() {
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
		r.note("write", at)
		r.forget(at)
		if choice == 5 {
			_ = os.Remove(at) //nolint:errcheck // a file saved anew is another inode, and one that was not there is new
		}
		r.made++
		require.NoError(r.t, os.WriteFile(at, fmt.Appendf(nil, "content %d\n", r.made), 0o600))
	case choice == 8 && !isFree:
		r.note("rm", at)
		r.forget(at)
		require.NoError(r.t, os.RemoveAll(at))
	default:
		r.moveSomethingTo(at, isFree)
	}
}

// moveSomethingTo moves an entry to a path, and what is there to where that was.
func (r *randomTwins) moveSomethingTo(at string, isFree bool) {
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
	r.forgetIfAmongTwins(from, at)
	if !isFree { // the two change places
		r.forgetIfAmongTwins(at, from)
		aside := filepath.Join(r.syncRoot, "aside")
		require.NoError(r.t, os.Rename(at, aside))
		require.NoError(r.t, os.Rename(from, at))
		require.NoError(r.t, os.Rename(aside, from))

		return
	}
	require.NoError(r.t, os.Rename(from, at))
}

// sync runs one sync, and asserts that it deletes nothing here and nothing on OneDrive
// that the user did not give up.
func (r *randomTwins) sync() {
	r.t.Helper()
	r.note("sync", "")
	_, here := r.entries()
	there := r.remote.tree()
	expireRetryWork(r.t, r.eng)
	runScenarioPass(r.t, r.eng)
	_, hereNow := r.entries()
	require.ElementsMatch(r.t, slices.Collect(maps.Values(here)), slices.Collect(maps.Values(hereNow)),
		"sync changed what is here\n%s", strings.Join(r.log, "\n"))
	thereNow := r.remote.tree()
	kept := slices.Collect(maps.Values(thereNow))
	for at, content := range there {
		// A file at the place of a synced one is that file, saved anew (R-6.2.14).
		isSavedAnew := slices.ContainsFunc(slices.Collect(maps.Keys(here)), func(file string) bool {
			return namekey.StoredPath(file) == filepath.Join(r.syncRoot, at)
		})
		require.True(r.t, slices.Contains(kept, content) || isSavedAnew || r.gone[content] || content == syncfixture.ModelFolderSentinel,
			"%+q is gone on OneDrive, deleted by nobody\n%s", at, strings.Join(r.log, "\n"))
	}
	r.noteTwins()
}

// settle gives every twin a name of its own, and asserts that both sides are the same then.
func (r *randomTwins) settle() {
	r.t.Helper()
	r.sync()
	for n := 0; ; n++ {
		entries, _ := r.entries()
		twin := ""
		for _, at := range entries {
			if filepath.Base(at) == syncfixture.NfdCafe {
				twin = at
			}
		}
		if twin == "" {
			break
		}
		to := filepath.Join(filepath.Dir(twin), fmt.Sprintf("own-%d", n))
		r.note("mv", twin)
		r.note("to", to)
		require.NoError(r.t, os.Rename(twin, to))
	}
	for range 4 {
		r.sync()
	}
	want := map[string]string{randomTwinsAnchor: "stays\n"}
	entries, contents := r.entries()
	for _, at := range entries {
		want[namekey.StoredPath(strings.TrimPrefix(at, r.syncRoot+"/"))] = syncfixture.ModelFolderSentinel
	}
	for at, content := range contents {
		want[namekey.StoredPath(strings.TrimPrefix(at, r.syncRoot+"/"))] = content
	}
	assert.Equal(r.t, want, maps.Clone(r.remote.tree()), strings.Join(r.log, "\n"))
	requireScenarioQuietPlan(r.t, r.eng)
}

// Validates: R-2.13.2, R-2.4.12
//
// Whatever entries with one stored form stand beside each other, synced or not, and whatever
// becomes of them, sync deletes nothing that the user did not delete, and syncs all of it once
// each has a name of its own.
func TestRandomTwins_DeleteNothing(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessBothUnicodeFormsCoexist(t)

	for seed := range uint64(30) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			r := &randomTwins{
				syncHarness: newSyncHarness(t, newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))),
				t:           t, gone: map[string]bool{},
				rand: rand.New(rand.NewPCG(seed, 1)), //nolint:gosec // a seeded test
			}
			syncfixture.WriteLocalFile(t, r.syncRoot, randomTwinsAnchor, "stays\n")
			for range 40 {
				r.step()
			}
			r.settle()
		})
	}
}
