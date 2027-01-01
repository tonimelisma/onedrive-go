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
	_, err := LoadCatalogForDataDir(dataDir)
	require.NoError(t, err)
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

	wantAccounts := map[driveid.CanonicalID]CatalogAccount{
		personal: {
			Email: "a@example.com", UserID: "user-a", DisplayName: "A Example",
			IdentityCheckDueAt: "2026-12-27T01:00:00Z",
		},
		business: {
			Email: "b@example.com", UserID: "user-b", DisplayName: "B Example",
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

// wellFormedCatalogForTest is a catalog every reader accepts: one account,
// its primary drive and one more drive it owns.
func wellFormedCatalogForTest() *Catalog {
	catalog := DefaultCatalog()
	account := synctest.CanonicalID("personal:a-example-com")
	catalog.Accounts[account] = CatalogAccount{Email: "a@example.com"}
	catalog.Drives[account] = CatalogDrive{}
	catalog.Drives[synctest.CanonicalID("sharepoint:a-example-com:site:Docs")] = CatalogDrive{}

	return catalog
}

// writeSpoiledCatalog writes the well-formed catalog with one more record in
// table ("accounts" or "drives"), whose key is no drive ID, and returns its path.
func writeSpoiledCatalog(t *testing.T, dataDir, table, key string) string {
	t.Helper()

	path := CatalogPathForDataDir(dataDir)
	data, err := encodeCatalog(path, wellFormedCatalogForTest())
	require.NoError(t, err)
	var file map[string]any
	require.NoError(t, json.Unmarshal(data, &file))
	records, ok := file[table].(map[string]any)
	require.True(t, ok)
	records[key] = map[string]any{}
	data, err = json.Marshal(file)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, data, 0o600))

	return path
}

// Validates: R-4.1.4, R-4.1.5
func TestDecodeCatalog_RefusesAMalformedAccountID(t *testing.T) {
	dataDir := t.TempDir()
	path := writeSpoiledCatalog(t, dataDir, "accounts", "a@example.com")

	_, err := LoadCatalogForDataDir(dataDir)
	require.ErrorIs(t, err, ErrInvalidConfig)
	assert.EqualError(t, err, "catalog "+path+`: accounts["a@example.com"] key is not a drive ID `+
		`(driveid: canonical ID "a@example.com" must be "type:account" format); `+
		"correct or remove that entry, or remove the file and run 'onedrive-go login' for each account")
}

// Validates: R-3.2.5, R-4.1.4
func TestDecodeCatalog_PassesOverADriveRecordThatNamesNoDrive(t *testing.T) {
	for name, key := range map[string]string{
		"no type":          "drive-123",
		"a trailing colon": "sharepoint:a-example-com:",
		"an empty site":    "sharepoint:a-example-com::Docs",
		"an empty library": "sharepoint:a-example-com:site:",
		"no library":       "sharepoint:a-example-com:site",
	} {
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			path := writeSpoiledCatalog(t, dataDir, "drives", key)
			want := wellFormedCatalogForTest()

			loaded, err := LoadCatalogForDataDir(dataDir)
			require.NoError(t, err)
			assert.Equal(t, []string{key}, loaded.PassedOver)
			assert.Equal(t, want.Accounts, loaded.Accounts)
			assert.Equal(t, want.Drives, loaded.Drives)

			require.NoError(t, UpdateCatalogForDataDir(t.Context(), dataDir, func(*Catalog) error { return nil }))
			data, err := localpath.ReadFile(path)
			require.NoError(t, err)
			assert.NotContains(t, string(data), `"`+key+`"`, "the next write leaves it out")
		})
	}
}

// A record can be under no ID at all, and under no other key that is no drive ID.
//
// Validates: R-4.1.4, R-4.1.5
func TestUpdateCatalog_RefusesToStoreARecordWithoutAnID(t *testing.T) {
	for name, spoil := range map[string]func(*Catalog){
		"account": func(catalog *Catalog) { catalog.Accounts[driveid.CanonicalID{}] = CatalogAccount{} },
		"drive":   func(catalog *Catalog) { catalog.Drives[driveid.CanonicalID{}] = CatalogDrive{} },
	} {
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			require.NoError(t, saveCatalogForDataDir(dataDir, wellFormedCatalogForTest()))
			path := CatalogPathForDataDir(dataDir)
			before, err := localpath.ReadFile(path)
			require.NoError(t, err)

			err = UpdateCatalogForDataDir(t.Context(), dataDir, func(catalog *Catalog) error {
				spoil(catalog)
				return nil
			})
			require.ErrorContains(t, err, path)
			require.ErrorContains(t, err, "a record has no drive ID")

			after, err := localpath.ReadFile(path)
			require.NoError(t, err)
			assert.Equal(t, before, after, "a refused write leaves the file as it was")
		})
	}
}

// The file's JSON, to the byte: another version of the program reads it.
//
// Validates: R-4.1.4
func TestSaveCatalog_WritesTheseBytes(t *testing.T) {
	dataDir := t.TempDir()
	catalog := wellFormedCatalogForTest()
	catalog.Drives[synctest.CanonicalID("shared:a-example-com:b!d&1:01<ITEM>")] = CatalogDrive{RemoteDriveID: "b!d&1"}
	require.NoError(t, saveCatalogForDataDir(dataDir, catalog))

	data, err := localpath.ReadFile(CatalogPathForDataDir(dataDir))
	require.NoError(t, err)
	want := `{
  "schema_version": 2,
  "accounts": {
    "personal:a-example-com": {
      "email": "a@example.com"
    }
  },
  "drives": {
    "personal:a-example-com": {},
    "shared:a-example-com:b!d\u00261:01\u003cITEM\u003e": {
      "remote_drive_id": "b!d\u00261"
    },
    "sharepoint:a-example-com:site:Docs": {}
  }
}`
	assert.Equal(t, want, string(data))
}

// Validates: R-4.1.4
func TestDecodeCatalog_AcceptsWhatTheWritersWrite(t *testing.T) {
	dataDir := t.TempDir()
	require.NoError(t, saveCatalogForDataDir(dataDir, wellFormedCatalogForTest()))

	loaded, err := LoadCatalogForDataDir(dataDir)
	require.NoError(t, err)
	assert.Len(t, loaded.Drives, 2)
}
