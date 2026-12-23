package syncexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// unfinishedCreateDrive is a folder on OneDrive: its items by name, and the
// failures its reads and deletes meet.
type unfinishedCreateDrive struct {
	items     map[string]graph.Item
	readErr   error
	removeErr map[string]error
	removed   []string
}

func (d *unfinishedCreateDrive) GetChildByName(_ context.Context, _ driveid.ID, _, name string) (*graph.Item, error) {
	if d.readErr != nil {
		return nil, d.readErr
	}
	item, ok := d.items[name]
	if !ok {
		return nil, graph.ErrNotFound
	}

	return &item, nil
}

func (d *unfinishedCreateDrive) ListChildrenPages(
	_ context.Context, _ driveid.ID, _ string, visit graph.ChildrenPageFunc,
) error {
	page := make([]graph.Item, 0, len(d.items))
	for name := range d.items {
		page = append(page, d.items[name])
	}
	visit(page)

	return nil
}

func (d *unfinishedCreateDrive) RemoveEmptyItem(_ context.Context, _ driveid.ID, itemID string) (bool, error) {
	if err := d.removeErr[itemID]; err != nil {
		return false, err
	}
	d.removed = append(d.removed, itemID)

	return true, nil
}

// Validates: R-2.4.24
func TestRemoveUnfinishedCreates(t *testing.T) {
	t.Parallel()

	now := time.Now()
	fresh := syncdomain.StoredTimeNano(now.Add(-time.Hour))
	old := syncdomain.StoredTimeNano(now.Add(-syncdomain.PendingCreateIntentTTL - time.Hour))
	drive := &unfinishedCreateDrive{
		items: map[string]graph.Item{
			"asked.txt":  {ID: "asked", Name: "asked.txt"},
			"filled.txt": {ID: "filled", Name: "filled.txt", Size: 3},
			"folder":     {ID: "folder", Name: "folder", IsFolder: true},
			"old.txt":    {ID: "old", Name: "old.txt"},
		},
		removeErr: map[string]error{
			"withdrawn": fmt.Errorf("read it: %w", graph.ErrForbidden),
			"offline":   errors.New("no route to host"),
		},
	}

	err := RemoveUnfinishedCreates(t.Context(), drive, driveid.New("d"), []syncdomain.PendingCreate{
		{Path: "a/offline.txt", ItemID: "offline"},
		{Path: "a/withdrawn.txt", ItemID: "withdrawn"},
		{Path: "a/recorded.txt", ItemID: "recorded"},
		{Path: "a/asked.txt", ParentID: "a", IntendedAt: fresh},
		{Path: "a/filled.txt", ParentID: "a", IntendedAt: fresh},
		{Path: "a/folder", ParentID: "a", IntendedAt: fresh},
		{Path: "a/never-arrived.txt", ParentID: "a", IntendedAt: fresh},
		{Path: "a/old.txt", ParentID: "a", IntendedAt: old},
	}, now, slog.New(slog.DiscardHandler))

	assert.Equal(t, []string{"recorded", "asked"}, drive.removed)
	require.ErrorContains(t, err, "remove the empty file left at a/offline.txt: no route to host",
		"a failure that may pass is tried again")
	assert.NotContains(t, err.Error(), "withdrawn", "a folder no longer shared with this account is no failure")
}

// Validates: R-2.4.24
func TestRemoveUnfinishedCreates_AFailedLookupIsAFailure(t *testing.T) {
	t.Parallel()

	now := time.Now()
	drive := &unfinishedCreateDrive{readErr: graph.ErrServerError}

	err := RemoveUnfinishedCreates(t.Context(), drive, driveid.New("d"), []syncdomain.PendingCreate{
		{Path: "asked.txt", ParentID: "a", IntendedAt: syncdomain.StoredTimeNano(now)},
	}, now, slog.New(slog.DiscardHandler))

	require.ErrorIs(t, err, graph.ErrServerError)
	assert.Empty(t, drive.removed)
}
