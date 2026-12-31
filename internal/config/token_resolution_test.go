package config

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-3.4.3
//
// A personal or business drive owns its sign-in, a SharePoint library uses the
// business account's, and a shared folder uses the account its catalog record
// names. A drive whose account is unknown has no token file.
func TestTokenAccount_OfEveryDriveKind(t *testing.T) {
	const shared = "shared:alice-outlook-com:b!abc123:01DEFGH"

	for _, tc := range []struct {
		name  string
		drive string
		owner string // the catalog record's owner account; empty leaves it out
		seed  bool   // whether the drive has a catalog record
		want  string // the account; empty for none
		file  string
	}{
		{name: "personal", drive: "personal:user-example-com", want: "personal:user-example-com", file: "token_personal_user-example-com.json"},
		{name: "business", drive: "business:alice-contoso-com", want: "business:alice-contoso-com", file: "token_business_alice-contoso-com.json"},
		{
			name: "SharePoint library", drive: "sharepoint:alice-contoso-com:marketing:Docs",
			want: "business:alice-contoso-com", file: "token_business_alice-contoso-com.json",
		},
		{
			name: "folder shared with a personal account", drive: shared, seed: true, owner: "personal:alice-outlook-com",
			want: "personal:alice-outlook-com", file: "token_personal_alice-outlook-com.json",
		},
		{
			name: "folder shared with a business account", drive: "shared:alice-contoso-com:b!TG9yZW0:01ABCDEF", seed: true,
			owner: "business:alice-contoso-com", want: "business:alice-contoso-com", file: "token_business_alice-contoso-com.json",
		},
		{name: "shared folder without a catalog record", drive: shared},
		{name: "shared folder of an account the catalog does not have", drive: shared, seed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dataDir := setTestDataDir(t)
			cid := synctest.CanonicalID(tc.drive)
			if tc.seed {
				seedCatalogDrive(t, cid, nil)
				if tc.owner != "" {
					seedCatalogAccount(t, synctest.CanonicalID(tc.owner), nil)
				}
			}

			account, err := TokenAccountCanonicalID(cid)

			require.NoError(t, err)
			assert.Equal(t, tc.want, account.String())
			if tc.file == "" {
				assert.Empty(t, DriveTokenPath(cid))
				return
			}
			assert.Equal(t, filepath.Join(dataDir, tc.file), DriveTokenPath(cid))
		})
	}
}

func TestDriveTokenPath_ZeroID(t *testing.T) {
	assert.Empty(t, DriveTokenPath(driveid.CanonicalID{}))
}
