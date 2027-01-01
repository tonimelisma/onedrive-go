package syncshortcut

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Validates: R-2.4.22
//
// A disk that keeps no birth times gives a new folder of the user's the number of a shared
// one that was deleted. Its name proves that it is the shared one only if sync gave it for
// that one: else what is in it would go to whoever shares the folder.
func TestProtectedRootOfDirectory_ANameLikeATemporaryOneProvesNothing(t *testing.T) {
	t.Parallel()

	red := &ShortcutRootRecord{BindingItemID: "red", State: ShortcutRootStateActive}
	blue := &ShortcutRootRecord{BindingItemID: "blue", State: ShortcutRootStateActive}
	for name, proven := range map[string]bool{
		red.TemporaryPlace(0).Name: true, blue.TemporaryPlace(0).Name: false,
		".shared-folder-set-aside-0": false, ".shared-folder-set-aside": false, "mine": false,
		red.TemporaryName(): true, red.TemporaryPlace(0).Name + " copy": false, red.TemporaryName() + "-old": false,
	} {
		at := filepath.Join(t.TempDir(), name)
		require.NoError(t, os.Mkdir(at, 0o700))
		info, err := os.Lstat(at)
		require.NoError(t, err)
		file, known := synctree.IdentityFromFileInfo(info)
		require.True(t, known)
		identity := file.OnFileSystemOf(at, name)
		identity.BirthTime = 0

		found, ok := ProtectedRootOfDirectory(name, at, info, []ProtectedRoot{{BindingID: "red", LocalPath: "Red", Identity: &identity}})

		require.True(t, ok, name)
		assert.Equal(t, proven, found.Proven, name)
	}
}
