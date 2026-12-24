package syncfixture

import (
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// EntryIdentity is the device and inode of the entry at path, not followed.
func EntryIdentity(t *testing.T, path string) synctree.FileIdentity {
	t.Helper()

	info, err := os.Lstat(path)
	require.NoError(t, err)
	identity, ok := synctree.IdentityFromFileInfo(info)
	require.True(t, ok)

	return synctree.FileIdentity{Device: identity.Device, Inode: identity.Inode}
}
