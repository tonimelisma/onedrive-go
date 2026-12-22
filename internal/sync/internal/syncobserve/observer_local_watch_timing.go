package syncobserve

import (
	"time"
)

const (
	// LocalWatchHealthySafetyScanInterval is how often a working watch scans
	// the whole folder for changes it was not told about.
	LocalWatchHealthySafetyScanInterval = 5 * time.Minute
	// While watching is unavailable, establishing it is retried after
	// LocalWatchRetryInitialDelay, doubling to LocalWatchRetryMaxDelay.
	LocalWatchRetryInitialDelay = 10 * time.Minute
	LocalWatchRetryMaxDelay     = time.Hour
)
