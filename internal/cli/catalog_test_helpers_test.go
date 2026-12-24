package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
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
	return driveid.MustCanonicalID(driveid.DriveTypePersonal + ":" + strings.NewReplacer("@", "-", ".", "-").Replace(email))
}

func seedCatalogAccount(
	t *testing.T,
	cid driveid.CanonicalID,
	mutate func(*config.CatalogAccount),
) {
	t.Helper()

	require.NoError(t, config.UpdateCatalog(t.Context(), func(catalog *config.Catalog) error {
		account := config.CatalogAccount{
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
	mutate func(*config.CatalogDrive),
) {
	t.Helper()

	require.NoError(t, config.UpdateCatalog(t.Context(), func(catalog *config.Catalog) error {
		drive := config.CatalogDrive{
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

// writeCatalogFileForTest writes catalog to the catalog file of the default
// data directory as it is, without the checks a product write runs, to plant
// a catalog edited by hand that the decoder then refuses.
func writeCatalogFileForTest(t *testing.T, catalog *config.Catalog) {
	t.Helper()

	data, err := json.Marshal(catalog)
	require.NoError(t, err)
	path := config.CatalogPathForDataDir(config.DefaultDataDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, data, 0o600))
}
