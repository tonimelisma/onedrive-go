package synctest

import (
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Emoji after a name gives a second name that only OneDrive takes for the first one: it ignores
// an emoji in a name, and every volume tells the two apart.
const Emoji = "\U0001F600"

// NamesCoexist reports whether the test temp filesystem can hold two distinct
// files named a and b. Case-insensitive volumes fold differently (APFS also
// folds ß to ss), so tests probe the exact pair they need. A test that needs only
// names that OneDrive takes for one can do without (Emoji). A test that has not asked fails when
// a sync tree lists two such names in one folder (FailOnTwins).
func NamesCoexist(t *testing.T, a, b string) bool {
	t.Helper()

	askedNamesCoexist.Store(t.Name(), true)
	probe := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(probe, a), []byte("a"), probePerm))
	require.NoError(t, os.WriteFile(filepath.Join(probe, b), []byte("b"), probePerm))
	data, err := localpath.ReadFile(filepath.Join(probe, a))
	require.NoError(t, err)

	return string(data) == "a"
}

// SkipUnlessNamesCoexist skips a test whose scenario needs both a and b as
// separate local files, which a case-insensitive volume cannot hold.
func SkipUnlessNamesCoexist(t *testing.T, a, b string) {
	t.Helper()

	if !NamesCoexist(t, a, b) {
		t.Skipf("skipping: this filesystem cannot hold %q and %q as separate files", a, b)
	}
}

// askedNamesCoexist has the names of the tests that asked NamesCoexist.
//
//nolint:gochecknoglobals // a sync tree finds by its test's name what the test asked
var askedNamesCoexist sync.Map

// hasAskedNamesCoexist reports whether the test name, or one that it is a part of, asked
// NamesCoexist.
func hasAskedNamesCoexist(name string) bool {
	for ; ; name = name[:strings.LastIndex(name, "/")] {
		if _, asked := askedNamesCoexist.Load(name); asked {
			return true
		}
		if !strings.Contains(name, "/") {
			return false
		}
	}
}

// OpenSyncTree opens the sync tree of a test at dir, with FailOnTwins beneath it.
func OpenSyncTree(t *testing.T, dir string) *synctree.Root {
	t.Helper()

	tree, err := synctree.Open(dir)
	require.NoError(t, err)

	return tree.Interpose(FailOnTwins(t))
}

// RequireNoTwins reads all of the folder dir that can be read, and fails the test as FailOnTwins
// does. It is for a test whose engines are made by product code, where no wrapper reaches.
func RequireNoTwins(t *testing.T, dir string) {
	t.Helper()

	require.NoError(t, OpenSyncTree(t, dir).WalkDir(func(_ string, entry fs.DirEntry, err error) error {
		if err != nil && entry != nil && entry.IsDir() {
			return fs.SkipDir
		}

		return err
	}))
}

// FailOnTwins is a synctree.Root.Interpose function that fails t when a folder is listed that
// holds two names that a case-insensitive volume takes for one, as macOS does by default, unless
// the test has asked NamesCoexist. The test is another one there: its second name is the first
// one's entry. So it fails on every volume that holds both, and not on a Mac alone.
func FailOnTwins(t *testing.T) func(synctree.Handle) synctree.Handle {
	t.Helper()

	return (&twinCheck{t: t, test: t.Name()}).wrap
}

type twinCheck struct {
	t    assert.TestingT
	test string
	told sync.Map // the entries that the test has failed for
}

func (c *twinCheck) wrap(h synctree.Handle) synctree.Handle {
	return &twinHandle{Handle: h, check: c}
}

// see is told each name of the folder dir that a listing gives; seen is what it was told before.
func (c *twinCheck) see(dir string, seen map[string]string, entries []fs.DirEntry) {
	for _, entry := range entries {
		name := entry.Name()
		key := caseFold(name)
		twin, taken := seen[key]
		seen[key] = name
		if !taken || twin == name || hasAskedNamesCoexist(c.test) {
			continue
		}
		if _, told := c.told.LoadOrStore(path.Join(dir, key), true); !told {
			assert.Fail(c.t, "a Mac takes two names in one folder for one",
				"%q and %q in %q: add synctest.Emoji to one, so that only OneDrive takes it for the other, or ask synctest.NamesCoexist",
				twin, name, dir)
		}
	}
}

type twinHandle struct {
	synctree.Handle
	check *twinCheck
}

func (h *twinHandle) FS() fs.FS {
	return twinFS{FS: h.Handle.FS(), check: h.check}
}

// twinFS is the read side of the check. It offers only Open, so fs.ReadDir goes through it.
type twinFS struct {
	fs.FS
	check *twinCheck
}

func (f twinFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if dir, isDir := file.(fs.ReadDirFile); isDir && err == nil {
		return &twinDir{ReadDirFile: dir, name: name, check: f.check, seen: map[string]string{}}, nil
	}

	return file, err //nolint:wrapcheck // the shim stands in for the filesystem
}

type twinDir struct {
	fs.ReadDirFile
	name  string
	check *twinCheck
	seen  map[string]string
}

func (d *twinDir) ReadDir(n int) ([]fs.DirEntry, error) {
	entries, err := d.ReadDirFile.ReadDir(n)
	d.check.see(d.name, d.seen, entries)

	return entries, err //nolint:wrapcheck // the shim stands in for the filesystem
}
