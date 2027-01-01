package syncobserve

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.6, R-2.4.12, R-6.2.13
//
// forgetLink checks that the row at the path is that of a link to target, and takes that out of it.
func forgetLink(t *testing.T, rows []syncdomain.LocalStateRow, path, target string) {
	t.Helper()

	link := findRow(rows, path)
	require.NotNil(t, link)
	assert.Equal(t, synctree.Link(target), link.LocalLink)
	link.LocalLink = synctree.NoLink
}

// twinsTheVolumeHolds are files whose names a Mac takes for those of others in the tree.
func twinsTheVolumeHolds(t *testing.T) (files []string) {
	t.Helper()

	if synctest.NamesCoexist(t, "é", "e\u0301") {
		files = append(files, "e\u0301/i.txt")
	}
	if synctest.NamesCoexist(t, "plain.txt", "Plain.TXT") {
		files = append(files, "Plain.TXT")
	}

	return files
}

// A scan says the same of what is in a folder whether it reads the folder
// itself or comes to it through a link that it follows.
func TestFullScan_SaysTheSameOfATreeBehindALink(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads what is closed to others")
	}
	t.Parallel()

	content, linked, elsewhere := filepath.Join(t.TempDir(), "in"), t.TempDir(), t.TempDir()
	at := func(name string) string { return filepath.Join(content, "docs", filepath.FromSlash(name)) }
	for _, folder := range []string{"plain/below", "closed", "unlisted/below", "Shared/moved in/team", "left.tmp", "é"} {
		require.NoError(t, os.MkdirAll(at(folder), 0o700))
	}
	for _, file := range append(twinsTheVolumeHolds(t),
		"plain/a.txt", "plain/below/b.txt", "closed/c.txt", "unlisted/d.txt", "unlisted/below/e.txt", "Shared/f.txt", "Shared/.onedrive-go.0123456789abcdef.partial",
		"left.tmp/g.txt", "bad|name.txt", ".onedrive-go.0123456789abcdef.detach", "é/h.txt", "plain.txt",
	) {
		syncfixture.WriteTestFile(t, content, "docs/"+file, file)
	}
	require.NoError(t, syscall.Mkfifo(at("pipe"), 0o600))
	syncfixture.WriteTestFile(t, elsewhere, "j.txt", "j")
	require.NoError(t, os.Symlink(elsewhere, at("alias")))
	require.NoError(t, os.Symlink(at("plain"), at("again")))
	require.NoError(t, os.Symlink(at("plain"), at("plain/below/up")))
	require.NoError(t, os.Symlink(filepath.Join(elsewhere, "missing"), at("dangling")))
	require.NoError(t, os.Symlink(filepath.Join(content, "docs"), filepath.Join(linked, "docs")))
	require.NoError(t, os.Chmod(at("closed"), 0))
	require.NoError(t, os.Chmod(at("unlisted"), 0o400))
	t.Cleanup(func() {
		assert.NoError(t, os.Chmod(at("closed"), 0o700))   //nolint:gosec // a folder
		assert.NoError(t, os.Chmod(at("unlisted"), 0o700)) //nolint:gosec // a folder
	})
	team, err := syncfixture.MustOpenSyncTree(t, content).FolderIdentity("docs/Shared/moved in/team")
	require.NoError(t, err)

	scan := func(root string) (result ScanResult, watched []string) {
		watcher := newAddErrWatcher(nil, nil)
		obs := NewLocalObserver(&LocalObserverInputs{
			Synced:        syncfixture.EmptySyncedState(),
			Logger:        synctest.TestLogger(t),
			ContentFilter: syncdomain.ContentFilterConfig{FollowSymlinks: true, IgnoredPaths: []string{"*.tmp"}},
			ProtectedRoots: func() []syncshortcut.ProtectedRoot {
				return []syncshortcut.ProtectedRoot{{LocalPath: "docs/Shared", BindingID: "team", Identity: &team}}
			},
			Hooks: Hooks{HashFile: func(context.Context, string, func(context.Context) (string, error)) (string, error) { return "h", nil }},
		})
		obs.activeWatcher = watcher
		result, err = obs.FullScan(t.Context(), syncfixture.MustOpenSyncTree(t, root))
		require.NoError(t, err)

		watched = watcher.addedPaths()
		for i := range watched {
			watched[i], err = filepath.Rel(root, watched[i])
			require.NoError(t, err)
		}

		return result, watched
	}
	direct, watchedDirect := scan(content)
	behind, watchedBehind := scan(linked)

	require.NotNil(t, findRow(direct.Rows, "docs/plain/below/b.txt"))
	require.NotNil(t, findRow(direct.Rows, "docs/alias/j.txt"))
	forgetLink(t, behind.Rows, "docs", at("")) // that it is a link is said of the link alone
	forgetLink(t, behind.Changed, "docs", at(""))
	assert.Equal(t, synctree.Link(elsewhere), findRow(direct.Rows, "docs/alias").LocalLink)
	assert.Equal(t, direct.Rows, behind.Rows)
	assert.ElementsMatch(t, direct.Changed, behind.Changed)
	assert.ElementsMatch(t, direct.Skipped, behind.Skipped)
	assert.Equal(t, direct.SharedFolders, behind.SharedFolders)
	assert.Equal(t, direct.Partials, behind.Partials)
	assert.Equal(t, watchedDirect, watchedBehind)
	for _, unknown := range []string{"docs/closed", "docs/unlisted"} {
		boundary := findSkipped(direct.Skipped, unknown)
		require.NotNil(t, boundary, unknown)
		assert.True(t, boundary.BlocksReadBoundary, unknown)
	}
}
