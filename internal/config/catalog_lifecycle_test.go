package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

const (
	catalogLifecycleUserID      = "user-123"
	catalogLifecycleDisplayName = "Sample User"
)

// Validates: R-3.1.5, R-2.10.45
func TestClearAccountAuthRequirement_ClearsAuthRequirementAndPreservesInventory(t *testing.T) {
	setConfigTestHome(t)

	accountCID := driveid.MustCanonicalID("personal:user@example.com")
	seedCatalogAccount(t, accountCID, func(account *CatalogAccount) {
		account.UserID = catalogLifecycleUserID
		account.DisplayName = catalogLifecycleDisplayName
		account.AuthRequirementReason = authstate.ReasonSyncAuthRejected
	})
	seedCatalogDrive(t, accountCID, func(drive *CatalogDrive) {
		drive.PrimaryForAccount = true
	})

	require.NoError(t, ClearAccountAuthRequirement(t.Context(), DefaultDataDir(), accountCID))

	account, found := loadCatalogAccount(t, accountCID)
	require.True(t, found)
	assert.Empty(t, account.AuthRequirementReason)

	drive, found := loadCatalogDrive(t, accountCID)
	require.True(t, found)
	assert.True(t, drive.PrimaryForAccount)
}

// Validates: R-3.1.5, R-3.5.2
func TestApplyPurgeLogout_LeavesTheOtherAccountAtTheSameAddress(t *testing.T) {
	setConfigTestHome(t)

	personal := driveid.MustCanonicalID("personal:shared-address@example.com")
	business := driveid.MustCanonicalID("business:shared-address@example.com")
	seedCatalogAccount(t, personal, nil)
	seedCatalogAccount(t, business, nil)
	seedCatalogDrive(t, personal, func(drive *CatalogDrive) { drive.PrimaryForAccount = true })
	seedCatalogDrive(t, business, func(drive *CatalogDrive) { drive.PrimaryForAccount = true })

	require.NoError(t, ApplyPurgeLogout(t.Context(), DefaultDataDir(), business))

	_, found := loadCatalogAccount(t, business)
	assert.False(t, found)
	_, found = loadCatalogDrive(t, business)
	assert.False(t, found)
	_, found = loadCatalogAccount(t, personal)
	assert.True(t, found, "the personal account at the same address stays")
	_, found = loadCatalogDrive(t, personal)
	assert.True(t, found, "the personal account's drive stays")
}

// Validates: R-3.1.5
func TestApplyPurgeLogout_RemovesAccountAndOwnedDrives(t *testing.T) {
	setConfigTestHome(t)

	accountCID := driveid.MustCanonicalID("business:user@example.com")
	otherCID := driveid.MustCanonicalID("business:other@example.com")
	ownedDriveCID := driveid.MustCanonicalID("sharepoint:user@example.com:site-123:Docs")
	otherDriveCID := driveid.MustCanonicalID("sharepoint:other@example.com:site-456:Docs")

	seedCatalogAccount(t, accountCID, nil)
	seedCatalogAccount(t, otherCID, nil)
	seedCatalogDrive(t, accountCID, func(drive *CatalogDrive) {
		drive.PrimaryForAccount = true
	})
	seedCatalogDrive(t, ownedDriveCID, func(drive *CatalogDrive) {
		drive.OwnerAccountCanonical = accountCID.String()
	})
	seedCatalogDrive(t, otherDriveCID, func(drive *CatalogDrive) {
		drive.OwnerAccountCanonical = otherCID.String()
	})

	require.NoError(t, ApplyPurgeLogout(t.Context(), DefaultDataDir(), accountCID))

	_, found := loadCatalogAccount(t, accountCID)
	assert.False(t, found)
	_, found = loadCatalogDrive(t, accountCID)
	assert.False(t, found)
	_, found = loadCatalogDrive(t, ownedDriveCID)
	assert.False(t, found)

	otherAccount, found := loadCatalogAccount(t, otherCID)
	require.True(t, found)
	assert.Equal(t, otherCID.Email(), otherAccount.Email)
	otherDrive, found := loadCatalogDrive(t, otherDriveCID)
	require.True(t, found)
	assert.Equal(t, otherCID.String(), otherDrive.OwnerAccountCanonical)
}

// Validates: R-3.1.5
func TestPruneDriveAfterPurge_KeepsPrimaryDriveButDeletesNonPrimaryDrive(t *testing.T) {
	setConfigTestHome(t)

	accountCID := driveid.MustCanonicalID("business:user@example.com")
	primaryCID := driveid.MustCanonicalID("business:user@example.com")
	secondaryCID := driveid.MustCanonicalID("sharepoint:user@example.com:site-123:Docs")

	seedCatalogAccount(t, accountCID, func(account *CatalogAccount) {
		account.PrimaryDriveCanonical = primaryCID.String()
	})
	seedCatalogDrive(t, primaryCID, func(drive *CatalogDrive) {
		drive.OwnerAccountCanonical = accountCID.String()
		drive.PrimaryForAccount = true
	})
	seedCatalogDrive(t, secondaryCID, func(drive *CatalogDrive) {
		drive.OwnerAccountCanonical = accountCID.String()
	})

	require.NoError(t, PruneDriveAfterPurge(t.Context(), DefaultDataDir(), primaryCID))
	require.NoError(t, PruneDriveAfterPurge(t.Context(), DefaultDataDir(), secondaryCID))

	primaryDrive, found := loadCatalogDrive(t, primaryCID)
	require.True(t, found, "the primary drive stays as the account's inventory anchor")
	assert.True(t, primaryDrive.PrimaryForAccount)

	_, found = loadCatalogDrive(t, secondaryCID)
	assert.False(t, found)
}

func TestAuthenticatedAccounts_AreThoseWithATokenFile(t *testing.T) {
	setConfigTestHome(t)

	firstCID := driveid.MustCanonicalID("business:duplicate@example.com")
	secondCID := driveid.MustCanonicalID("personal:duplicate@example.com")
	seedCatalogAccount(t, firstCID, nil)
	seedCatalogAccount(t, secondCID, nil)

	tokenPath := DriveTokenPath(secondCID)
	require.NoError(t, os.MkdirAll(filepath.Dir(tokenPath), 0o700))
	require.NoError(t, os.WriteFile(tokenPath, []byte("{}"), 0o600))

	accounts, err := AuthenticatedAccounts(DefaultDataDir())
	require.NoError(t, err)
	assert.Equal(t, []driveid.CanonicalID{secondCID}, accounts)

	require.NoError(t, os.WriteFile(DriveTokenPath(firstCID), []byte("{}"), 0o600))
	accounts, err = AuthenticatedAccounts(DefaultDataDir())
	require.NoError(t, err)
	assert.Equal(t, []driveid.CanonicalID{firstCID, secondCID}, accounts, "one email, two accounts")
}
