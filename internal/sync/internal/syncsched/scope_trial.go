package syncsched

import "time"

const localScopeTrialInterval = 60 * time.Second

// TrialInterval is how long a block scope waits for its next trial: exactly
// as long as the server asked for, or a fixed minute when it did not say.
func TrialInterval(retryAfter time.Duration) time.Duration {
	if retryAfter > 0 {
		return retryAfter
	}

	return localScopeTrialInterval
}
