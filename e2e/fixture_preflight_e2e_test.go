//go:build e2e

package e2e

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestE2E_FixturePreflight_Fast(t *testing.T) {
	registerLogDump(t)
	requireVerifierOwnedPreflightEnv(t, e2eRunFastFixturePreflightEnvVar)

	fixture := resolveSharedFileFixture(t, requireSharedFileLink(t))

	assertSharedFileFixtureConsistent(t, &fixture)
	assert.NotEmpty(t, fixture.RecipientDriveID)

	// The shortcuts themselves are the shortcut tests' to have: a missing one
	// fails those, not the whole lane.
	writableShortcut := resolveShortcutTarget(t, shortcutFixtureWritable)
	readOnlyShortcut := resolveShortcutTarget(t, shortcutFixtureReadOnly)

	assert.Equal(t, writableShortcut.ParentEmail, writableShortcut.SharedItem.AccountEmail, "the writable shortcut's shared item account")
	assert.Equal(t, readOnlyShortcut.ParentEmail, readOnlyShortcut.SharedItem.AccountEmail, "the read-only shortcut's shared item account")
	assert.NotEmpty(t, writableShortcut.SharedItem.RemoteDriveID)
	assert.NotEmpty(t, readOnlyShortcut.SharedItem.RemoteDriveID)
}
