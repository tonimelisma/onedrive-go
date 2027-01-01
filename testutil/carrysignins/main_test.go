package main

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/testutil"
)

const (
	plantedPersonal = "personal:planted.one@example.test"
	plantedBusiness = "business:planted_two@example.test"
	plantedCatalog  = `{"schema_version":1,"accounts":{
"personal:planted.one@example.test":{"canonical_id":"personal:planted.one@example.test","email":"planted.one@example.test",
 "drive_type":"personal","user_id":"planted-user-1","display_name":"Planted One","primary_drive_id":"00a1b2c3d4e5f607",
 "primary_drive_canonical_id":"personal:planted.one@example.test","former_emails":["former@example.test"]},
"business:planted_two@example.test":{"canonical_id":"business:planted_two@example.test","email":"planted_two@example.test",
 "drive_type":"business","user_id":"planted-user-2","primary_drive_canonical_id":"business:planted_two@example.test"},
"personal:planted_two@example.test":{"canonical_id":"personal:planted_two@example.test","email":"planted_two@example.test",
 "drive_type":"personal"}},
"drives":{
"personal:planted.one@example.test":{"canonical_id":"personal:planted.one@example.test","drive_type":"personal",
 "owner_account_canonical_id":"personal:planted.one@example.test","display_name":"x","remote_drive_id":"00a1b2c3d4e5f607"},
"business:planted_two@example.test":{"canonical_id":"business:planted_two@example.test","drive_type":"business",
 "remote_drive_id":"b!planted"},
"shared:planted_two@example.test:b!other:01ITEM":{"canonical_id":"shared:planted_two@example.test:b!other:01ITEM",
 "drive_type":"shared","owner_account_canonical_id":"business:planted_two@example.test","remote_drive_id":"b!other"}}}`
)

// bundleForTest is a live job after its download step: the planted bundle and
// the variables the masking step exported.
func bundleForTest(t *testing.T, catalog string) (*job, *bytes.Buffer, map[string]string) {
	t.Helper()

	root := t.TempDir()
	dir := filepath.Join(root, ".testdata")
	require.NoError(t, os.MkdirAll(dir, 0o700))
	for name, content := range map[string]string{
		"catalog.json": catalog,
		"config.toml": "log_level = \"debug\"\n[\"" + plantedPersonal + "\"]\nsync_dir = \"~/One\"\n\n" +
			"[\"shared:planted_two@example.test:b!other:01ITEM\"]\nsync_dir = \"~/Two\"\n",
		"fixtures.env": "ONEDRIVE_TEST_SHARED_LINK=https://1drv.ms/x\n" +
			"ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER=shared:planted.one@example.test:b!sharer:01FOLDER\n" +
			"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL=planted_two@example.test\n",
		"token_personal_planted.one@example.test.json": "token one",
		"token_business_planted_two@example.test.json": "token two",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}
	variables := map[string]string{
		"ONEDRIVE_TEST_DRIVE":                      plantedPersonal,
		"ONEDRIVE_TEST_DRIVE_TOKEN_FILE":           "token_personal_planted.one@example.test.json",
		"ONEDRIVE_TEST_DRIVE_VAULT_SECRET":         "onedrive-cache-personal-planted-one-example-test",
		"ONEDRIVE_TEST_DRIVE_2":                    plantedBusiness,
		"ONEDRIVE_TEST_DRIVE_2_TOKEN_FILE":         "token_business_planted_two@example.test.json",
		"ONEDRIVE_ALLOWED_TEST_ACCOUNTS":           plantedPersonal + ", " + plantedBusiness + ",personal:gone@example.test",
		testutil.WritableShortcutParentDriveEnvVar: plantedBusiness,
	}
	var stdout bytes.Buffer

	return &job{
		dir: dir, getenv: func(name string) string { return variables[name] }, stdout: &stdout,
		envFile: filepath.Join(root, "github-env"),
	}, &stdout, variables
}

func idForTest(t *testing.T, driveType, userID string) string {
	t.Helper()

	id, err := driveid.AccountID(driveType, userID)
	require.NoError(t, err)

	return id
}

// Validates: R-6.10.27
//
// The bundle a live job downloaded, made when accounts were named by their
// address, becomes the bundle a sign-in makes now: the product loads its
// catalog and config, the suites find each drive's token, and nothing of it
// but the accounts' own address fields spells an address.
func TestCarry_NamesEveryAccountOfTheBundleByItsID(t *testing.T) {
	j, stdout, _ := bundleForTest(t, plantedCatalog)
	personal := "personal:" + idForTest(t, "personal", "planted-user-1")
	businessID := idForTest(t, "business", "planted-user-2")
	business := "business:" + businessID

	require.NoError(t, carry(t.Context(), j))

	catalog, err := config.LoadCatalogForDataDir(j.dir)
	require.NoError(t, err)
	assert.Len(t, catalog.Accounts, 2, "an account without a user ID is left out")
	assert.Equal(t, "planted.one@example.test", catalog.AccountEmail(synctest.CanonicalID(personal)))
	assert.Equal(t, "00a1b2c3d4e5f607", catalog.Drives[synctest.CanonicalID(personal)].RemoteDriveID)
	assert.Equal(t, "planted-user-2", catalog.Accounts[synctest.CanonicalID(business)].UserID)
	shared := "shared:" + businessID + ":b!other:01ITEM"
	assert.ElementsMatch(t, []driveid.CanonicalID{
		synctest.CanonicalID(personal), synctest.CanonicalID(business), synctest.CanonicalID(shared),
	}, catalog.SortedDriveKeys())
	assert.Equal(t, "b!other", catalog.Drives[synctest.CanonicalID(shared)].RemoteDriveID)

	cfg, err := config.LoadOrDefault(filepath.Join(j.dir, "config.toml"), slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.Equal(t, "~/One", cfg.Drives[synctest.CanonicalID(personal)].SyncDir)
	assert.Equal(t, "~/Two", cfg.Drives[synctest.CanonicalID(shared)].SyncDir)

	testutil.EnsureTestCredentialBundle(j.dir, []string{personal, business})
	token, err := os.ReadFile(filepath.Join(j.dir, testutil.TokenFileName(business)))
	require.NoError(t, err)
	assert.Equal(t, "token two", string(token))

	fixtures, err := os.ReadFile(filepath.Join(j.dir, "fixtures.env"))
	require.NoError(t, err)
	assert.Equal(t, "ONEDRIVE_TEST_SHARED_LINK=https://1drv.ms/x\n"+
		"ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER=shared:"+strings.TrimPrefix(personal, "personal:")+":b!sharer:01FOLDER\n"+
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL=planted_two@example.test\n", string(fixtures))

	exported, err := os.ReadFile(j.envFile)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"ONEDRIVE_TEST_DRIVE=" + personal,
		"ONEDRIVE_TEST_DRIVE_TOKEN_FILE=" + testutil.TokenFileName(personal),
		"ONEDRIVE_TEST_DRIVE_2=" + business,
		"ONEDRIVE_TEST_DRIVE_2_TOKEN_FILE=" + testutil.TokenFileName(business),
		testutil.WritableShortcutParentDriveEnvVar + "=" + business,
		"ONEDRIVE_ALLOWED_TEST_ACCOUNTS=" + personal + "," + business,
	}, strings.Split(strings.TrimSpace(string(exported)), "\n"),
		"the vault secret names stay, so a rotated token goes back where it came from")

	lines := strings.Split(strings.TrimSpace(stdout.String()), "\n")
	for _, id := range []string{strings.TrimPrefix(personal, "personal:"), businessID} {
		assert.Contains(t, lines, "::add-mask::"+id)
	}
	assert.NotContains(t, stdout.String(), "example.test")
	assert.Len(t, lines, 3, "nothing but the masks and a count is printed: %s", stdout)
}

// Validates: R-6.10.27
//
// A drive ID that only the account's record of an old bundle holds is carried
// into the drive's record, where the log filter finds it.
func TestCarry_KeepsADriveIDOnlyTheAccountHas(t *testing.T) {
	catalog := strings.Replace(plantedCatalog, `"display_name":"x","remote_drive_id":"00a1b2c3d4e5f607"`, `"display_name":"x"`, 1)
	require.NotEqual(t, plantedCatalog, catalog)
	j, _, _ := bundleForTest(t, catalog)

	require.NoError(t, carry(t.Context(), j))

	carried, err := config.LoadCatalogForDataDir(j.dir)
	require.NoError(t, err)
	assert.Equal(t, "00a1b2c3d4e5f607", carried.Drives[synctest.CanonicalID("personal:"+idForTest(t, "personal", "planted-user-1"))].RemoteDriveID)
}

// Validates: R-6.10.27
func TestCarry_LeavesABundleOfTheCurrentSchemaAlone(t *testing.T) {
	j, stdout, _ := bundleForTest(t, `{"schema_version":2,"accounts":{},"drives":{}}`)

	require.NoError(t, carry(t.Context(), j))

	assert.Empty(t, stdout.String())
	assert.NoFileExists(t, j.envFile)
	assert.FileExists(t, filepath.Join(j.dir, "token_personal_planted.one@example.test.json"))
}

// Validates: R-6.10.27
//
// A job that cannot tell a test drive's account stops, naming the variable or
// the file and never a value.
func TestCarry_StopsNamingNoValue(t *testing.T) {
	for name, tc := range map[string]struct {
		catalog string
		change  func(t *testing.T, j *job, variables map[string]string)
		want    string
	}{
		"a test drive's account without a user ID": {
			catalog: strings.Replace(plantedCatalog, `"user_id":"planted-user-1",`, "", 1),
			want:    "of the account ONEDRIVE_TEST_DRIVE names",
		},
		"a fixture of an address two accounts have": {
			catalog: plantedCatalog,
			change: func(t *testing.T, j *job, _ map[string]string) {
				t.Helper()
				require.NoError(t, os.WriteFile(filepath.Join(j.dir, "fixtures.env"),
					[]byte("A=1\nB=shared:planted_two@example.test:b!x:01Y\n"), 0o600))
			},
			want: "line 2 of the bundle's fixtures.env",
		},
		"a damaged catalog": {catalog: `{"planted.one@example.test"`, want: "catalog.json is not a catalog"},
	} {
		t.Run(name, func(t *testing.T) {
			j, stdout, variables := bundleForTest(t, tc.catalog)
			if tc.change != nil {
				tc.change(t, j, variables)
			}

			err := carry(t.Context(), j)
			require.ErrorContains(t, err, tc.want)
			assert.NotContains(t, err.Error()+stdout.String(), "example.test")
		})
	}
}
