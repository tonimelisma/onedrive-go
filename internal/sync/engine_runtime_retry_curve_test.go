package sync

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.8.10
//
// A name collision clears only when somebody renames one of the two, so a watch
// that retried it from one second on asked OneDrive again on every pass.
func TestRetryDelayForCondition_ANameCollisionWaitsOnTheDurableCurve(t *testing.T) {
	t.Parallel()

	delay := retryDelayForCondition(syncdomain.IssueCaseCollision, nil)
	assert.Equal(t, durableRecheckDelay, delay(0))
	assert.Equal(t, 2*durableRecheckDelay, delay(1))
	assert.Equal(t, time.Hour, delay(20), "caps at an hour")

	transient := retryDelayForCondition(syncdomain.IssueRequestTimeout, nil)
	assert.Less(t, transient(0), durableRecheckDelay, "a condition that clears by itself keeps the transient curve, which starts at a second")
	assert.LessOrEqual(t, transient(0), 2*retry.ReconcilePolicy().Delay(0, nil)+time.Second)
}
