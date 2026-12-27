package syncsched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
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

// pauseForTest has key pause its drives until then, and returns the threshold it left.
func pauseForTest(s *Scheduler, key syncdomain.ScopeKey, until time.Time) int {
	threshold := s.SlowDown(key, until)
	s.PutScope(&syncdomain.ActiveScope{Key: key, SlowStartThreshold: threshold, NextTrialAt: until})

	return threshold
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

			now := time.Now()
			s := newTestScheduler(t, now)
			s.Install(tt.workers, nil)
			p := s.paceOf(upload(0, "a.txt").ThrottleTarget())
			p.threshold, p.pausedUntil = tt.threshold, now
			assert.Equal(t, tt.want, answerForTest(s, tt.answers))
		})
	}
}

// Validates: R-6.8.24
//
// A 429 has its drive begin again with one step, up to half the pace that drew it at
// once. What was out when the pause began tells nothing more, a 429 before any answer
// tells nothing about the limit, and an outage slows down but tells nothing about it
// either.
func TestPace_APauseSlowsItsDriveDown(t *testing.T) {
	t.Parallel()

	throttle, service := syncdomain.SKThrottleDrive(driveid.New(testDriveID)), syncdomain.SKService()
	target := upload(0, "a.txt").ThrottleTarget()
	now := time.Now()
	closed := func(s *Scheduler, key syncdomain.ScopeKey) int { return pauseForTest(s, key, now.Add(time.Minute)) }
	s := newTestScheduler(t, now)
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
	assert.Equal(t, pace{allowance: 1, threshold: 4, pausedUntil: now.Add(time.Minute)}, *s.paceOf(target))

	restarted := newTestScheduler(t, now)
	restarted.Install(8, []syncdomain.ActiveScope{{Key: throttle, SlowStartThreshold: 3, NextTrialAt: now.Add(time.Hour)}})
	assert.Equal(t, pace{allowance: 1, threshold: 3, pausedUntil: now.Add(time.Hour)}, *restarted.paceOf(target))
}

// Validates: R-6.8.24, R-6.8.25
//
// The pace is the drive's: the same answers raise it alike whether they come in one
// plan or in ten thousand short ones, before a 429 and after it.
func TestPace_KnowsNothingOfPlans(t *testing.T) {
	t.Parallel()

	throttle := syncdomain.SKThrottleDrive(driveid.New(testDriveID))
	for name, tt := range map[string]struct {
		before, plans, each int // answers before the 429, then plans of each answers
		want                []int
	}{
		"no 429":                       {plans: 7, each: 2, want: []int{4, 8}},
		"a 429 with one step out":      {before: 1, plans: 10_000, each: 15, want: []int{2, 3, 4, 5, 6, 7, 8}},
		"a 429 at full speed":          {before: 14, plans: 10_000, each: 15, want: []int{2, 4, 5, 6, 7, 8}},
		"four piles after a 429":       {before: 14, plans: 4, each: 100, want: []int{2, 4, 5, 6, 7, 8}},
		"plans in which nothing is up": {before: 14, plans: 10_000},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			now := time.Now()
			s := newTestScheduler(t, now)
			s.Install(8, nil)
			if tt.before > 0 {
				answerForTest(s, tt.before)
				pauseForTest(s, throttle, now)
				s.DropScope(throttle)
			}
			var raised []int
			for range tt.plans {
				s.Install(8, nil)
				raised = append(raised, answerForTest(s, tt.each)...)
			}
			assert.Equal(t, tt.want, raised)
		})
	}
}

// Validates: R-6.8.24
//
// A trial that succeeded has ended the pause. A plan that comes before all that waited
// is out must neither pause the drive again nor let a trial of the old plan go
// unrecognized.
func TestInstall_AnOpenedScopeStaysOpen(t *testing.T) {
	t.Parallel()

	now := time.Now()
	throttle := syncdomain.SKThrottleDrive(driveid.New(testDriveID))
	saved := syncdomain.ActiveScope{Key: throttle, NextTrialAt: now.Add(time.Hour), SlowStartThreshold: 4}
	for _, opened := range []bool{false, true} {
		s := newTestScheduler(t, now)
		s.PutScope(&syncdomain.ActiveScope{Key: throttle, NextTrialAt: now.Add(time.Hour), Generation: 3, Opened: opened})
		s.Install(8, []syncdomain.ActiveScope{saved})

		scope, active := s.Scope(throttle)
		require.True(t, active)
		assert.Equal(t, uint64(3), scope.Generation)
		assert.Equal(t, opened, scope.Opened)
		assert.Equal(t, !opened, s.paused(throttle.ThrottleTargetKey()))
		assert.Equal(t, opened, !scope.NextTrialAt.After(now), "what waits in an opened scope goes on at once")
	}
}

// Validates: R-6.8.24, R-6.8.25
//
// OneDrive counts requests over minutes. What a 429 told of the limit is forgotten five
// minutes after the end of its pause, however long that was, and a drive of which
// nothing was asked for as long begins as on the first day. While steps are out or
// answers come, the pace stays.
func TestPace_WhatIsOldIsForgotten(t *testing.T) {
	t.Parallel()

	now := time.Now()
	s := New(func() time.Time { return now }, synctest.TestLogger(t), nil)
	s.Install(8, nil)
	throttle, target := syncdomain.SKThrottleDrive(driveid.New(testDriveID)), upload(0, "a.txt").ThrottleTarget()
	require.Equal(t, []int{4, 8}, answerForTest(s, 14))
	require.Equal(t, 4, pauseForTest(s, throttle, now.Add(time.Hour)))
	now = now.Add(time.Hour)
	s.DropScope(throttle)
	require.Equal(t, []int{2, 4}, answerForTest(s, 3))
	now = now.Add(5 * time.Minute)
	assert.Equal(t, 4, s.paceOf(target).threshold)
	assert.Equal(t, 4, s.paceOf(target).allowance)
	assert.Empty(t, answerForTest(s, 4), "a round doubles nothing while the limit is remembered")

	now = now.Add(time.Second)
	assert.Zero(t, s.paceOf(target).threshold)
	assert.Equal(t, []int{8}, answerForTest(s, 1), "the round was full long ago")

	out := s.Track(upload(0, "long.txt"))
	s.Running(out)
	now = now.Add(5*time.Minute + time.Second)
	assert.Equal(t, 8, s.paceOf(target).allowance, "a step is out")
	s.Finished(out)
	assert.Equal(t, PaceAtStart, s.paceOf(target).allowance)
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
