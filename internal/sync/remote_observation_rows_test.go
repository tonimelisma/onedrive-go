package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// Validates: R-2.1.2
//
// The cursor advances over a window that changes something, and stays where it
// was after one that changes nothing.
func TestRemoteBatch_AWindowOfChangesMovesTheCursor(t *testing.T) {
	t.Parallel()

	for _, sharedFolder := range []bool{false, true} {
		r := &listedRoot{answer: func(position string) ([]graph.Item, string, error) {
			if position == savedBefore {
				return []graph.Item{{ID: "gone", IsDeleted: true}}, firstAfter, nil
			}

			return nil, secondAfter, nil
		}}
		_, rt := watchedRootForTest(t, r, sharedFolder)

		changed, err := rt.observeRoot(t.Context(), savedBefore, false, nil)
		require.NoError(t, err)
		assert.Equal(t, firstAfter, changed.CursorToken)
		same, err := rt.observeRoot(t.Context(), firstAfter, false, nil)
		require.NoError(t, err)
		assert.Empty(t, same.CursorToken)
	}
}
