package config

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// emailForTest is the address a test's account has: its ID is the address
// with dashes, user-example-com for user@example.com. Any other ID gets an
// address at example.com.
func emailForTest(cid driveid.CanonicalID) string {
	words := strings.Split(cid.AccountID(), "-")
	local := len(words) - 2
	if local < 1 {
		return cid.AccountID() + "@example.com"
	}

	return strings.Join(words[:local], "-") + "@" + strings.Join(words[local:], ".")
}

// catalogForTest is a catalog that has the account of each drive of cfg.
func catalogForTest(cfg *Config) *Catalog {
	catalog := DefaultCatalog()
	for cid := range cfg.Drives {
		account := catalog.OwnerOf(cid)
		if account.IsZero() {
			account = accountNamed(driveid.DriveTypePersonal, cid.AccountID())
		}
		catalog.UpsertAccount(&CatalogAccount{
			CanonicalID: account.String(), Email: emailForTest(cid), DriveType: account.DriveType(),
		})
	}

	return catalog
}

func storedCatalogForTest(t *testing.T) *Catalog {
	t.Helper()

	catalog, err := LoadCatalog()
	require.NoError(t, err)

	return catalog
}

func seedCatalogAccount(
	t *testing.T,
	cid driveid.CanonicalID,
	mutate func(*CatalogAccount),
) {
	t.Helper()

	require.NoError(t, UpdateCatalog(t.Context(), func(catalog *Catalog) error {
		account := CatalogAccount{
			CanonicalID: cid.String(),
			Email:       emailForTest(cid),
			DriveType:   cid.DriveType(),
		}
		if existing, found := catalog.AccountByCanonicalID(cid); found {
			account = existing
		}
		if mutate != nil {
			mutate(&account)
		}
		catalog.UpsertAccount(&account)
		return nil
	}))
}

func seedCatalogDrive(
	t *testing.T,
	cid driveid.CanonicalID,
	mutate func(*CatalogDrive),
) {
	t.Helper()

	require.NoError(t, UpdateCatalog(t.Context(), func(catalog *Catalog) error {
		drive := CatalogDrive{
			CanonicalID: cid.String(),
			DriveType:   cid.DriveType(),
		}
		if existing, found := catalog.DriveByCanonicalID(cid); found {
			drive = existing
		}
		if mutate != nil {
			mutate(&drive)
		}
		catalog.UpsertDrive(&drive)
		return nil
	}))
}

func loadCatalogAccount(t *testing.T, cid driveid.CanonicalID) (CatalogAccount, bool) {
	t.Helper()

	catalog, err := LoadCatalog()
	require.NoError(t, err)

	account, found := catalog.AccountByCanonicalID(cid)
	return account, found
}

func loadCatalogDrive(t *testing.T, cid driveid.CanonicalID) (CatalogDrive, bool) {
	t.Helper()

	catalog, err := LoadCatalog()
	require.NoError(t, err)

	drive, found := catalog.DriveByCanonicalID(cid)
	return drive, found
}
