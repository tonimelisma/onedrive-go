package syncsched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Validates: R-2.10.5, R-2.10.14
func TestTrialInterval_IsAMinuteUnlessTheServerNamedAWait(t *testing.T) {
	t.Parallel()

	assert.Equal(t, time.Minute, TrialInterval(0))
	assert.Equal(t, 5*time.Second, TrialInterval(5*time.Second), "a shorter wait is honored exactly")
	assert.Equal(t, 48*time.Hour, TrialInterval(48*time.Hour), "a longer one has no cap")
}
