package multisync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.6.18
func TestMountActivityHook_TagsActivityWithItsMount(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cfg := testStandaloneMount(t, "personal:owner-example-com", "Personal")
	mount, err := buildStandaloneMountSpec(&cfg, t.TempDir())
	require.NoError(t, err)

	var got []MountActivity
	hook := mountActivityHook(mount, func(ma MountActivity) { got = append(got, ma) })
	hook(syncengine.Activity{Kind: syncengine.ActivityUpload, Path: "a.txt", Success: true})

	require.Len(t, got, 1)
	assert.Equal(t, "Personal", got[0].DisplayName)
	assert.Equal(t, mount.identity(), got[0].Identity)
	assert.Equal(t, "a.txt", got[0].Activity.Path)
}

// Validates: R-6.6.39
func TestMountProgressHook_TagsProgressWithItsMount(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cfg := testStandaloneMount(t, "personal:owner-example-com", "Personal")
	mount, err := buildStandaloneMountSpec(&cfg, t.TempDir())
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

// Validates: R-6.6.18, R-6.6.39
//
// A mount's engine reports to the orchestrator's callbacks, and to nobody for
// a callback the orchestrator was not given.
func TestMountListeners_AreTheOrchestratorsCallbacks(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cfg := testStandaloneMount(t, "personal:owner-example-com", "Personal")
	mount, err := buildStandaloneMountSpec(&cfg, t.TempDir())
	require.NoError(t, err)

	assert.Equal(t, syncengine.Listeners{}, mountListeners(mount, &OrchestratorConfig{}))

	var got []string
	listeners := mountListeners(mount, &OrchestratorConfig{
		DebugEventHook: func(e syncdomain.EngineDebugEvent) { got = append(got, "debug "+string(e.Type)) },
		ActivityHook:   func(ma MountActivity) { got = append(got, ma.DisplayName+" activity "+ma.Activity.Path) },
		ProgressHook:   func(mp *MountProgress) { got = append(got, mp.DisplayName+" progress "+mp.Progress.Path) },
	})
	listeners.DebugEvent(syncdomain.EngineDebugEvent{Type: "ready"})
	listeners.Activity(syncengine.Activity{Path: "a.txt"})
	listeners.Progress(syncengine.Progress{Path: "b.txt"})

	assert.Equal(t, []string{"debug ready", "Personal activity a.txt", "Personal progress b.txt"}, got)
}
