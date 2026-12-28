package sync

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func TestNewDebugEventFileHook_WritesNDJSON(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "events.ndjson")
	hook, closeFn, err := NewDebugEventFileHook(path, syncfixture.TestLogger(t))
	require.NoError(t, err)

	hook(syncdomain.EngineDebugEvent{
		Type:    syncobserve.SocketIOEventConnected,
		DriveID: "drive-123",
		Note:    "a note",
	})
	require.NoError(t, closeFn())

	//nolint:gosec // Test reads the temp file it just wrote.
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	var event syncdomain.EngineDebugEvent
	require.NoError(t, json.Unmarshal(data, &event))
	assert.Equal(t, syncobserve.SocketIOEventConnected, event.Type)
	assert.Equal(t, "drive-123", event.DriveID)
	assert.Equal(t, "a note", event.Note)
}
