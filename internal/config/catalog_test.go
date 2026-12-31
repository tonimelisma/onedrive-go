package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func TestLoadCatalog_RejectsAFileItDoesNotKnow(t *testing.T) {
	tests := []struct{ name, content, want string }{
		{"no version", `{"accounts":{},"drives":{}}`, "has schema version 0"},
		{"another version", `{"schema_version":1,"accounts":{"other shape":{}},"former":[]}`, "has schema version 1, and this onedrive-go reads version 2; remove the file and run 'onedrive-go login'"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setConfigTestHome(t)

			path := CatalogPathForDataDir(DefaultDataDir())
			require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
			require.NoError(t, os.WriteFile(path, []byte(tt.content), 0o600))

			_, err := LoadCatalog()
			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
		})
	}
}

func TestSaveCatalog_WritesSchemaVersion(t *testing.T) {
	dataDir := t.TempDir()

	require.NoError(t, saveCatalogForDataDir(dataDir, &Catalog{}))
	loaded, err := LoadCatalogForDataDir(dataDir)
	require.NoError(t, err)
	assert.Equal(t, catalogSchema, loaded.SchemaVersion)
}

// catalogWithCopies is a catalog as version 0.1.278 writes it: it says again,
// in fields of their own, what the record's key or the drive's record says.
const catalogWithCopies = `{
  "schema_version": 2,
  "accounts": {
    "business:b-example-com": {
      "canonical_id": "business:b-example-com",
      "email": "b@example.com",
      "drive_type": "business",
      "user_id": "user-b",
      "display_name": "B Example",
      "org_name": "Example Org",
      "primary_drive_id": "b!drive-b",
      "primary_drive_canonical_id": "business:b-example-com",
      "auth_requirement_reason": "sync_auth_rejected"
    },
    "personal:a-example-com": {
      "canonical_id": "personal:a-example-com",
      "email": "a@example.com",
      "drive_type": "personal",
      "user_id": "user-a",
      "display_name": "A Example",
      "primary_drive_id": "00a1b2c3d4e5f607",
      "primary_drive_canonical_id": "personal:a-example-com",
      "identity_check_due_at": "2026-12-27T01:00:00Z"
    }
  },
  "drives": {
    "business:b-example-com": {
      "canonical_id": "business:b-example-com",
      "drive_type": "business",
      "cached_at": "2026-12-26T01:00:00Z",
      "primary_for_account": true,
      "remote_drive_id": "b!drive-b"
    },
    "personal:a-example-com": {
      "canonical_id": "personal:a-example-com",
      "drive_type": "personal",
      "cached_at": "2026-12-26T01:00:00Z",
      "primary_for_account": true,
      "remote_drive_id": "00a1b2c3d4e5f607"
    }
  }
}`

// Validates: R-4.1.4
//
// A catalog with fields this version does not know keeps every login and
// every drive's ID, so nobody signs in again; the next write leaves the
// unknown fields out.
func TestLoadCatalog_KeepsEveryLoginOfAFileWithFieldsItDoesNotKnow(t *testing.T) {
	setConfigTestHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	personal := synctest.CanonicalID("personal:a-example-com")
	business := synctest.CanonicalID("business:b-example-com")
	require.NoError(t, AppendDriveSectionForTest(t.Context(), cfgPath, personal, "~/A"))
	require.NoError(t, AppendDriveSectionForTest(t.Context(), cfgPath, business, "~/B"))
	path := CatalogPathForDataDir(DefaultDataDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(catalogWithCopies), 0o600))

	wantAccounts := map[string]CatalogAccount{
		personal.String(): {
			CanonicalID: personal.String(), Email: "a@example.com", UserID: "user-a", DisplayName: "A Example",
			IdentityCheckDueAt: "2026-12-27T01:00:00Z",
		},
		business.String(): {
			CanonicalID: business.String(), Email: "b@example.com", UserID: "user-b", DisplayName: "B Example",
			OrgName: "Example Org", AuthRequirementReason: authstate.ReasonSyncAuthRejected,
		},
	}
	assertSameDrives := func(message string) {
		state, _, err := LoadValidatedState(cfgPath, testConfigLogger())
		require.NoError(t, err, message)
		assert.Equal(t, wantAccounts, state.Catalog.Accounts, message)
		for cid, want := range map[driveid.CanonicalID]string{personal: "00a1b2c3d4e5f607", business: "b!drive-b"} {
			resolved, err := ResolveDrive(EnvOverrides{},
				CLIOverrides{ConfigPath: cfgPath, Drive: cid.String()}, testConfigLogger())
			require.NoError(t, err, message)
			assert.Equal(t, driveid.New(want), resolved.DriveID, message)
		}
	}

	assertSameDrives("as it was written")

	require.NoError(t, UpdateCatalog(t.Context(), func(*Catalog) error { return nil }))
	assertSameDrives("after a write")
	written, err := localpath.ReadFile(path)
	require.NoError(t, err)
	for _, field := range []string{
		"canonical_id", "drive_type", "primary_drive_id", "primary_drive_canonical_id", "cached_at", "primary_for_account",
	} {
		assert.NotContains(t, string(written), `"`+field+`"`)
	}
}

func TestLoadCatalog_RejectsTrailingJSON(t *testing.T) {
	setConfigTestHome(t)

	path := CatalogPathForDataDir(DefaultDataDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte("{\"schema_version\":2,\"accounts\":{},\"drives\":{}}\n{}"), 0o600))

	_, err := LoadCatalog()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "trailing data after top-level object")
}

const (
	catalogTestAccount = "personal:a-example-com"
	catalogTestLibrary = "sharepoint:a-example-com:site:Docs"
)

// wellFormedCatalogForTest is a catalog every reader accepts: one account,
// its primary drive and one more drive it owns.
func wellFormedCatalogForTest() *Catalog {
	catalog := DefaultCatalog()
	catalog.UpsertAccount(&CatalogAccount{
		CanonicalID: catalogTestAccount,
		Email:       "a@example.com",
	})
	catalog.UpsertDrive(&CatalogDrive{
		CanonicalID: catalogTestAccount,
	})
	catalog.UpsertDrive(&CatalogDrive{
		CanonicalID: catalogTestLibrary,
	})

	return catalog
}

// malformedCatalogCase spoils one key of a well-formed catalog.
type malformedCatalogCase struct {
	name    string
	spoil   func(catalog *Catalog)
	wantKey string
}

// addDriveRecord adds a drive record under key.
func addDriveRecord(catalog *Catalog, key string) {
	catalog.Drives[key] = CatalogDrive{CanonicalID: key}
}

// malformedCatalogAccount is a catalog with an account key that is no drive ID.
func malformedCatalogAccount() malformedCatalogCase {
	return malformedCatalogCase{
		name: "an account key",
		spoil: func(catalog *Catalog) {
			catalog.Accounts["a@example.com"] = CatalogAccount{CanonicalID: "a@example.com", Email: "a@example.com"}
		},
		wantKey: "a@example.com",
	}
}

// malformedCatalogDrives is one case per kind of drive key that is no drive ID,
// and one per way a SharePoint ID can lack a part.
func malformedCatalogDrives() []malformedCatalogCase {
	return []malformedCatalogCase{
		{
			name:    "a drive key",
			spoil:   func(catalog *Catalog) { addDriveRecord(catalog, "drive-123") },
			wantKey: "drive-123",
		},
		{
			name:    "a drive key with a trailing colon",
			spoil:   func(catalog *Catalog) { addDriveRecord(catalog, "sharepoint:a-example-com:") },
			wantKey: "sharepoint:a-example-com:",
		},
		{
			name:    "a drive key with an empty site",
			spoil:   func(catalog *Catalog) { addDriveRecord(catalog, "sharepoint:a-example-com::Docs") },
			wantKey: "sharepoint:a-example-com::Docs",
		},
		{
			name:    "a drive key with an empty library",
			spoil:   func(catalog *Catalog) { addDriveRecord(catalog, "sharepoint:a-example-com:site:") },
			wantKey: "sharepoint:a-example-com:site:",
		},
		{
			name:    "a drive key without a library",
			spoil:   func(catalog *Catalog) { addDriveRecord(catalog, "sharepoint:a-example-com:site") },
			wantKey: "sharepoint:a-example-com:site",
		},
	}
}

func assertCatalogIDRefusal(t *testing.T, err error, path string, tc *malformedCatalogCase) {
	t.Helper()

	require.Error(t, err)
	assert.Contains(t, err.Error(), path, "the error names the file")
	assert.Contains(t, err.Error(), `"`+tc.wantKey+`"`, "the error names the record")
	assert.Contains(t, err.Error(), "key is not a drive ID")
	assert.Contains(t, err.Error(), "onedrive-go login", "the error says how to recover")
}

// writeSpoiledCatalog writes the well-formed catalog as tc spoils it, past the
// checks of a product write, and returns its path.
func writeSpoiledCatalog(t *testing.T, dataDir string, tc *malformedCatalogCase) string {
	t.Helper()

	catalog := wellFormedCatalogForTest()
	tc.spoil(catalog)
	data, err := json.Marshal(catalog)
	require.NoError(t, err)
	path := CatalogPathForDataDir(dataDir)
	require.NoError(t, os.WriteFile(path, data, 0o600))

	return path
}

// Validates: R-4.1.4, R-4.1.5
func TestDecodeCatalog_RefusesAMalformedAccountID(t *testing.T) {
	dataDir := t.TempDir()
	tc := malformedCatalogAccount()
	path := writeSpoiledCatalog(t, dataDir, &tc)

	_, err := LoadCatalogForDataDir(dataDir)
	assertCatalogIDRefusal(t, err, path, &tc)
}

// Validates: R-3.2.5, R-4.1.4
func TestDecodeCatalog_PassesOverADriveRecordThatNamesNoDrive(t *testing.T) {
	for _, tc := range malformedCatalogDrives() {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			path := writeSpoiledCatalog(t, dataDir, &tc)
			want := wellFormedCatalogForTest()
			want.normalize()

			loaded, err := LoadCatalogForDataDir(dataDir)
			require.NoError(t, err)
			assert.Equal(t, []string{tc.wantKey}, loaded.PassedOver)
			assert.Equal(t, want.Accounts, loaded.Accounts)
			assert.Equal(t, want.Drives, loaded.Drives)

			require.NoError(t, UpdateCatalogForDataDir(t.Context(), dataDir, func(*Catalog) error { return nil }))
			data, err := localpath.ReadFile(path)
			require.NoError(t, err)
			assert.NotContains(t, string(data), `"`+tc.wantKey+`"`, "the next write leaves it out")
		})
	}
}

// Validates: R-4.1.4, R-4.1.5
func TestUpdateCatalog_RefusesToStoreAMalformedCanonicalID(t *testing.T) {
	for _, tc := range append(malformedCatalogDrives(), malformedCatalogAccount()) {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := t.TempDir()
			require.NoError(t, saveCatalogForDataDir(dataDir, wellFormedCatalogForTest()))
			path := CatalogPathForDataDir(dataDir)
			before, err := localpath.ReadFile(path)
			require.NoError(t, err)

			err = UpdateCatalogForDataDir(t.Context(), dataDir, func(catalog *Catalog) error {
				tc.spoil(catalog)
				return nil
			})
			assertCatalogIDRefusal(t, err, path, &tc)

			after, err := localpath.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, before, after, "a refused write leaves the file as it was")
		})
	}
}

// Validates: R-4.1.4
func TestDecodeCatalog_AcceptsWhatTheWritersWrite(t *testing.T) {
	dataDir := t.TempDir()
	require.NoError(t, saveCatalogForDataDir(dataDir, wellFormedCatalogForTest()))

	loaded, err := LoadCatalogForDataDir(dataDir)
	require.NoError(t, err)
	assert.Len(t, loaded.Drives, 2)
}
