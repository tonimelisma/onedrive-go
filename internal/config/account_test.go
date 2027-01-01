package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

const (
	accountTestUser     = "0123456789abcdef"
	accountTestAddress  = "user@example.com"
	accountTestNewEmail = "renamed@example.org"
)

// accountForTest is the account of a Graph user, as a sign-in names it.
func accountForTest(t *testing.T, driveType, userID string) driveid.CanonicalID {
	t.Helper()

	accountID, err := driveid.AccountID(driveType, userID)
	require.NoError(t, err)

	return synctest.CanonicalID(driveType + ":" + accountID)
}

// filesUnder is every file below dir with its content.
func filesUnder(t *testing.T, dir string) map[string]string {
	t.Helper()

	files := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, readErr := os.ReadFile(path) //nolint:gosec // a file the test itself wrote
		require.NoError(t, readErr)
		files[path] = string(data)

		return nil
	}))

	return files
}

// An account's address is one field of its catalog record. A new one is
// written there and nowhere else: the sign-in file, the state database and
// the config section keep their names, since the account's ID names them.
//
// Validates: R-3.7.1, R-3.7.2
func TestRecordAccountIdentityCheck_ANewAddressChangesTheCatalogRecordAlone(t *testing.T) {
	home := setConfigTestHome(t)
	account := accountForTest(t, driveid.DriveTypePersonal, accountTestUser)
	seedCatalogAccount(t, account, func(record *CatalogAccount) {
		record.Email = accountTestAddress
		record.UserID = accountTestUser
	})
	seedCatalogDrive(t, account, nil)
	cfgPath := filepath.Join(home, "config.toml")
	require.NoError(t, AppendDriveSectionForTest(t.Context(), cfgPath, account, "~/OneDrive"))
	for _, path := range []string{DriveTokenPath(account), DriveStatePath(account)} {
		require.NoError(t, os.WriteFile(path, []byte("kept"), 0o600))
	}
	before := filesUnder(t, home)

	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	check, err := RecordAccountIdentityCheck(t.Context(), account, now,
		&AccountIdentity{UserID: accountTestUser, Email: accountTestNewEmail})
	require.NoError(t, err)
	assert.Equal(t, IdentityCheck{PreviousEmail: accountTestAddress}, check)

	record, found := loadCatalogAccount(t, account)
	require.True(t, found)
	assert.Equal(t, accountTestNewEmail, record.Email)
	assert.False(t, record.IdentityCheckDue(now.Add(time.Hour)))

	after := filesUnder(t, home)
	catalogPath := CatalogPathForDataDir(DefaultDataDir())
	delete(before, catalogPath)
	delete(after, catalogPath)
	assert.Equal(t, before, after, "no other file changed or moved")

	check, err = RecordAccountIdentityCheck(t.Context(), account, now,
		&AccountIdentity{UserID: accountTestUser, Email: accountTestNewEmail})
	require.NoError(t, err)
	assert.Zero(t, check, "the same address again is no change")
}

// An answer that names another user is not the account's, so its address is
// not taken; an unanswered check only moves the next one.
//
// Validates: R-3.7.4, R-6.8.31
func TestRecordAccountIdentityCheck_KeepsTheAddressWithoutTheAccountsOwnAnswer(t *testing.T) {
	setConfigTestHome(t)
	account := accountForTest(t, driveid.DriveTypeBusiness, accountTestUser)
	seedCatalogAccount(t, account, func(record *CatalogAccount) { record.Email = accountTestAddress })
	now := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)

	for name, tc := range map[string]struct {
		answer *AccountIdentity
		want   IdentityCheck
	}{
		"another user": {
			answer: &AccountIdentity{UserID: "fedcba9876543210", Email: accountTestNewEmail},
			want:   IdentityCheck{OtherAccount: true},
		},
		"no user":    {answer: &AccountIdentity{Email: accountTestNewEmail}, want: IdentityCheck{OtherAccount: true}},
		"no address": {answer: &AccountIdentity{UserID: accountTestUser}},
		"no answer":  {},
	} {
		t.Run(name, func(t *testing.T) {
			check, err := RecordAccountIdentityCheck(t.Context(), account, now, tc.answer)
			require.NoError(t, err)
			assert.Equal(t, tc.want, check)
			record, _ := loadCatalogAccount(t, account)
			assert.Equal(t, accountTestAddress, record.Email)
			assert.False(t, record.IdentityCheckDue(now.Add(time.Minute)))
		})
	}

	unknown := accountForTest(t, driveid.DriveTypePersonal, "fedcba9876543210")
	check, err := RecordAccountIdentityCheck(t.Context(), unknown, now,
		&AccountIdentity{UserID: "fedcba9876543210", Email: accountTestNewEmail})
	require.NoError(t, err)
	assert.Zero(t, check)
	_, found := loadCatalogAccount(t, unknown)
	assert.False(t, found, "an account the catalog does not hold is not added")
}

// Two accounts can have one address. Each has its own files and drives, and
// the address alone selects neither: the refusal lists the IDs that do.
//
// Validates: R-3.2.6, R-3.2.7
func TestTwoAccountsAtOneAddress_ShareNothingAndTheAddressNamesNeither(t *testing.T) {
	setConfigTestHome(t)
	personal := accountForTest(t, driveid.DriveTypePersonal, accountTestUser)
	business := accountForTest(t, driveid.DriveTypeBusiness, accountTestUser)
	assert.NotEqual(t, personal.AccountID(), business.AccountID())
	assert.NotEqual(t, DriveTokenPath(personal), DriveTokenPath(business))
	assert.NotEqual(t, DriveStatePath(personal), DriveStatePath(business))

	cfg := DefaultConfig()
	for _, account := range []driveid.CanonicalID{personal, business} {
		seedCatalogAccount(t, account, func(record *CatalogAccount) { record.Email = accountTestAddress })
		cfg.Drives[account] = Drive{}
	}
	catalog := storedCatalogForTest(t)
	assert.Equal(t, []driveid.CanonicalID{business, personal}, catalog.AccountsWithEmail("User@Example.com"))
	assert.Empty(t, catalog.AccountsWithEmail("other@example.com"))
	assert.Empty(t, catalog.AccountsWithEmail(""))

	_, _, err := MatchDrive(cfg, catalog, accountTestAddress, testLogger(t))
	require.ErrorContains(t, err, "ambiguous")
	require.ErrorContains(t, err, personal.String())
	require.ErrorContains(t, err, business.String())

	selected, _, err := MatchDrive(cfg, catalog, business.String(), testLogger(t))
	require.NoError(t, err)
	assert.Equal(t, business, selected)
}

// A drive without a display_name goes by its account's address, the one the
// catalog has now, and one with a display_name keeps that.
//
// Validates: R-3.7.2
func TestDriveDisplayName_ShowsTheAddressTheAccountHasNow(t *testing.T) {
	setConfigTestHome(t)
	account := accountForTest(t, driveid.DriveTypePersonal, accountTestUser)
	cfg := DefaultConfig()
	cfg.Drives[account] = Drive{}

	for _, address := range []string{accountTestAddress, accountTestNewEmail} {
		seedCatalogAccount(t, account, func(record *CatalogAccount) { record.Email = address })
		catalog := storedCatalogForTest(t)
		assert.Equal(t, address, catalog.DriveDisplayName(account, &Drive{}))
		assert.Equal(t, "Home", catalog.DriveDisplayName(account, &Drive{DisplayName: "Home"}))

		selected, _, err := MatchDrive(cfg, catalog, address, testLogger(t))
		require.NoError(t, err)
		assert.Equal(t, account, selected)
	}

	assert.Equal(t, account.AccountID(), DefaultCatalog().AccountLabel(account), "the ID stands in for an unknown address")
}

// Validates: R-3.2.7, R-3.3.5
func TestAddDrive_ANewSectionCarriesTheAccountsAddressAsAComment(t *testing.T) {
	f := newEnrollFixture(t, true)
	req := f.loginRequest()
	req.Login.Email = accountTestAddress
	_, err := AddDrive(t.Context(), &req, testLogger(t))
	require.NoError(t, err)

	assert.Contains(t, string(readFileState(t, f.configPath).data),
		"[\""+enrollTestLoginAccount+"\"] # "+accountTestAddress+"\n")
}
