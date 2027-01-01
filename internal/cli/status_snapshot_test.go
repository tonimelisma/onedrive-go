package cli

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func TestFilterStatusSnapshot_IntersectsAccountAndDriveSelectors(t *testing.T) {
	t.Parallel()

	aliceCID := synctest.CanonicalID("personal:alice-example-com")
	bobCID := synctest.CanonicalID("personal:bob-example-com")

	cfg := config.DefaultConfig()
	cfg.Drives[aliceCID] = config.Drive{SyncDir: "/sync/alice"}
	cfg.Drives[bobCID] = config.Drive{SyncDir: "/sync/bob"}

	filtered, err := filterStatusSnapshot(accountViewSnapshot{
		Config: cfg,
		Accounts: []accountView{
			{Email: "alice@example.com", AccountCanonicalID: aliceCID},
			{Email: "bob@example.com", AccountCanonicalID: bobCID},
		},
	}, &accountTarget{Label: "alice@example.com", Account: aliceCID}, []string{bobCID.String()}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	assert.Empty(t, filtered.Config.Drives, "account and drive filters should intersect, not widen to a union")
	require.Len(t, filtered.Accounts, 1)
	assert.Equal(t, "alice@example.com", filtered.Accounts[0].Email)
}

// Validates: R-2.10.4
//
// `status --drive` shows the drive asked for. The account's other drives were
// listed too, with the settings of a drive that has none.
func TestFilterStatusSnapshot_ADriveSelectorShowsOnlyThatDrive(t *testing.T) {
	t.Parallel()

	personal := synctest.CanonicalID("personal:alice-example-com")
	shared := synctest.CanonicalID("shared:alice-example-com:b!drive:01ITEM")
	business := synctest.CanonicalID("business:work-alice-example-com")

	cfg := config.DefaultConfig()
	for _, cid := range []driveid.CanonicalID{personal, shared, business} {
		cfg.Drives[cid] = config.Drive{SyncDir: "/sync/" + cid.DriveType()}
	}
	snapshot := accountViewSnapshot{
		Config: cfg,
		Accounts: []accountView{
			{Email: "alice@example.com", AccountCanonicalID: personal, ConfiguredDriveIDs: []driveid.CanonicalID{personal, shared}},
			// Another account at the same address.
			{Email: "alice@example.com", AccountCanonicalID: business, ConfiguredDriveIDs: []driveid.CanonicalID{business}},
		},
	}
	filtered, err := filterStatusSnapshot(snapshot, nil, []string{shared.String()}, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	require.Len(t, filtered.Accounts, 1)
	assert.Equal(t, personal, filtered.Accounts[0].AccountCanonicalID)
	assert.Equal(t, []driveid.CanonicalID{shared}, filtered.Accounts[0].ConfiguredDriveIDs)
	assert.Len(t, snapshot.Accounts[0].ConfiguredDriveIDs, 2, "the snapshot itself is left alone")
}

// A drive without a sync folder cannot sync, paused or not and whatever an
// earlier sync recorded: status says so and how to give it one, never to run a
// sync that would refuse it.
//
// Validates: R-2.10.4, R-3.3.2, R-4.8.6
func TestConfiguredDriveState_ADriveWithoutASyncFolderSaysHowToGiveItOne(t *testing.T) {
	setTestDriveHome(t)
	cid := synctest.CanonicalID("personal:alice-example-com")

	for name, paused := range map[string]bool{"syncing": false, "paused": true} {
		for state, recorded := range map[string]*syncStateInfo{
			"never synced": {NeverSynced: true}, "synced before": {FileCount: 7}, "with issues": {ConditionCount: 1},
		} {
			t.Run(name+" "+state, func(t *testing.T) {
				drive := config.Drive{Paused: &paused}
				querier := &mockSyncStateQuerier{state: recorded}
				assert.Equal(t, driveStateUnavailable, configuredDriveState(t.Context(), cid, &drive, querier).State)

				shown := buildConfiguredStatusDrive(t.Context(), config.DefaultCatalog(), cid, &drive, querier)
				var out bytes.Buffer
				require.NoError(t, printDriveStatus(&out, &shown, 0))
				assert.Contains(t, out.String(), "Status: Unavailable\n")
				assert.Contains(t, out.String(), "Reason: Cannot sync: it has no sync folder.\n")
				assert.Contains(t, out.String(), "Action: To give it one, run 'onedrive-go drive add "+cid.String()+
					"', or write sync_dir = \"/path/to/folder\" in its section of the config file.\n")
				assert.NotContains(t, out.String(), "onedrive-go sync'")

				document, err := json.Marshal(shown)
				require.NoError(t, err)
				assert.NotContains(t, string(document), cid.String(), "R-3.1.6")
			})
		}
	}
}

// Validates: R-2.10.4, R-3.3.2
//
// `status` and `drive list` say the same of a paused drive whose sync state
// cannot be read.
func TestConfiguredDriveState_APausedDriveWithAnUnreadableStoreIsUnavailable(t *testing.T) {
	setTestDriveHome(t)
	cid := synctest.CanonicalID("personal:alice-example-com")
	paused := true
	drive := config.Drive{Paused: &paused, SyncDir: "~/OneDrive"}
	querier := &mockSyncStateQuerier{state: &syncStateInfo{ReadError: "file is not a database"}}

	listed := configuredDriveState(t.Context(), cid, &drive, querier)
	shown := buildConfiguredStatusDrive(t.Context(), config.DefaultCatalog(), cid, &drive, querier)

	assert.Equal(t, driveStateUnavailable, listed.State)
	assert.Equal(t, driveStateUnavailable, shown.State)
}
