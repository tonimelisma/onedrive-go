package syncexec

import (
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// caseVariantRenameKeepsTheOldSpelling answers a rename onto a case variant
// of its own name as done and leaves the old spelling, as a case-insensitive
// volume that takes a spelling-only rename as a no-op does, so the rename
// goes through a temporary sibling.
type caseVariantRenameKeepsTheOldSpelling struct {
	synctree.Handle
}

func (h caseVariantRenameKeepsTheOldSpelling) Rename(oldname, newname string) error {
	if oldname != newname && strings.EqualFold(oldname, newname) {
		return nil
	}

	return h.Handle.Rename(oldname, newname) //nolint:wrapcheck // passes the wrapped handle's answer through
}

// listingHidesName is caseVariantRenameKeepsTheOldSpelling whose folder
// listings leave out every entry called hidden. With hidden a hard link of
// the entry under another spelling, the sync tree reads as a volume that
// folds case: a lstat of either spelling finds the entry, a no-replace
// rename onto the other spelling finds it taken, a plain one changes
// nothing, and a listing holds the old spelling only.
type listingHidesName struct {
	caseVariantRenameKeepsTheOldSpelling
	hidden string
}

func (h listingHidesName) FS() fs.FS {
	return listingWithoutName{FS: h.Handle.FS(), hidden: h.hidden}
}

// listingWithoutName is a filesystem view whose folder listings leave out
// every entry called hidden.
type listingWithoutName struct {
	fs.FS
	hidden string
}

func (f listingWithoutName) ReadDir(name string) ([]fs.DirEntry, error) {
	entries, err := fs.ReadDir(f.FS, name)

	return slices.DeleteFunc(entries, func(entry fs.DirEntry) bool { return entry.Name() == f.hidden }), err
}

// Validates: R-2.12.4, R-6.4.8
//
// A spelling-only move on a volume that folds case renames through a
// temporary sibling, and when its second step finds the new spelling taken
// the entry is put back and the move is a plain failure of the rename, not a
// destination taken before the move: the precondition that a replan would
// check again did not change, the rename failed half way.
func TestExecutor_LocalMove_SpellingRenameWhoseSecondStepFindsTheNameTakenFails(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessNamesCoexist(t, "Notes.txt", "notes.txt")

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "Notes.txt", "content")
	require.NoError(t, os.Link(filepath.Join(syncRoot, "Notes.txt"), filepath.Join(syncRoot, "notes.txt")))
	e.syncTree = e.syncTree.Interpose(func(h synctree.Handle) synctree.Handle {
		return listingHidesName{caseVariantRenameKeepsTheOldSpelling: caseVariantRenameKeepsTheOldSpelling{Handle: h}, hidden: "notes.txt"}
	})

	o := e.ExecuteMove(t.Context(), (&ActionForTest{
		Type: syncdomain.ActionLocalMove, Path: "notes.txt", OldPath: "Notes.txt",
	}).Work())

	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, synctree.ErrTargetExists)
	require.NotErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
	require.ErrorContains(t, o.Err, "renaming Notes.txt -> notes.txt")
	requireExecFileContent(t, syncRoot, "Notes.txt", "content")
	assert.ElementsMatch(t, []string{"Notes.txt", "notes.txt"}, syncfixture.LocalNames(t, syncRoot), "the entry is back under its old spelling")
}

// Validates: R-2.12.4, R-6.4.8
//
// A spelling-only rename onto a new spelling that names another file, on a
// volume that tells the spellings apart, replaces nothing: the no-replace
// rename finds the name taken, the two names are found to hold different
// files, so no plain rename follows, both files keep their content, and the
// move ends as a destination taken before it, which replans it.
func TestExecutor_RenameLocal_SpellingRenameOntoAnotherFileKeepsBoth(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessNamesCoexist(t, "Plan.txt", "plan.txt")

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "Plan.txt", "moving\n")
	syncfixture.WriteExecTestFile(t, syncRoot, "plan.txt", "another file\n")

	err := e.renameLocal(t.Context(), spellingMove("Plan.txt", "plan.txt"), "Plan.txt", "plan.txt", true)

	require.ErrorIs(t, err, syncdomain.ErrActionPreconditionChanged)
	require.ErrorIs(t, err, synctree.ErrTargetExists)
	requireExecFileContent(t, syncRoot, "Plan.txt", "moving\n")
	requireExecFileContent(t, syncRoot, "plan.txt", "another file\n")
	assert.ElementsMatch(t, []string{"Plan.txt", "plan.txt"}, syncfixture.LocalNames(t, syncRoot))
}

// Validates: R-2.12.4, R-6.4.8
//
// A spelling-only rename that left the old spelling in its folder, as a
// volume that takes it as a no-op does, goes on through a temporary sibling;
// when the sibling reached the new spelling but could not be removed, the
// rename happened: respellLocal returns no error, the entry is at its new
// spelling, and a warning says a name it was renamed from is left.
func TestExecutor_RenameLocal_SpellingRenameThatLeavesItsTemporaryNameIsDone(t *testing.T) {
	t.Parallel()
	synctest.SkipWithoutHardLinks(t)

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	capture, logger := synctest.NewLogCapture()
	e.logger = logger
	const temporary = "docs.swap-1.txt"
	e.syncTree = e.syncTree.WithoutNoReplaceFlagAndUnremovableNameForTest(temporary)
	syncfixture.WriteExecTestFile(t, syncRoot, "Docs.txt", "content")

	work := spellingMove("Docs.txt", "docs.txt")
	require.NoError(t, e.respellLocal(t.Context(), work, "docs.txt"))
	requireExecFileContent(t, syncRoot, "docs.txt", "content")
	requireExecFileContent(t, syncRoot, temporary, "content")
	assert.ElementsMatch(t, []string{"docs.txt", temporary}, syncfixture.LocalNames(t, syncRoot))
	warnings := capture.AtLeast(slog.LevelWarn)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].Message, "could not remove a name it was renamed from")
	require.NotNil(t, work.nameLeft)
	assert.Equal(t, temporary, work.nameLeft.Name, "the next sync takes the name for the file's second one")
}

func spellingMove(from, to string) *StepWork {
	return (&ActionForTest{Type: syncdomain.ActionLocalMove, Path: to, OldPath: from}).Work()
}

// Validates: R-2.12.3, R-2.12.4
//
// The spelling a folder holds for a name is the entry spelled so, else the
// only entry OneDrive treats as that name; two such entries and none spelled
// so are an error naming the folder, and neither is renamed onto the name.
func TestExecutor_StoredNameSpelling_TwoKeyEqualEntriesAreAnError(t *testing.T) {
	t.Parallel()
	syncfixture.SkipUnlessNamesCoexist(t, "Docs.txt", "DOCS.txt")

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "Docs.txt", "first")

	stored, err := e.storedNameSpelling("docs.txt")
	require.NoError(t, err)
	assert.Equal(t, "Docs.txt", stored, "the one entry of the name")

	syncfixture.WriteExecTestFile(t, syncRoot, "DOCS.txt", "second")
	_, err = e.storedNameSpelling("docs.txt")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "holds more than one entry OneDrive treats as that name")
	require.NotErrorIs(t, err, syncdomain.ErrActionPreconditionChanged, "a collision the user sees, not a replan")

	require.Error(t, e.respellLocal(t.Context(), spellingMove("Docs.txt", "docs.txt"), "docs.txt"))
	requireExecFileContent(t, syncRoot, "Docs.txt", "first")
	requireExecFileContent(t, syncRoot, "DOCS.txt", "second")
	assert.ElementsMatch(t, []string{"Docs.txt", "DOCS.txt"}, syncfixture.LocalNames(t, syncRoot))

	syncfixture.WriteExecTestFile(t, syncRoot, "docs.txt", "exact")
	stored, err = e.storedNameSpelling("docs.txt")
	require.NoError(t, err)
	assert.Equal(t, "docs.txt", stored, "the entry spelled so wins over the others")
}

// Validates: R-2.13.2
//
// A folder holding two entries of a path's stored form (its NFC and NFD
// spellings, which a byte-exact filesystem keeps apart) holds the name: the
// answer stays "exists", and one entry alone is found by either spelling.
func TestExecutor_ExactLocalPathExists_TwoEntriesOfOneStoredForm(t *testing.T) {
	t.Parallel()
	const (
		nfc = "caf\u00e9.txt"  // LATIN SMALL LETTER E WITH ACUTE
		nfd = "cafe\u0301.txt" // e and COMBINING ACUTE ACCENT
	)
	syncfixture.SkipUnlessNamesCoexist(t, nfc, nfd)

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)

	assert.False(t, e.exactLocalPathExists(nfc), "no entry")
	syncfixture.WriteExecTestFile(t, syncRoot, nfd, "decomposed")
	assert.True(t, e.exactLocalPathExists(nfc), "the NFD entry holds the NFC path")
	assert.False(t, e.exactLocalPathExists("CAF\u00c9.txt"), "another stored form is another name here")
	syncfixture.WriteExecTestFile(t, syncRoot, nfc, "composed")
	assert.True(t, e.exactLocalPathExists(nfc), "two entries of the stored form")
}

// Validates: R-2.8.10, R-2.13.2
//
// What lies in a folder respelled here is not the entry a path below the old
// spelling names. A filesystem that folds case finds it there all the same,
// and the deletes planned below the old spelling found their files back on
// every pass (model test seed 360174).
func TestExecutor_ExactLocalPathExists_BelowAFolderInAnotherCase(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "top/F/sub/in.txt", "in")

	assert.True(t, e.exactLocalPathExists("top/F/sub/in.txt"), "the entry as it is spelled")
	assert.False(t, e.exactLocalPathExists("top/f/sub/in.txt"), "a folder on the way is spelled otherwise")
	assert.False(t, e.exactLocalPathExists("top/F/sub/IN.txt"), "the name itself is spelled otherwise")
}

// The temporary name is one nothing has, no longer than a name may be, and
// keeps the extension, by which a content filter may go.
//
// Validates: R-2.12.8
func TestExecutor_FreeNameBeside(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, want string }{
		{name: "docs/A.txt", want: "docs/A.swap-1.txt"},
		{name: "docs/taken.txt", want: "docs/taken.swap-2.txt"},
		{name: "Photos", want: "Photos.swap-1"},
		{name: ".env", want: ".swap-1.env"},
		{name: strings.Repeat("a", 251) + ".txt", want: strings.Repeat("a", 244) + ".swap-1.txt"},
		{name: "a." + strings.Repeat("e", 250), want: "a." + strings.Repeat("e", 246) + ".swap-1"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			t.Parallel()

			cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			syncfixture.WriteExecTestFile(t, syncRoot, "docs/taken.swap-1.txt", "the user's")

			free, err := NewExecution(cfg).freeNameBeside(tc.name)

			require.NoError(t, err)
			assert.Equal(t, tc.want, free)
		})
	}
}
