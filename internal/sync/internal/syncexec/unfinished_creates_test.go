package syncexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// unfinishedCreateDrive is a drive on OneDrive: the failures its deletes meet,
// and what they removed.
type unfinishedCreateDrive struct {
	removeErr map[string]error
	removed   []string
	places    []graph.Place // where each was made
}

func (d *unfinishedCreateDrive) RemoveEmptyItem(_ context.Context, _ driveid.ID, itemID string, at graph.Place) (bool, error) {
	if err := d.removeErr[itemID]; err != nil {
		return false, err
	}
	d.removed = append(d.removed, itemID)
	d.places = append(d.places, at)

	return true, nil
}

// Validates: R-2.4.24
func TestRemoveUnfinishedCreates(t *testing.T) {
	t.Parallel()

	drive := &unfinishedCreateDrive{removeErr: map[string]error{
		"withdrawn": fmt.Errorf("read it: %w", graph.ErrForbidden),
		"offline":   errors.New("no route to host"),
	}}

	err := RemoveUnfinishedCreates(t.Context(), drive, driveid.New("d"), []syncdomain.PendingCreate{
		{Path: "a/offline.txt", ItemID: "offline"},
		{Path: "a/withdrawn.txt", ItemID: "withdrawn"},
		{Path: "a/recorded.txt", ItemID: "recorded", ParentID: "folder-a"},
	}, slog.New(slog.DiscardHandler))

	assert.Equal(t, []string{"recorded"}, drive.removed)
	assert.Equal(t, []graph.Place{{ParentID: "folder-a", Name: "recorded.txt"}}, drive.places)
	require.ErrorContains(t, err, "remove the empty file left at a/offline.txt: no route to host",
		"a failure that may pass is tried again")
	assert.NotContains(t, err.Error(), "withdrawn", "a folder no longer shared with this account is no failure")
}
