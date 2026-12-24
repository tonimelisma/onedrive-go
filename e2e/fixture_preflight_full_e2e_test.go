//go:build e2e && e2e_full

package e2e

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestE2E_FixturePreflight_Full(t *testing.T) {
	registerLogDump(t)

	fixtures := []resolvedSharedFolderFixture{
		resolveSharedFolderFixture(t, liveConfig.Fixtures.WritableSharedFolderSelector),
		resolveSharedFolderFixture(t, liveConfig.Fixtures.ReadOnlySharedFolderSelector),
	}

	for _, fixture := range fixtures {
		assertSameIdentity(t, "fixture.FolderItem.AccountEmail", fixture.RecipientEmail, fixture.FolderItem.AccountEmail)
		assert.Equal(t, "folder", fixture.FolderItem.Type)
		assert.NotEmpty(t, fixture.RecipientDriveID)
	}
	if liveConfig.Fixtures.StandaloneSharedFolderName != "" && fixtures[0].FolderItem.Name != "" {
		assertSameIdentity(t, "the standalone shared folder's name",
			liveConfig.Fixtures.StandaloneSharedFolderName, fixtures[0].FolderItem.Name)
	}

	resolveShortcutTarget(t, shortcutFixtureWritable)
	resolveShortcutTarget(t, shortcutFixtureReadOnly)

	rawLink := liveConfig.Fixtures.SharedFolderLink
	if rawLink == "" {
		return
	}

	writableFixture := fixtures[0]
	cfgPath, env := writeSyncConfigForDriveID(t, writableFixture.RecipientDriveID, t.TempDir())
	rawStat := statSharedTargetJSON(t, cfgPath, env, "--account", writableFixture.RecipientEmail, rawLink)

	assertStatNamesSharedItem(t, &writableFixture.FolderItem, &rawStat)
}
