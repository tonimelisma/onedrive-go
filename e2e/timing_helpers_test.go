//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"
)

const e2eSkipSuiteScrubEnvVar = "ONEDRIVE_E2E_SKIP_SUITE_SCRUB"

func recordTimingEvent(
	t *testing.T,
	kind string,
	description string,
	driveID string,
	args []string,
	timeout time.Duration,
	duration time.Duration,
	attempts int,
	outcome string,
) {
	t.Helper()

	if suiteTimingRecorder == nil {
		return
	}

	if err := suiteTimingRecorder.record(e2eTimingEvent{
		TestName:    t.Name(),
		Kind:        kind,
		Description: description,
		DriveID:     driveID,
		Command:     strings.Join(args, " "),
		TimeoutMS:   timeout.Milliseconds(),
		DurationMS:  duration.Milliseconds(),
		Attempts:    attempts,
		Outcome:     outcome,
	}); err != nil {
		t.Logf("warning: cannot record timing event: %v", err)
	}
}
