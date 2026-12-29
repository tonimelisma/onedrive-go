package syncfixture

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Validates: R-6.10.22
//
// What is due by the end of a wait is done when the wait returns, and the test may then read
// and write what the program read and wrote: under the race detector this fails when nothing
// orders the two.
func TestVirtualWait_ReturnsWhenWhatWasDueIsDone(t *testing.T) {
	t.Parallel()

	InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
		done := 0
		for i := range 100 {
			go func() {
				<-time.After(time.Minute)
				done++
			}()
			VirtualWait(time.Minute)
			require.Equal(t, i+1, done)
		}
	})
}
