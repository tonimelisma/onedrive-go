package syncstore

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.15.3
func TestUndecidedRefreshDelay_DoublesToTheDailyCadence(t *testing.T) {
	t.Parallel()

	assert.Equal(t, time.Minute, undecidedRefreshDelay(1))
	assert.Equal(t, 2*time.Minute, undecidedRefreshDelay(2))
	assert.Equal(t, 8*time.Minute, undecidedRefreshDelay(4))
	assert.Equal(t, 1024*time.Minute, undecidedRefreshDelay(11))
	assert.Equal(t, syncdomain.FullRemoteRefreshInterval, undecidedRefreshDelay(12))
	assert.Equal(t, syncdomain.FullRemoteRefreshInterval, undecidedRefreshDelay(1000))
}
