package retry

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

// Repeat runs again only on a failure that is wanted repeated, as often as the
// policy has attempts, and waits the policy's delays in between.
func TestRepeat_EndsAtAnAnswerAnotherFailureOrTheLastAttempt(t *testing.T) {
	t.Parallel()

	notYet, refused, stopped := errors.New("not yet"), errors.New("refused"), errors.New("stopped")
	for name, tc := range map[string]struct {
		attempts int
		answers  []error
		stop     bool
		want     error
		heard    int
		waits    []time.Duration
	}{
		"an answer at once":       {attempts: 3, answers: []error{nil}},
		"an answer after a while": {attempts: 3, answers: []error{notYet, notYet, nil}, heard: 2, waits: []time.Duration{1, 2}},
		"another failure":         {attempts: 3, answers: []error{notYet, refused}, want: refused, heard: 2, waits: []time.Duration{1}},
		"the last attempt":        {attempts: 3, answers: []error{notYet, notYet, notYet}, want: notYet, heard: 3, waits: []time.Duration{1, 2}},
		"no attempts named":       {answers: []error{notYet}, want: notYet, heard: 1},
		"the wait is stopped":     {attempts: 3, answers: []error{notYet}, stop: true, want: stopped, heard: 1, waits: []time.Duration{1}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			runs := 0
			var heard []int
			var waits []time.Duration
			value, err := Repeat(t.Context(), Policy{MaxAttempts: tc.attempts, Base: 1, Max: 8, Multiplier: 2}, nil,
				func(_ context.Context, delay time.Duration) error {
					waits = append(waits, delay)
					if tc.stop {
						return stopped
					}

					return nil
				},
				func(failure Failure) bool {
					heard = append(heard, failure.Attempt)

					return errors.Is(failure.Err, notYet)
				},
				func() (int, error) {
					runs++

					return runs, tc.answers[runs-1]
				})

			assert.Equal(t, tc.want, err)
			assert.Len(t, tc.answers, runs)
			assert.Len(t, heard, tc.heard)
			assert.Equal(t, tc.waits, waits)
			if err == nil {
				assert.Equal(t, runs, value)
			}
		})
	}
}
