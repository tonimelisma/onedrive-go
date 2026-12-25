package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.1.2
//
// The cursor advances over a window that changes something, and stays where it
// was after one that changes nothing.
func TestRemoteBatch_AWindowOfChangesMovesTheCursor(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	changed := buildPrimaryWatchBatch([]syncdomain.ObservedItem{{DriveID: driveID, ItemID: "gone", IsDeleted: true}}, "token")

	assert.Equal(t, "token", changed.CursorToken)
	assert.Empty(t, buildPrimaryWatchBatch(nil, "token").CursorToken)
}
