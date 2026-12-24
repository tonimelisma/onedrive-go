package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordingSignals counts what a flow asked the runtime to schedule.
type recordingSignals struct {
	held   int
	retry  int
	trial  int
	replan int
}

func (s *recordingSignals) armHeldTimers()    { s.held++ }
func (s *recordingSignals) armRetryTimer()    { s.retry++ }
func (s *recordingSignals) armTrialTimer()    { s.trial++ }
func (s *recordingSignals) markReplanNeeded() { s.replan++ }
func (s *recordingSignals) noteUnread(bool)   {}

// markReplanNeeded must tolerate a watch runtime whose dirty buffer has not
// been installed yet.
//
// Validates: R-2.8.5
//
//stress:repeat
func TestWatchRuntime_MarkReplanNeededWithoutDirtyBufferIsSafe(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	rt := newWatchRuntime(eng.Engine)
	require.Nil(t, rt.resources.dirtyBuf)

	assert.NotPanics(t, rt.markReplanNeeded)
}
