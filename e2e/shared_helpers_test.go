//go:build e2e

package e2e

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func recipientEmailFromCanonicalDriveID(driveID string) (string, error) {
	parts := strings.SplitN(driveID, ":", 2)
	if len(parts) != 2 || parts[1] == "" {
		return "", fmt.Errorf("parse recipient email from drive ID %s", suiteDriveRoles.Redact(driveID))
	}

	return parts[1], nil
}

// writeSyncConfigForDriveID creates a per-test config pointing to the given
// drive. Shared-item tests use this to execute commands as the actual
// recipient account instead of assuming a fixed drive slot.
func writeSyncConfigForDriveID(t *testing.T, driveID string, syncDir string) (string, map[string]string) {
	t.Helper()

	env := isolatedClient(t, driveID)

	content := fmt.Sprintf(`["%s"]
sync_dir = %q
`, driveID, syncDir)

	cfgPath := writeConfigFile(t, content)

	return cfgPath, env
}

// assertSyncLeavesLocalTreeStableForDrive is assertSyncLeavesLocalTreeStable
// against one named drive.
func assertSyncLeavesLocalTreeStableForDrive(
	t *testing.T,
	cfgPath string,
	env map[string]string,
	driveID string,
	root string,
	args ...string,
) string {
	t.Helper()

	runner := syncRunnerForDrive(cfgPath, env, driveID)
	before := snapshotLocalTree(t, root)
	out, stderr, err := runner.run(t, args...)
	requireSyncExitMatchesSummary(t, runner, args, out, stderr, err)
	after := snapshotLocalTree(t, root)
	assert.Equal(t, before, after, "sync should not mutate the test-owned local tree")

	return out
}
