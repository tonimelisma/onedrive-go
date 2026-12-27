package syncsched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// answerForTest runs count steps of upload's drive one after another, each answered,
// and returns the allowances they raised.
func answerForTest(s *Scheduler, count int) []int {
	var raised []int
	for range count {
		work := s.Track(upload(0, "a.txt"))
		s.Running(work)
		if allowance := s.Answered(work); allowance > 0 {
			raised = append(raised, allowance)
		}
		s.Finished(work)
	}

	return raised
}

// Validates: R-6.8.24, R-6.8.25
func TestPace_ARoundOfAnswersRaisesTheAllowance(t *testing.T) {
	t.Parallel()

	for name, tt := range map[string]struct {
		workers, threshold, answers int
		want                        []int
	}{
		"doubles to the worker count":               {workers: 8, answers: 14, want: []int{4, 8}},
		"the worker count bounds the last doubling": {workers: 6, answers: 6, want: []int{4, 6}},
		"one worker": {workers: 1, answers: 3},
		"a round is as many answers as may be asked": {workers: 8, answers: 5, want: []int{4}},
		"the threshold bounds a doubling":            {workers: 8, threshold: 3, answers: 2, want: []int{3}},
		"by one from the threshold on":               {workers: 8, threshold: 2, answers: (2 + 3) * steadyRounds, want: []int{3, 4}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			s := newTestScheduler(t, time.Now())
			s.Install(tt.workers, nil)
			s.paceOf(upload(0, "a.txt").ThrottleTarget()).threshold = tt.threshold
			assert.Equal(t, tt.want, answerForTest(s, tt.answers))
		})
	}
}

// Validates: R-6.8.24
//
// A 429 has its drive begin again with one step, up to half the pace that drew it at
// once. What was out when the pause began tells nothing more, a 429 before any answer
// tells nothing about the limit, and an outage slows down but tells nothing about it
// either. What is known of the limit outlives the plan.
func TestPace_APauseSlowsItsDriveDown(t *testing.T) {
	t.Parallel()

	throttle, service := syncdomain.SKThrottleDrive(driveid.New(testDriveID)), syncdomain.SKService()
	target := upload(0, "a.txt").ThrottleTarget()
	closed := func(s *Scheduler, key syncdomain.ScopeKey) int {
		threshold := s.SlowDown(key)
		s.PutScope(&syncdomain.ActiveScope{Key: key, SlowStartThreshold: threshold})

		return threshold
	}
	s := newTestScheduler(t, time.Now())
	s.Install(8, nil)
	assert.Zero(t, closed(s, throttle), "nothing was answered yet")
	assert.Equal(t, 1, s.paceOf(target).allowance)
	s.DropScope(throttle)
	require.Equal(t, []int{2, 4, 8}, answerForTest(s, 7))

	out := s.Track(upload(0, "out.txt"))
	s.Running(out)
	assert.Equal(t, 4, closed(s, throttle))
	assert.Zero(t, s.Answered(out))
	assert.Equal(t, 4, closed(s, throttle), "the 429s to what was out")
	assert.Equal(t, 1, s.paceOf(target).allowance)

	s.DropScope(throttle)
	require.Equal(t, []int{2, 4}, answerForTest(s, 3))
	assert.Zero(t, closed(s, service))
	assert.Equal(t, pace{allowance: 1, threshold: 4}, *s.paceOf(target))
	s.DropScope(service)
	s.Install(8, nil)
	assert.Equal(t, 4, s.paceOf(target).threshold)

	restarted := newTestScheduler(t, time.Now())
	restarted.Install(8, []syncdomain.ActiveScope{{Key: throttle, SlowStartThreshold: 3}})
	assert.Equal(t, pace{allowance: 1, threshold: 3}, *restarted.paceOf(target))
}

// Validates: R-6.8.25
func TestPace_EachDriveHasItsOwn(t *testing.T) {
	t.Parallel()

	s := newTestScheduler(t, time.Now())
	s.Install(8, nil)
	other := upload(0, "b.txt")
	other.DriveID = driveid.New("other-drive")
	for range PaceAtStart {
		s.Running(s.Track(upload(0, "a.txt")))
	}

	assert.False(t, s.HasRoom(upload(0, "a.txt")))
	assert.True(t, s.HasRoom(other))
	assert.True(t, s.HasRoom(&syncexec.StepWork{Step: syncexec.LocalDeleteForTest(0), Path: "c.txt"}), "it asks no drive for anything")
}
