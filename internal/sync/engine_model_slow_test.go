package sync

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

const (
	// modelSlowMost is the longest a slow transfer takes: several polls and
	// looks. modelSlowEditGap is the most between two edits of the long files.
	modelSlowMost    = 800 * time.Millisecond
	modelSlowEditGap = 120 * time.Millisecond
	modelSlowEdits   = 14
	// modelLongPrefix begins the names of the files and folders that are
	// edited while they are transferred.
	modelLongPrefix = "long-"
)

// Validates: R-2.8.6, R-2.3.1
//
// A watch whose transfers take time converges as any other, loses nothing and
// brings nothing back, while the files being transferred are saved again,
// renamed and deleted on either side, and the folders above them too, and while
// OneDrive refuses or drops a transfer before, in and after each of its requests.
func TestModel_WatchWithSlowTransfersConverges(t *testing.T) {
	syncfixture.SkipInShort(t)
	t.Parallel()

	for _, seed := range watchModelSeeds(t) {
		t.Run("seed="+strconv.FormatUint(seed, 10), func(t *testing.T) {
			t.Parallel()
			syncfixture.LogSeedReplayOnFailure(t, modelSeedEnv, seed)
			opts := watchModelOptions()
			opts.slow = true
			runModelScenarioWith(t, seed, opts)
		})
	}
}

// Validates: R-6.10.25
//
// An empty file may stay only when an upload has made it, its content did not
// follow, and the user of OneDrive has renamed it.
func TestModelRun_AllowsAPlaceholderThatTheUserRenamed(t *testing.T) {
	t.Parallel()

	remote := newEvidenceRemote()
	run := &modelRun{t: t, remote: remote, harness: &syncHarness{}}
	remote.addFolder("folder", scenarioRootID, "folder")
	for name, content := range map[string]string{"stays": "", "unfilled": "", "filled": "x", "of the user's": ""} {
		remote.addFile(t, name, scenarioRootID, name, content)
	}
	for _, name := range []string{"folder", "stays", "unfilled", "filled"} {
		remote.uploadBegunLocked(name)
	}
	for _, name := range []string{"folder", "unfilled", "filled", "of the user's"} {
		_, done := run.longEditThere(&syncfixture.ModelEdit{Kind: syncfixture.ModelOpMove, Path: name, To: name + "-renamed"})
		require.True(t, done)
	}
	assert.Equal(t, map[string]bool{"unfilled": true}, run.harness.placeholdersWithoutIntent)
}

// Validates: R-6.10.25
//
// What the user made of an allowed empty file is known after the edits of every
// batch, whether a watch or a one-shot run syncs them.
func TestModelRun_EveryBatchRecordsTheCopiesOfAPlaceholder(t *testing.T) {
	t.Parallel()

	h := newSyncHarness(t, newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)))
	h.placeholdersWithoutIntent = map[string]bool{"lost": true}
	run := &modelRun{
		t: t, rng: rand.New(rand.NewPCG(1, 1)), remote: h.remote, syncRoot: h.syncRoot, harness: h, //nolint:gosec // deterministic test RNG
		clock: newModelClock(1), noWipe: true,
	}
	for _, name := range []string{"one", "two", "three", "four"} {
		require.NoError(t, os.WriteFile(filepath.Join(h.syncRoot, name), nil, 0o600))
	}
	run.applyBatchEdits("batch 1")
	assert.NotEmpty(t, h.copiedPlaceholders)
}

// slowness is how long each transfer of a run takes: half of them no time.
type slowness struct {
	mu  stdsync.Mutex // guards rng
	rng *rand.Rand
}

func newSlowness(seed uint64) *slowness {
	return &slowness{rng: rand.New(rand.NewPCG(seed^0x3c6ef372fe94f82b, seed))} //nolint:gosec // deterministic test RNG
}

func (s *slowness) wait(ctx context.Context) error {
	s.mu.Lock()
	takes := time.Duration(s.rng.Int64N(int64(2 * modelSlowMost)))
	s.mu.Unlock()
	if takes > modelSlowMost {
		return nil
	}

	return waitFor(ctx, takes)
}

func waitFor(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("a slow transfer: %w", ctx.Err())
	}
}

// errTwoNames ends an edit of a file that has a second name, whose other path the
// edit would not tell of.
var errTwoNames = errors.New("the file has two names")

// longFileEdits makes and edits long files on both sides while the watch
// transfers them, and adds that to the batch's edits. A delete or an edit takes
// with it the content that the user saw there, whichever edit wrote it and
// wherever the file has moved since, so that content need not survive.
func (r *modelRun) longFileEdits(label string, edits []syncfixture.ModelEdit) []syncfixture.ModelEdit {
	for range modelSlowEdits {
		require.NoError(r.t, waitFor(r.t.Context(), time.Duration(r.rng.Int64N(int64(modelSlowEditGap)))))
		side := []string{syncfixture.ModelLocalSide, syncfixture.ModelRemoteSide}[r.rng.IntN(2)]
		edit, gone := r.longFileEdit(side)
		if edit.Kind == "" {
			continue
		}
		r.logf("%s: %s %s %s %s during transfers", label, edit.Side, edit.Kind, edit.Path, edit.To)
		for i := range edits {
			if gone[edits[i].Content] {
				edits[i].Content = ""
			}
		}
		edits = append(edits, edit)
	}

	return edits
}

// longFileEdit makes one edit on side and says which contents went with it. An
// edit that finds the sync got there first is none.
func (r *modelRun) longFileEdit(side string) (syncfixture.ModelEdit, map[string]bool) {
	tree := r.remote.tree()
	if side == syncfixture.ModelLocalSide {
		var ok bool
		if tree, ok = r.liveLocalTree(); !ok {
			return syncfixture.ModelEdit{}, nil
		}
	}
	long := slices.DeleteFunc(slices.Sorted(maps.Keys(tree)), func(p string) bool {
		return !strings.HasPrefix(p, modelLongPrefix) || strings.HasSuffix(p, ".partial")
	})
	edit := r.nextLongEdit(side, tree, long)
	makeEdit := r.longEditThere
	if side == syncfixture.ModelLocalSide {
		makeEdit = r.longEditHere
	}
	gone, done := makeEdit(&edit)
	if !done {
		return syncfixture.ModelEdit{}, nil
	}

	return edit, gone
}

// nextLongEdit picks an edit of one of the long files and folders of tree.
func (r *modelRun) nextLongEdit(side string, tree map[string]string, long []string) syncfixture.ModelEdit {
	r.newFiles++
	fresh := modelLongPrefix + strconv.Itoa(r.newFiles)
	content := r.nextContent(side)
	at := ""
	if len(long) > 0 {
		at = r.pick(long)
	}
	isFolder := tree[at] == syncfixture.ModelFolderSentinel
	edit := syncfixture.ModelEdit{Side: side, Path: at}
	switch kind := r.rng.IntN(6); {
	case at == "" || kind == 0:
		edit.Kind, edit.Path, edit.Content = syncfixture.ModelOpCreateFile, fresh, content
		if at != "" && isFolder {
			edit.Path = at + "/" + fresh
		}
	case kind == 1:
		edit.Kind, edit.Path = syncfixture.ModelOpMakeFolder, fresh
	case kind == 2 && !isFolder:
		edit.Kind, edit.Content = syncfixture.ModelOpEditFile, content
	case kind == 3:
		edit.Kind = syncfixture.ModelOpDelete
	default:
		edit.Kind, edit.To = syncfixture.ModelOpMove, fresh
		if folders := slices.DeleteFunc(long, func(p string) bool {
			return tree[p] != syncfixture.ModelFolderSentinel || p == at || strings.HasPrefix(p, at+"/")
		}); len(folders) > 0 && r.rng.IntN(2) == 0 {
			edit.To = r.pick(folders) + "/" + fresh
		}
	}

	return edit
}

// noteContents puts what the files at a path hold into contents.
func noteContents(at string, contents map[string]bool) error {
	return filepath.WalkDir(at, func(p string, d fs.DirEntry, err error) error { //nolint:wrapcheck // any error ends the edit
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("look at what goes: %w", err)
		}
		if stat, ok := info.Sys().(*syscall.Stat_t); ok && stat.Nlink > 1 {
			return errTwoNames
		}
		had, err := os.ReadFile(p) //nolint:gosec // test reads its own temp tree
		if err != nil {
			return fmt.Errorf("read what goes: %w", err)
		}
		contents[string(had)] = true

		return nil
	})
}

// Validates: R-6.10.25
//
// No moment of a save shows an empty file: a sync that met one would rightly keep it.
func TestModelRun_ALongFileIsNeverEmpty(t *testing.T) {
	t.Parallel()

	run := &modelRun{t: t, syncRoot: filepath.Join(t.TempDir(), "sync")}
	require.NoError(t, os.Mkdir(run.syncRoot, 0o700))
	at := filepath.Join(run.syncRoot, "file")
	var ended atomic.Bool
	empty := make(chan bool, 1)
	go func() {
		met := false
		for !ended.Load() {
			content, err := os.ReadFile(at) //nolint:gosec // test reads its own temp tree
			met = met || err == nil && len(content) == 0
		}
		empty <- met
	}()
	for range 300 {
		for _, edit := range []syncfixture.ModelEdit{
			{Kind: syncfixture.ModelOpCreateFile, Path: "file", Content: "a long one"},
			{Kind: syncfixture.ModelOpEditFile, Path: "file", Content: "short"},
			{Kind: syncfixture.ModelOpDelete, Path: "file"},
		} {
			_, done := run.longEditHere(&edit)
			assert.True(t, done)
		}
	}
	ended.Store(true)
	assert.False(t, <-empty)
}

// Validates: R-6.10.25
//
// The user deletes a folder that a download is just arriving in.
func TestModelRun_ADeleteHereTakesWhatArrivesMeanwhile(t *testing.T) {
	t.Parallel()

	run := &modelRun{t: t, syncRoot: t.TempDir()}
	folder := filepath.Join(run.syncRoot, "folder")
	for range 300 {
		require.NoError(t, os.Mkdir(folder, 0o700))
		arrived := make(chan struct{})
		go func() {
			defer close(arrived)
			for i := range 50 {
				if os.WriteFile(filepath.Join(folder, strconv.Itoa(i)), nil, 0o600) != nil {
					return // the folder is gone
				}
			}
		}()
		for done := false; !done; {
			_, done = run.longEditHere(&syncfixture.ModelEdit{Kind: syncfixture.ModelOpDelete, Path: "folder"})
		}
		<-arrived
		require.NoDirExists(t, folder)
	}
}

// saveInPlace saves into the file at a path with one write, which leaves nothing
// of a longer content before it: the new one is filled up with spaces.
func saveInPlace(at string, edit *syncfixture.ModelEdit) error {
	file, err := os.OpenFile(at, os.O_WRONLY, 0) //nolint:gosec // test writes into its own temp tree
	if err != nil {
		return fmt.Errorf("open the file to save: %w", err)
	}
	info, err := file.Stat()
	if err == nil {
		edit.Content += strings.Repeat(" ", max(0, int(info.Size())-len(edit.Content)))
		_, err = file.WriteString(edit.Content)
	}

	return errors.Join(err, file.Close())
}

func (r *modelRun) longEditHere(edit *syncfixture.ModelEdit) (gone map[string]bool, done bool) {
	at := filepath.Join(r.syncRoot, filepath.FromSlash(edit.Path))
	gone = map[string]bool{}
	if edit.Kind == syncfixture.ModelOpDelete || edit.Kind == syncfixture.ModelOpEditFile {
		if noteContents(at, gone) != nil {
			return nil, false
		}
	}
	var err error
	switch edit.Kind {
	case syncfixture.ModelOpCreateFile:
		outside := filepath.Join(filepath.Dir(r.syncRoot), "saved-by-the-user")
		require.NoError(r.t, os.WriteFile(outside, []byte(edit.Content), 0o600))
		err = os.Rename(outside, at)
	case syncfixture.ModelOpEditFile:
		err = saveInPlace(at, edit)
	case syncfixture.ModelOpMakeFolder:
		err = os.Mkdir(at, 0o700)
	case syncfixture.ModelOpDelete:
		err = os.RemoveAll(at)
		for errors.Is(err, syscall.ENOTEMPTY) { // a download arrived in it meanwhile
			if err = noteContents(at, gone); err == nil || errors.Is(err, fs.ErrNotExist) {
				err = os.RemoveAll(at)
			}
		}
	case syncfixture.ModelOpMove:
		err = os.Rename(at, filepath.Join(r.syncRoot, filepath.FromSlash(edit.To)))
	}
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false
	}
	require.NoError(r.t, err, fmt.Sprint(edit))

	return gone, true
}

func (r *modelRun) longEditThere(edit *syncfixture.ModelEdit) (gone map[string]bool, done bool) {
	remote := r.remote
	remote.mu.Lock()
	defer remote.mu.Unlock()
	tree := remote.treeLocked()
	gone = map[string]bool{}
	item, found := remote.itemAt(edit.Path)
	switch edit.Kind {
	case syncfixture.ModelOpCreateFile, syncfixture.ModelOpMakeFolder:
		in, there := remote.folderFor(edit.Path)
		if found || !there {
			return nil, false
		}
		id := remote.nextID("theirs", in, path.Base(edit.Path))
		if edit.Kind == syncfixture.ModelOpMakeFolder {
			remote.addFolder(id, in, path.Base(edit.Path))
		} else {
			remote.addFile(r.t, id, in, path.Base(edit.Path), edit.Content)
		}

		return gone, true
	}
	if !found {
		return nil, false
	}
	switch edit.Kind {
	case syncfixture.ModelOpEditFile:
		if item.IsFolder {
			return nil, false
		}
		gone[tree[edit.Path]] = true
		remote.setContent(r.t, item.ID, edit.Content)
	case syncfixture.ModelOpDelete:
		for p, content := range tree {
			if p == edit.Path || strings.HasPrefix(p, edit.Path+"/") {
				gone[content] = true
			}
		}
		remote.remove(item.ID)
	case syncfixture.ModelOpMove:
		to, there := remote.folderFor(edit.To)
		if !there || remote.isSelfOrDescendant(to, item.ID) {
			return nil, false
		}
		remote.moveLocked(item.ID, to, path.Base(edit.To))
		r.allowRenamedPlaceholder(item)
	}

	return gone, true
}

// allowRenamedPlaceholder lets an item stay that an upload has made and not filled, and
// that the user renames now. When that upload fails, or has already, it takes the item
// back only as it made it: with its eTag, or, when the answer that told of the item was
// lost, by its name. The user has changed both, so sync cannot tell the item from an
// empty file of theirs, and must not delete it. An upload that ends well fills it, and
// nothing empty is left to allow. The content is safe: it goes up as another file.
func (r *modelRun) allowRenamedPlaceholder(item *graph.Item) {
	if !r.remote.begunUploads[item.ID] || r.remote.contents[item.ID] != "" || item.IsFolder {
		return
	}
	if r.harness.placeholdersWithoutIntent == nil {
		r.harness.placeholdersWithoutIntent = map[string]bool{}
	}
	r.harness.placeholdersWithoutIntent[item.ID] = true
}

// folderFor is the ID of the folder that a path is in, under the lock.
func (r *moveScenarioRemote) folderFor(p string) (string, bool) {
	if path.Dir(p) == "." {
		return scenarioRootID, true
	}
	folder, found := r.itemAt(path.Dir(p))
	if !found || !folder.IsFolder {
		return "", false
	}

	return folder.ID, true
}
