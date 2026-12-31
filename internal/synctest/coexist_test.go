package synctest

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// failuresTold is a test that fails, for a check of the check.
type failuresTold []string

func (f *failuresTold) Errorf(format string, args ...any) {
	*f = append(*f, fmt.Sprintf(format, args...))
}

// Validates: R-6.10.31
//
// Two names in one folder that a Mac takes for one fail the test once, whichever way the folder
// is listed. Names that only OneDrive takes for one, and one name in two folders, do not.
func TestFailOnTwins_FailsATestThatHasTwoNamesAMacTakesForOne(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		files []string
		fails bool
	}{
		"in another case":                {files: []string{"d/k", "d/K"}, fails: true},
		"in other bytes":                 {files: []string{"d/\u00e9", "d/e\u0301"}, fails: true},
		"a letter that folds to two":     {files: []string{"d/straße", "d/STRASSE"}, fails: true},
		"two folders":                    {files: []string{"d/sub/a", "d/Sub/b"}, fails: true},
		"an emoji, which a Mac tells":    {files: []string{"d/k", "d/k" + Emoji}},
		"the same name in other folders": {files: []string{"d/k", "e/K"}},
	} {
		for way, list := range map[string]func(t *testing.T, tree *synctree.Root){
			"ReadDir": func(t *testing.T, tree *synctree.Root) {
				t.Helper()
				_, err := tree.ReadDir("d")
				require.NoError(t, err)
			},
			"ReadFolder": func(t *testing.T, tree *synctree.Root) {
				t.Helper()
				_, _, err := tree.ReadFolder("d")
				require.NoError(t, err)
			},
			"WalkDir": func(t *testing.T, tree *synctree.Root) {
				t.Helper()
				require.NoError(t, tree.WalkDir(func(_ string, _ os.DirEntry, err error) error { return err }))
			},
		} {
			t.Run(name+"/"+way, func(t *testing.T) {
				t.Parallel()

				dir, failed := t.TempDir(), &failuresTold{}
				for _, file := range tc.files {
					at := filepath.Join(dir, filepath.FromSlash(file))
					require.NoError(t, os.MkdirAll(filepath.Dir(at), 0o700))
					require.NoError(t, os.WriteFile(at, []byte(file), 0o600))
				}
				if held, err := os.ReadDir(filepath.Join(dir, "d")); err == nil && tc.fails && len(held) == 1 {
					t.Skip("this volume takes the two names for one")
				}
				tree, err := synctree.Open(dir)
				require.NoError(t, err)
				tree = tree.Interpose((&twinCheck{t: failed, test: t.Name()}).wrap)
				list(t, tree)
				list(t, tree)

				if !tc.fails {
					assert.Empty(t, *failed)
					return
				}
				require.Len(t, *failed, 1, "%v", *failed)
				assert.Contains(t, (*failed)[0], `in "d"`)
			})
		}
	}
}

// Validates: R-6.10.31
//
// A test that asked NamesCoexist holds such names on purpose, and so do the tests that are a
// part of it; the one that it is a part of, and its neighbors, have not asked.
func TestFailOnTwins_LetsATestThatAskedNamesCoexist(t *testing.T) {
	t.Parallel()

	t.Run("asked", func(t *testing.T) {
		NamesCoexist(t, "k", "K")
		assert.True(t, hasAskedNamesCoexist(t.Name()))
		assert.True(t, hasAskedNamesCoexist(t.Name()+"/part/of it"))
	})
	t.Run("asked not", func(t *testing.T) {
		assert.False(t, hasAskedNamesCoexist(t.Name()))
	})
	assert.False(t, hasAskedNamesCoexist(t.Name()))
}

// Validates: R-2.4.6, R-6.10.31
//
// So do two in a folder that a followed link leads to, which is read as the sync folder is.
func TestFailOnTwins_SeesWhatAFollowedLinkLeadsTo(t *testing.T) {
	t.Parallel()
	SkipUnlessNamesCoexist(t, "k", "K")

	dir, elsewhere, failed := t.TempDir(), t.TempDir(), &failuresTold{}
	require.NoError(t, os.Symlink(elsewhere, filepath.Join(dir, "link")))
	for _, name := range []string{"k", "K"} {
		require.NoError(t, os.WriteFile(filepath.Join(elsewhere, name), nil, 0o600))
	}
	tree, err := synctree.Open(dir)
	require.NoError(t, err)
	folder, err := tree.Interpose((&twinCheck{t: failed, test: "a test that has not asked"}).wrap).Folder()
	require.NoError(t, err)
	behind, err := folder.Enter("link", true)
	require.NoError(t, err)

	_, err = behind.ReadDir()

	require.NoError(t, err)
	assert.Len(t, *failed, 1, "%v", *failed)
}
