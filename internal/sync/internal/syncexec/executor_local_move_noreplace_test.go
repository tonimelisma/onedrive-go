package syncexec

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// localMoveEntry is what a local move of these tests moves: a file a.txt to
// b.txt, or a folder a, holding child.txt, to b.
type localMoveEntry struct {
	name     string
	src, dst string
	itemType syncdomain.ItemType
}

func localMoveEntries() []localMoveEntry {
	return []localMoveEntry{
		{name: "a file", src: "a.txt", dst: "b.txt", itemType: syncdomain.ItemTypeFile},
		{name: "a folder", src: "a", dst: "b", itemType: syncdomain.ItemTypeFolder},
	}
}

// create makes the entry at its source in syncRoot.
func (m localMoveEntry) create(t *testing.T, syncRoot string) {
	t.Helper()

	if m.itemType == syncdomain.ItemTypeFile {
		syncfixture.WriteExecTestFile(t, syncRoot, m.src, "moving\n")
		return
	}
	syncfixture.WriteExecTestFile(t, syncRoot, filepath.Join(m.src, "child.txt"), "moving\n")
}

// requireAtSource asserts that the entry is still at its source, as made.
func (m localMoveEntry) requireAtSource(t *testing.T, syncRoot string) {
	t.Helper()

	if m.itemType == syncdomain.ItemTypeFile {
		requireExecFileContent(t, syncRoot, m.src, "moving\n")
		return
	}
	requireExecFileContent(t, syncRoot, filepath.Join(m.src, "child.txt"), "moving\n")
}

// Validates: R-6.4.8, R-2.17.9
//
// A local move never replaces what it did not expect at its destination: an
// entry that takes the destination after the precondition found it free is
// kept, the moved entry stays at its source, and the move ends as a stale
// precondition, which replans it. The precondition misses the entry through
// a sync tree whose lstat of the destination answers ENOENT, the state a
// check sees when the name is taken right after it. An empty folder is what
// a plain rename of a folder would replace. A folder is refused by the
// system's no-replace flag, and where the system has none, by the check of
// the destination on its folder's descriptor that the rename makes. A move
// to another spelling of the same name is refused the same way on a volume
// that tells the spellings apart (and skipped where it cannot hold both).
func TestExecutor_LocalMove_DestinationTakenAfterTheCheckIsKept(t *testing.T) {
	t.Parallel()

	entries := append(localMoveEntries(),
		localMoveEntry{name: "a file to another spelling", src: "Report.txt", dst: "report.txt", itemType: syncdomain.ItemTypeFile},
		localMoveEntry{name: "a folder to another spelling", src: "Docs", dst: "docs", itemType: syncdomain.ItemTypeFolder},
	)
	for _, entry := range entries {
		t.Run(entry.name, func(t *testing.T) {
			t.Parallel()
			if isLocalSpellingOnlyMove(entry.src, entry.dst) {
				syncfixture.SkipUnlessNamesCoexist(t, entry.src, entry.dst)
			}

			cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			e := NewExecution(cfg)
			entry.create(t, syncRoot)
			if entry.itemType == syncdomain.ItemTypeFile {
				syncfixture.WriteExecTestFile(t, syncRoot, entry.dst, "appeared\n")
			} else {
				require.NoError(t, os.Mkdir(filepath.Join(syncRoot, entry.dst), 0o700))
			}
			shim := synctest.NewErrnoShim(synctest.ErrnoRule{Op: synctest.FSOpStat, Path: entry.dst, Errno: syscall.ENOENT})
			e.syncTree = e.syncTree.Interpose(shim.Wrap)

			o := e.ExecuteMove(t.Context(), (&ActionForTest{
				Type: syncdomain.ActionLocalMove, Path: entry.dst, OldPath: entry.src,
				Local: &HereForTest{ItemType: entry.itemType},
			}).Work())

			syncfixture.RequireOutcomeFailure(t, &o)
			require.ErrorIs(t, o.Error, syncdomain.ErrActionPreconditionChanged)
			require.ErrorIs(t, o.Error, synctree.ErrTargetExists)
			entry.requireAtSource(t, syncRoot)
			if entry.itemType == syncdomain.ItemTypeFile {
				requireExecFileContent(t, syncRoot, entry.dst, "appeared\n")
			} else {
				dstEntries, err := os.ReadDir(filepath.Join(syncRoot, entry.dst))
				require.NoError(t, err)
				assert.Empty(t, dstEntries, "nothing was moved onto the folder")
			}
		})
	}
}

// Validates: R-6.4.8
//
// A local move whose rename placed the file at its destination but could not
// remove the old name (a system without the no-replace flag, where the file
// is linked and then unlinked) happened: it succeeds and records the move
// from the old name to the new one, the destination holds the file, the old
// name is left as a second name of that same file, and a warning names the
// move.
func TestExecutor_LocalMove_OldNameThatCannotBeRemovedIsAMoveThatHappened(t *testing.T) {
	t.Parallel()
	synctest.SkipWithoutHardLinks(t)

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	capture, logger := synctest.NewLogCapture()
	e.logger = logger
	e.syncTree = e.syncTree.WithoutNoReplaceFlagAndUnremovableNameForTest("a.txt")
	notes := &noteCounter{}
	e.records = notes
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "moving\n")
	moving := syncfixture.EntryIdentity(t, filepath.Join(syncRoot, "a.txt"))

	o := e.ExecuteMove(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionLocalMove, Path: "b.txt", OldPath: "a.txt",
	}).Work())

	syncfixture.RequireOutcomeSuccess(t, &o)
	assert.Equal(t, syncdomain.ActionLocalMove, o.Action)
	assert.Equal(t, "b.txt", o.Path)
	requireExecFileContent(t, syncRoot, "b.txt", "moving\n")
	assert.Equal(t, moving, syncfixture.EntryIdentity(t, filepath.Join(syncRoot, "b.txt")))
	assert.Equal(t, moving, syncfixture.EntryIdentity(t, filepath.Join(syncRoot, "a.txt")), "the old name is a second name of the moved file")
	warnings := capture.AtLeast(slog.LevelWarn)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].Message, "Moved b.txt, but could not remove the name a.txt it was moved from")
	assert.Equal(t, 1, notes.written)
	assert.Zero(t, notes.takenBack, "the move's intent outlives it, so the old name is its known leftover and never uploaded")
}

// noteCounter counts the notes written of steps and taken back.
type noteCounter struct {
	NoRecordsForTest

	written, takenBack int
}

func (c *noteCounter) NoteStep(_ context.Context, _ *syncdecide.Step, note *syncdecide.Begun) error {
	if note == nil {
		c.takenBack++
	} else {
		c.written++
	}

	return nil
}

// A local file move is noted before it renames, and the note taken back when the
// rename did not happen. A move refused before its rename has none, and
// neither do a folder's move and a spelling-only rename: neither can leave a
// second name.
//
// Validates: R-2.12.9
func TestExecutor_LocalMove_RecordsItsIntentAroundTheRename(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	notes := &noteCounter{}
	e.records = notes
	syncfixture.WriteExecTestFile(t, syncRoot, "a.txt", "moving\n")
	syncfixture.WriteExecTestFile(t, syncRoot, "taken.txt", "in the way\n")
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Folder"), 0o700))

	moved := e.ExecuteMove(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionLocalMove, Path: "b.txt", OldPath: "a.txt",
	}).Work())
	syncfixture.RequireOutcomeSuccess(t, &moved)
	refused := e.ExecuteMove(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionLocalMove, Path: "taken.txt", OldPath: "b.txt",
	}).Work())
	assert.False(t, refused.Success, "the destination is taken")
	folder := e.ExecuteMove(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionLocalMove, Path: "Moved", OldPath: "Folder",
		Local: &HereForTest{ItemType: syncdomain.ItemTypeFolder},
	}).Work())
	syncfixture.RequireOutcomeSuccess(t, &folder)

	assert.Equal(t, 1, notes.written, "the file move recorded its intent; the refused move stopped before its rename, the folder recorded none")
	assert.Zero(t, notes.takenBack, "the record of the finished step ends its note")

	syncfixture.WriteExecTestFile(t, syncRoot, "appeared.txt", "in the way\n")
	shim := synctest.NewErrnoShim(synctest.ErrnoRule{Op: synctest.FSOpStat, Path: "appeared.txt", Errno: syscall.ENOENT})
	e.syncTree = e.syncTree.Interpose(shim.Wrap)
	late := e.ExecuteMove(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionLocalMove, Path: "appeared.txt", OldPath: "b.txt",
	}).Work())
	require.ErrorIs(t, late.Error, synctree.ErrTargetExists)
	assert.Equal(t, 2, notes.written)
	assert.Equal(t, 1, notes.takenBack, "the rename did not happen, so nothing is left for its note")
}

// Validates: R-6.3.6, R-6.4.8
//
// The hash that checks the file a download is about to replace stops when the
// action's context ends instead of reading the whole file: with the context ended, the check fails with the context's error,
// even for a file that is still the version the plan saw.
func TestExecutor_Download_TargetHashStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "b.txt", "bravo\n")
	planned := plannedDestination(t, e, syncRoot, "b.txt")
	file, err := localpath.OpenRegular(filepath.Join(syncRoot, "b.txt"))
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, file.Close()) })
	info, err := file.Stat()
	require.NoError(t, err)
	ended, cancel := context.WithCancel(t.Context())
	cancel()

	verify := e.existingTargetVerifier(ended, (&ActionForTest{Type: syncdomain.ActionDownload, Path: "b.txt", Local: planned}).Work())

	require.ErrorIs(t, verify(file, info), context.Canceled)
}

// plannedDestination is the local state a plan saw of the file at rel.
func plannedDestination(t *testing.T, e *Executor, syncRoot, rel string) *HereForTest {
	t.Helper()

	hash, err := e.hashFile(t.Context(), filepath.Join(syncRoot, rel))
	require.NoError(t, err)
	info, err := os.Stat(filepath.Join(syncRoot, rel))
	require.NoError(t, err)

	return &HereForTest{ItemType: syncdomain.ItemTypeFile, Hash: hash, Size: info.Size()}
}

func requireExecFileContent(t *testing.T, syncRoot, rel, want string) {
	t.Helper()

	data, err := localpath.ReadFile(filepath.Join(syncRoot, rel))
	require.NoError(t, err)
	assert.Equal(t, want, string(data))
}
