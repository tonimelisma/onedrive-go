package multisync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
)

// Validates: R-6.6.18
func TestMountActivityHook_TagsActivityWithItsMount(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cfg := testStandaloneMount(t, "personal:owner@example.com", "Personal")
	mount, err := buildStandaloneMountSpec(&cfg)
	require.NoError(t, err)

	var got []MountActivity
	hook := mountActivityHook(mount, func(ma MountActivity) { got = append(got, ma) })
	hook(syncengine.Activity{Kind: syncengine.ActivityUpload, Path: "a.txt", Success: true})

	require.Len(t, got, 1)
	assert.Equal(t, "Personal", got[0].DisplayName)
	assert.Equal(t, cfg.SyncRoot, got[0].SyncRoot)
	assert.Equal(t, mount.identity(), got[0].Identity)
	assert.Equal(t, "a.txt", got[0].Activity.Path)
}

// Validates: R-6.6.39
func TestMountProgressHook_TagsProgressWithItsMount(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cfg := testStandaloneMount(t, "personal:owner@example.com", "Personal")
	mount, err := buildStandaloneMountSpec(&cfg)
	require.NoError(t, err)

	var got []MountProgress
	hook := mountProgressHook(mount, func(mp *MountProgress) { got = append(got, *mp) })
	hook(syncengine.Progress{Kind: syncengine.ProgressTransferMoved, Path: "a.txt", Done: 3, Total: 5})

	assert.Equal(t, []MountProgress{{
		Identity:    mount.identity(),
		DisplayName: "Personal",
		Progress:    syncengine.Progress{Kind: syncengine.ProgressTransferMoved, Path: "a.txt", Done: 3, Total: 5},
	}}, got)
}
