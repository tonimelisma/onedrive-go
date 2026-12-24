//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

// printableIssues prints status issues for a failure message through
// printable: an issue's scope and paths can name a shortcut in the drive
// root, and a shared folder's scope reads as its local path. A test compares
// the number of issues, never the list, whose testify Len or Empty failure
// would print it raw.
func printableIssues(issues []statusIssueJSON) string {
	return printable(fmt.Sprintf("%+v", issues))
}

func runStatusAllowError(
	t *testing.T,
	cfgPath string,
	env map[string]string,
) (statusJSON, string, string, error) {
	t.Helper()

	stdout, stderr, err := runCLIWithConfigAllowError(t, cfgPath, env, "status", "--json")
	return decodeStatusJSONResult(stdout, stderr, err)
}

func runStatusAllDrivesAllowError(
	t *testing.T,
	cfgPath string,
	env map[string]string,
) (statusJSON, string, string, error) {
	t.Helper()

	stdout, stderr, err := runCLIWithoutDriveAllowError(t, cfgPath, env, "status", "--json")
	return decodeStatusJSONResult(stdout, stderr, err)
}

// decodeStatusJSONResult decodes and contract-checks one `status --json` run,
// passing the raw output through for failure messages.
func decodeStatusJSONResult(stdout, stderr string, runErr error) (statusJSON, string, string, error) {
	if runErr != nil {
		return statusJSON{}, stdout, stderr, runErr
	}

	var output statusJSON
	if err := json.Unmarshal([]byte(stdout), &output); err != nil {
		return statusJSON{}, stdout, stderr, fmt.Errorf("decode status json: %w", err)
	}
	if err := validateStatusJSONContract(output); err != nil {
		return statusJSON{}, stdout, stderr, err
	}

	return output, stdout, stderr, nil
}

func readStatus(t *testing.T, cfgPath string, env map[string]string) statusJSON {
	t.Helper()

	output, stdout, stderr, err := runStatusAllowError(t, cfgPath, env)
	require.NoErrorf(t, err, "status command failed\nstdout: %s\nstderr: %s",
		printable(stdout), printable(stderr))

	return output
}

func readStatusAllDrives(t *testing.T, cfgPath string, env map[string]string) statusJSON {
	t.Helper()

	output, stdout, stderr, err := runStatusAllDrivesAllowError(t, cfgPath, env)
	require.NoErrorf(t, err, "status command failed\nstdout: %s\nstderr: %s",
		printable(stdout), printable(stderr))

	return output
}

func requireStatusDrive(
	t *testing.T,
	status statusJSON,
	mountID string,
) statusDriveJSON {
	t.Helper()

	drive, ok := findStatusDriveJSON(status, mountID)
	if ok {
		return drive
	}

	require.FailNowf(t, "missing status drive", "drive=%s", suiteDriveRoles.Role(mountID))
	return statusDriveJSON{}
}

// waitForStatusPerfRequests waits up to daemonPollTimeout until
// `status --perf --json` shows a live perf snapshot with at least one Graph
// request for the drive that env selects, or else the suite's primary drive,
// and returns that snapshot. Only a running sync owner that has made requests
// for the mount publishes one.
func waitForStatusPerfRequests(t *testing.T, cfgPath string, env map[string]string) statusPerfJSON {
	t.Helper()

	canonicalID := resolveDriveSelection(env, "")
	var counted statusPerfJSON
	pollRemoteEventually(
		t,
		cfgPath,
		env,
		canonicalID,
		daemonPollTimeout,
		timingKindSyncConvergence,
		"status --perf counts Graph requests for "+suiteDriveRoles.Role(canonicalID),
		func(stdout, stderr string, err error) bool {
			status, _, _, decodeErr := decodeStatusJSONResult(stdout, stderr, err)
			if decodeErr != nil {
				return false
			}

			drive, ok := findStatusDriveJSON(status, canonicalID)
			if !ok || drive.SyncState == nil || drive.SyncState.Perf == nil {
				return false
			}

			counted = *drive.SyncState.Perf
			return counted.HTTPRequestCount > 0
		},
		"status", "--perf", "--json",
	)

	return counted
}

func readStatusSyncState(t *testing.T, cfgPath string, env map[string]string) statusSyncStateJSON {
	t.Helper()

	return readStatusSyncStateForDrive(t, cfgPath, env, resolveDriveSelection(env, ""))
}

func readStatusSyncStateForDrive(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	canonicalID string,
) statusSyncStateJSON {
	t.Helper()

	status := readStatus(t, cfgPath, env)
	driveStatus := requireStatusDrive(t, status, canonicalID)
	require.NotNil(t, driveStatus.SyncState, "expected sync_state for %s", suiteDriveRoles.Role(canonicalID))
	return *driveStatus.SyncState
}

// statusDriveStatePaused is the state `status --json` gives a drive whose
// pause has not expired.
const statusDriveStatePaused = "paused"

// readStatusDriveState reads, once, the state `status --json` reports for the
// drive that env selects, or else the suite's primary drive.
func readStatusDriveState(t *testing.T, cfgPath string, env map[string]string) string {
	t.Helper()

	status := readStatus(t, cfgPath, env)
	return requireStatusDrive(t, status, resolveDriveSelection(env, "")).State
}

// waitForStatusDriveUnpaused waits up to daemonPollTimeout until
// `status --json` reports the drive that env selects, or else the suite's
// primary drive, in a state other than paused: its timed pause has expired.
func waitForStatusDriveUnpaused(t *testing.T, cfgPath string, env map[string]string) {
	t.Helper()

	canonicalID := resolveDriveSelection(env, "")
	pollRemoteEventually(
		t,
		cfgPath,
		env,
		canonicalID,
		daemonPollTimeout,
		timingKindSyncConvergence,
		"status reports "+suiteDriveRoles.Role(canonicalID)+" no longer paused",
		func(stdout, stderr string, err error) bool {
			status, _, _, decodeErr := decodeStatusJSONResult(stdout, stderr, err)
			if decodeErr != nil {
				return false
			}

			drive, ok := findStatusDriveJSON(status, canonicalID)
			return ok && drive.State != statusDriveStatePaused
		},
		"status", "--json",
	)
}
