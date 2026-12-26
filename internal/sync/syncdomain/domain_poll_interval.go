package syncdomain

import (
	"time"
)

// MinPollInterval is the shortest remote poll interval. The config refuses a
// shorter poll_interval, and a watch started with one polls at this one.
const MinPollInterval = 30 * time.Second
