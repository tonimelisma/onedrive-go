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
	folder := syncdecide.Item{Key: 9, Type: syncdomain.ItemTypeFolder}
	for side := range folder.Sides {
		folder.Sides[side] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "docs"}}
	}
	require.NoError(t, store.SaveDecision(ctx, &syncdecide.Decision{Items: []*syncdecide.Item{&folder}}, nil))
	for key, create := range []struct {
		syncdomain.PendingCreate

		claimed bool
	}{
		{PendingCreate: syncdomain.PendingCreate{Path: "named.txt", ItemID: "named", ParentID: "folder-docs"}},
		{PendingCreate: syncdomain.PendingCreate{Path: "nowhere-said.txt", ItemID: "its-folder-unknown"}},
		{PendingCreate: syncdomain.PendingCreate{Path: "lost.txt"}},
		{PendingCreate: syncdomain.PendingCreate{Path: "found.txt", ItemID: "found", ParentID: "folder-docs"}, claimed: true},
	} {
		item := syncdecide.Item{Key: syncdecide.Key(key + 1), Type: syncdomain.ItemTypeFile}
		item.Sides[syncdecide.Here] = syncdecide.Held{
			Presence: syncdecide.Has, Place: syncdecide.Place{Parent: folder.Key, Name: create.Path}, Version: 1, Facts: syncdecide.Facts{Hash: "h", Size: 5},
		}
		require.NoError(t, store.SaveDecision(ctx, &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))
		step := &syncdecide.Step{
			Kind: syncdecide.Make, Item: item.Key, Type: item.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Parent: folder.Key, Name: create.Path}, Version: 1,
		}
		note := noteOf(step, &syncdecide.Facts{ID: create.ItemID, Hash: "h", Size: 5}, 1)
		note.ParentID, note.Claimed = create.ParentID, create.claimed
		require.NoError(t, store.NoteStep(ctx, step, note))
	}

	creates, err := listUnfinishedMakes(ctx, store.db)
	require.NoError(t, err)
	require.Len(t, creates, 1)
	assert.Equal(t, syncdomain.PendingCreate{Path: "docs/named.txt", ItemID: "named", ParentID: "folder-docs"}, creates[0])
}
