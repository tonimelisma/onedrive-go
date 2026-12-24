package syncdecide

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
)

// playSeed plays one random history of a mix.
func playSeed(t *testing.T, name string, seed int64) {
	t.Helper()

	all := mixes()
	at := slices.IndexFunc(all, func(m mix) bool { return m.name == name })
	require.GreaterOrEqual(t, at, 0, "no mix %q", name)
	end := newRandomRun(&all[at], seed).playSafely()
	require.Empty(t, end.bad)
	require.Empty(t, end.returned)
	require.Empty(t, end.twice)
}

// Validates: R-2.4.12
//
// Sync made a file here while a folder could not be read, and the user moved it
// into that folder before any look had seen it.
func TestModel_Seed5000331_AFileMovedIntoAnUnreadableFolderIsNotDeleted(t *testing.T) {
	t.Parallel()

	playSeed(t, "everything", 5000331)
}
