package retry

import "context"

// Failure is one failed attempt of Repeat.
type Failure struct {
	Attempt int // counted from 1
	Err     error
}

// Repeat runs op until it succeeds, fails with an error that again does not
// want repeated, or has been run policy.MaxAttempts times (at least once), and
// returns what the last run returned. again hears of every failure, the last one
// allowed included. Between two runs it waits policy's delay with sleep, whose
// error ends it.
func Repeat[T any](
	ctx context.Context, policy Policy, jitter JitterSource, sleep SleepFunc, again func(Failure) bool, op func() (T, error),
) (T, error) {
	for attempt := 1; ; attempt++ {
		value, err := op()
		if err == nil || !again(Failure{Attempt: attempt, Err: err}) || attempt >= policy.MaxAttempts {
			return value, err
		}
		if err := sleep(ctx, policy.Delay(attempt-1, jitter)); err != nil {
			var zero T
			return zero, err
		}
	}
}
