package config

import (
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

const (
	validatedStateTestUserID    = "user-123"
	validatedStateTestUser      = "User"
	validatedStateTestDriveUser = "drive-user"
)

// setConfigTestHome points HOME at a temp dir and clears the two XDG
// overrides the client reads, so every default path derives from that home
// whatever the shell running the tests exports (scripts/dev-env.sh sets both).
// HOME alone leaves a test reading and writing the directories those
// variables name.
func setConfigTestHome(t *testing.T) string {
	t.Helper()

	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_DATA_HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")

	return home
}

func testConfigLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

// Validates: R-3.1.5
func TestLoadValidatedState_RejectsConfiguredDriveMissingCatalogEntry(t *testing.T) {
	setConfigTestHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("personal:user-example-com")
	require.NoError(t, AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	seedCatalogAccount(t, cid, func(account *CatalogAccount) {
		account.UserID = validatedStateTestUserID
		account.DisplayName = "Test User"
	})

	_, _, err := LoadValidatedState(cfgPath, testConfigLogger())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is in "+cfgPath)
	assert.Contains(t, err.Error(), "not in onedrive-go's drive inventory")
	assert.Contains(t, err.Error(), "run 'onedrive-go drive add personal:user-example-com'",
		"drive add completes a section the inventory lacks, for every kind of drive")
}

// Validates: R-3.1.5
//
// A config given by --config under another name than config.toml is the
// file the refusal names, both where the drive is and where to remove it.
func TestLoadValidatedState_TheMissingDriveRefusalNamesTheConfigGiven(t *testing.T) {
	setConfigTestHome(t)

	cfgPath := filepath.Join(t.TempDir(), "work.toml")
	cid := synctest.CanonicalID("personal:user-example-com")
	require.NoError(t, AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))

	_, _, err := LoadValidatedState(cfgPath, testConfigLogger())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "drive personal:user-example-com is in "+cfgPath+" but not")
	assert.Contains(t, err.Error(), "remove its section from "+cfgPath)
	assert.NotContains(t, err.Error(), "config.toml")
}

// Validates: R-3.1.5
//
// Of several configured drives the inventory lacks, the refusal names the
// first in canonical ID order, the same one on every run.
func TestLoadValidatedState_NamesTheFirstConfiguredDriveMissingFromTheCatalog(t *testing.T) {
	setConfigTestHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	for _, name := range []string{"e", "c", "a", "d", "b"} {
		require.NoError(t, AppendDriveSectionForTest(t.Context(), cfgPath, synctest.CanonicalID("personal:"+name+"-example-com"), "~/"+name))
	}

	_, _, err := LoadValidatedState(cfgPath, testConfigLogger())
	require.ErrorContains(t, err, "drive personal:a-example-com is in "+cfgPath)
}

// Validates: R-3.1.5
func TestLoadValidatedState_RejectsDriveOwnerMissingCatalogAccount(t *testing.T) {
	setConfigTestHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("shared:user-example-com:drv123:item456")
	require.NoError(t, AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/Shared"))
	seedCatalogDrive(t, cid, nil)

	_, _, err := LoadValidatedState(cfgPath, testConfigLogger())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the account of drive shared:user-example-com:drv123:item456")
	assert.Contains(t, err.Error(), "missing from the catalog")
}

// Validates: R-4.8.3, R-4.8.4
//
// The commands that only show things warn about a sync folder that holds the
// client's own data, and go on.
func TestLoadValidatedState_WarnsOnceAboutASyncDirHoldingTheDataFolder(t *testing.T) {
	home := setConfigTestHome(t)
	syncFolder := filepath.Join(home, "OneDrive")
	t.Setenv("XDG_DATA_HOME", filepath.Join(syncFolder, "data"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "config"))
	cid := synctest.CanonicalID(managedFolderTestDrive)
	seedCatalogAccount(t, cid, nil)
	seedCatalogDrive(t, cid, nil)

	_, warnings, err := LoadValidatedState(
		writeTestConfig(t, "[\""+managedFolderTestDrive+"\"]\nsync_dir = \"~/OneDrive\"\n"), testConfigLogger())

	require.NoError(t, err)
	require.Len(t, warnings, 1)
	assert.Contains(t, warnings[0].Message, `drive "`+managedFolderTestDrive+`" sync_dir `+
		canonicalSyncDirPath(syncFolder)+refusalSyncDirHolds+canonicalSyncDirPath(DefaultDataDir()))
}

// Validates: R-2.10.45, R-2.10.46
func TestMarkAndClearAccountAuthRequirement(t *testing.T) {
	setConfigTestHome(t)

	cid := synctest.CanonicalID("personal:user-example-com")
	seedCatalogAccount(t, cid, func(account *CatalogAccount) {
		account.UserID = validatedStateTestUserID
		account.DisplayName = validatedStateTestUser
	})

	require.NoError(t, MarkAccountAuthRequired(t.Context(), DefaultDataDir(), cid, authstate.ReasonSyncAuthRejected))

	stored, err := LoadCatalog()
	require.NoError(t, err)
	account, found := stored.AccountByCanonicalID(cid)
	require.True(t, found)
	assert.Equal(t, authstate.ReasonSyncAuthRejected, account.AuthRequirementReason)

	require.NoError(t, ClearAccountAuthRequirement(t.Context(), DefaultDataDir(), cid))

	stored, err = LoadCatalog()
	require.NoError(t, err)
	account, found = stored.AccountByCanonicalID(cid)
	require.True(t, found)
	assert.Empty(t, account.AuthRequirementReason)
}

// A personal and a work or school account can share an address. Each one's
// sign-in requirement is marked, read and cleared on its own record, whichever
// of the two sorts first, and never on the other's.
//
// Validates: R-2.10.45, R-2.10.46, R-2.10.47
func TestAccountAuthRequirement_TwoAccountsAtOneAddressAreMarkedReadAndClearedApart(t *testing.T) {
	business := synctest.CanonicalID("business:user-example-com")
	personal := synctest.CanonicalID("personal:user-example-com")

	for _, pair := range [][2]driveid.CanonicalID{{business, personal}, {personal, business}} {
		account, other := pair[0], pair[1]
		t.Run(account.DriveType(), func(t *testing.T) {
			setConfigTestHome(t)
			seedCatalogAccount(t, account, nil)
			seedCatalogAccount(t, other, nil)
			required := func(cid driveid.CanonicalID) bool {
				t.Helper()
				has, err := LoadHasPersistedAccountAuthRequirement(DefaultDataDir(), cid)
				require.NoError(t, err)
				return has
			}

			require.NoError(t, MarkAccountAuthRequired(t.Context(), DefaultDataDir(), account, authstate.ReasonSyncAuthRejected))
			assert.True(t, required(account), "the account whose sign-in was refused is marked")
			assert.False(t, required(other), "the other account at the address is not")

			require.NoError(t, MarkAccountAuthRequired(t.Context(), DefaultDataDir(), other, authstate.ReasonSyncAuthRejected))
			require.NoError(t, ClearAccountAuthRequirement(t.Context(), DefaultDataDir(), account))
			assert.False(t, required(account), "the clear ends the account's own requirement")
			assert.True(t, required(other), "and keeps the other account's")
		})
	}
}
