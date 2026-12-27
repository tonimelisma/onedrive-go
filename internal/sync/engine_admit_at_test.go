package sync

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// Validates: R-6.8.24
//
//stress:repeat
func TestLoop_ParkedBatchMembersWaitForTheirAdmitInstant(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	clock, ok := eng.hooks.clock.(*syncfixture.ManualClock)
	require.True(t, ok)
	rt := testEngineFlow(t, eng)
	// No plan is installed, so no pace (R-6.8.25) gates; the
	// test is about admission instants alone.
	now := clock.Now()

	actions := make([]*syncexec.StepWork, 0, 4)
	for i := range 4 {
		ta := rt.sched.Track(&syncexec.StepWork{
			Step:    syncexec.UploadForTest(0),
			Path:    "file-" + string(rune('a'+i)) + ".txt",
			DriveID: eng.driveID,
		})
		actions = append(actions, ta)
	}
	actions[0].AdmitAt = now.Add(100 * time.Millisecond)
	actions[1].AdmitAt = now.Add(200 * time.Millisecond)
	actions[2].AdmitAt = now.Add(300 * time.Millisecond)
	rt.replaceOutbox(actions)

	ch, next, admitAt := rt.dispatchChannelForOutbox()
	require.NotNil(t, ch)
	assert.Zero(t, admitAt, "nothing to wait for while there is something to hand over")
	assert.Equal(t, 3, next, "the due entry behind the parked ones goes first")
	rt.handleDispatch(next)

	ch, next, admitAt = rt.dispatchChannelForOutbox()
	assert.Nil(t, ch)
	assert.Equal(t, -1, next)
	assert.Equal(t, now.Add(100*time.Millisecond), rt.nextWait(admitAt).at, "the loop wakes at the earliest admission instant")

	clock.Advance(100 * time.Millisecond)
	ch, next, _ = rt.dispatchChannelForOutbox()
	require.NotNil(t, ch)
	assert.Equal(t, actions[0], rt.outboxEntry(next))
	rt.handleDispatch(next)
	assert.Zero(t, actions[0].AdmitAt, "dispatch clears the admission instant")

	ch, _, admitAt = rt.dispatchChannelForOutbox()
	assert.Nil(t, ch)
	assert.Equal(t, now.Add(200*time.Millisecond), admitAt)

	clock.Advance(200 * time.Millisecond)
	for range 2 {
		ch, next, _ = rt.dispatchChannelForOutbox()
		require.NotNil(t, ch, "both remaining members are due")
		rt.handleDispatch(next)
	}
	ch, _, admitAt = rt.dispatchChannelForOutbox()
	assert.Nil(t, ch)
	assert.Empty(t, rt.currentOutbox())
	assert.Zero(t, admitAt, "an empty outbox needs no wake-up")
}
