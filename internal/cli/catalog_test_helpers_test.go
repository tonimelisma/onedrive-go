package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// emailForTest is the address a test's account has: its ID is the address
// with dashes, user-example-com for user@example.com. A leading "work-" marks
// the work or school account at the address of the personal one. Any other ID
// gets an address at example.com.
func emailForTest(cid driveid.CanonicalID) string {
	words := strings.Split(strings.TrimPrefix(cid.AccountID(), "work-"), "-")
	local := len(words) - 2
	if local < 1 {
		return cid.AccountID() + "@example.com"
	}

	return strings.Join(words[:local], "-") + "@" + strings.Join(words[local:], ".")
}

// personalAccountAt is the personal account whose address emailForTest gives
// back as email.
func personalAccountAt(email string) driveid.CanonicalID {
	return synctest.CanonicalID(driveid.DriveTypePersonal + ":" + strings.NewReplacer("@", "-", ".", "-").Replace(email))
}

func seedCatalogAccount(
	t *testing.T,
	cid driveid.CanonicalID,
	mutate func(*config.CatalogAccount),
) {
	t.Helper()

	require.NoError(t, config.UpdateCatalog(t.Context(), func(catalog *config.Catalog) error {
		account := config.CatalogAccount{Email: emailForTest(cid)}
		if existing, found := catalog.AccountByCanonicalID(cid); found {
			account = existing
		}
		if mutate != nil {
			mutate(&account)
		}
		catalog.Accounts[cid] = account
		return nil
	}))
}

func seedCatalogDrive(
	t *testing.T,
	cid driveid.CanonicalID,
	mutate func(*config.CatalogDrive),
) {
	t.Helper()

	require.NoError(t, config.UpdateCatalog(t.Context(), func(catalog *config.Catalog) error {
		drive := config.CatalogDrive{}
		if existing, found := catalog.DriveByCanonicalID(cid); found {
			drive = existing
		}
		if mutate != nil {
			mutate(&drive)
		}
		catalog.Drives[cid] = drive
		return nil
	}))
}

func loadCatalogAccount(t *testing.T, cid driveid.CanonicalID) (config.CatalogAccount, bool) {
	t.Helper()

	catalog, err := config.LoadCatalog()
	require.NoError(t, err)

	account, found := catalog.AccountByCanonicalID(cid)
	return account, found
}

func loadCatalogDrive(t *testing.T, cid driveid.CanonicalID) (config.CatalogDrive, bool) {
	t.Helper()

	catalog, err := config.LoadCatalog()
	require.NoError(t, err)

	drive, found := catalog.DriveByCanonicalID(cid)
	return drive, found
}

// writeCatalogFileForTest plants a catalog file edited by hand, which the
// decoder then refuses, in the default data directory.
func writeCatalogFileForTest(t *testing.T, content string) {
	t.Helper()

	path := config.CatalogPathForDataDir(config.DefaultDataDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}
