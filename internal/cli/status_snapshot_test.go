package cli

import (
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

func TestFilterStatusSnapshot_IntersectsAccountAndDriveSelectors(t *testing.T) {
	t.Parallel()

	aliceCID := driveid.MustCanonicalID("personal:alice-example-com")
	bobCID := driveid.MustCanonicalID("personal:bob-example-com")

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

	personal := driveid.MustCanonicalID("personal:alice-example-com")
	shared := driveid.MustCanonicalID("shared:alice-example-com:b!drive:01ITEM")
	business := driveid.MustCanonicalID("business:work-alice-example-com")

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

// Validates: R-2.10.4, R-3.3.2
//
// `status` and `drive list` say the same of a paused drive whose sync state
// cannot be read.
func TestConfiguredDriveState_APausedDriveWithAnUnreadableStoreIsUnavailable(t *testing.T) {
	setTestDriveHome(t)
	cid := driveid.MustCanonicalID("personal:alice-example-com")
	paused := true
	drive := config.Drive{Paused: &paused}
	querier := &mockSyncStateQuerier{state: &syncStateInfo{ReadError: "file is not a database"}}

	listed := configuredDriveState(t.Context(), cid, &drive, querier)
	shown := buildConfiguredStatusDrive(t.Context(), config.DefaultConfig(), config.DefaultCatalog(), cid, &drive, querier)

	assert.Equal(t, driveStateUnavailable, listed.State)
	assert.Equal(t, driveStateUnavailable, shown.State)
}
