package syncstore

import (
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.4.24
func TestReadUnfinishedCreates_AStoreThatDoesNotExistHasNone(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "state.db")
	creates, err := ReadUnfinishedCreates(t.Context(), path, slog.New(slog.DiscardHandler))

	require.NoError(t, err)
	assert.Empty(t, creates)
	assert.NoFileExists(t, path)
}

// Only an item OneDrive named in its answer is known to be this client's own:
// where the answer was lost, a file at the path can be anyone's.
//
// Validates: R-2.4.24
func TestUnfinishedCreates_AreThoseWhoseItemOneDriveNamed(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	for key, create := range []syncdomain.PendingCreate{
		{Path: "named.txt", ItemID: "named"}, {Path: "lost.txt"}, {Path: "found.txt", ItemID: "found", Claimed: true},
	} {
		item := syncdecide.Item{Key: syncdecide.Key(key + 1), Type: syncdomain.ItemTypeFile}
		item.Sides[syncdecide.Here] = syncdecide.Held{
			Presence: syncdecide.Has, Place: syncdecide.Place{Name: create.Path}, Version: 1, Facts: syncdecide.Facts{Hash: "h", Size: 5},
		}
		require.NoError(t, store.SaveDecision(ctx, &syncdecide.Decision{Items: []*syncdecide.Item{&item}}))
		step := &syncdecide.Step{
			Kind: syncdecide.Make, Item: item.Key, Type: item.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Name: create.Path}, Version: 1,
		}
		step.Before.Begun = &syncdecide.Begun{Facts: syncdecide.Facts{ID: create.ItemID}, Claimed: create.Claimed}
		require.NoError(t, store.NoteStep(ctx, step, &syncdecide.Facts{ID: create.ItemID, Hash: "h", Size: 5}, 1))
	}

	creates, err := listUnfinishedMakes(ctx, store.db)
	require.NoError(t, err)
	require.Len(t, creates, 1)
	assert.Equal(t, "named", creates[0].ItemID)
	assert.Equal(t, "named.txt", creates[0].Path)
}
