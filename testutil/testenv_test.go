package testutil

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

func TestLoadTestEnv(t *testing.T) {
	moduleRoot := t.TempDir()
	fixturesDir := filepath.Join(moduleRoot, ".testdata")
	require.NoError(t, os.MkdirAll(fixturesDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, ".env"), []byte("FROM_ENV=env\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(fixturesDir, "fixtures.env"), []byte("FROM_FIXTURE=fixture\n"), 0o600))

	require.NoError(t, loadTestEnvFiles(moduleRoot))

	assert.Equal(t, "env", os.Getenv("FROM_ENV"))
	assert.Equal(t, "fixture", os.Getenv("FROM_FIXTURE"))
}

func TestLoadTestEnv_Precedence(t *testing.T) {
	moduleRoot := t.TempDir()
	fixturesDir := filepath.Join(moduleRoot, ".testdata")
	require.NoError(t, os.MkdirAll(fixturesDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, ".env"), []byte("PRIORITY=env\nENV_ONLY=env-only\n"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(fixturesDir, "fixtures.env"), []byte("PRIORITY=fixture\nFIXTURE_ONLY=fixture-only\n"), 0o600))
	t.Setenv("PRIORITY", "exported")
	t.Setenv("EXPORTED_ONLY", "exported-only")

	require.NoError(t, loadTestEnvFiles(moduleRoot))

	assert.Equal(t, "exported", os.Getenv("PRIORITY"))
	assert.Equal(t, "env-only", os.Getenv("ENV_ONLY"))
	assert.Equal(t, "fixture-only", os.Getenv("FIXTURE_ONLY"))
	assert.Equal(t, "exported-only", os.Getenv("EXPORTED_ONLY"))
}

func TestLoadTestEnv_MissingFixturesFile(t *testing.T) {
	moduleRoot := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, ".env"), []byte("FROM_ENV=env\n"), 0o600))

	require.NoError(t, loadTestEnvFiles(moduleRoot))

	assert.Equal(t, "env", os.Getenv("FROM_ENV"))
}

func TestLoadLiveTestConfig(t *testing.T) {
	for _, key := range []string{
		"ONEDRIVE_TEST_DRIVE",
		"ONEDRIVE_TEST_DRIVE_2",
		"ONEDRIVE_TEST_SHARED_LINK",
		"ONEDRIVE_TEST_SHARED_FOLDER_LINK",
		"ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER",
		"ONEDRIVE_TEST_READONLY_SHARED_FOLDER",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_NAME",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SENTINEL_PATH",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_NAME",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SHARER_EMAIL",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SENTINEL_PATH",
		"ONEDRIVE_TEST_STANDALONE_SHARED_FOLDER_NAME",
	} {
		t.Setenv(key, "")
	}

	moduleRoot := t.TempDir()
	fixturesDir := filepath.Join(moduleRoot, ".testdata")
	require.NoError(t, os.MkdirAll(fixturesDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, ".env"), []byte(
		"ONEDRIVE_TEST_DRIVE=personal:primaryaccta\n"+
			"ONEDRIVE_TEST_DRIVE_2=personal:secondarycct\n",
	), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(fixturesDir, "fixtures.env"), []byte(strings.Join([]string{
		"ONEDRIVE_TEST_SHARED_LINK=https://1drv.ms/example",
		"ONEDRIVE_TEST_SHARED_FOLDER_LINK=https://1drv.ms/shared-folder",
		"ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER=shared:secondarycct:drive123:item123",
		"ONEDRIVE_TEST_READONLY_SHARED_FOLDER=shared:primaryaccta:drive456:item456",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE=personal:secondarycct",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_NAME=Owner Shortcut",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL=primary@example.com",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SENTINEL_PATH=sentinel.txt",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE=personal:primaryaccta",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_NAME=Read-only Shortcut",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SHARER_EMAIL=secondary@example.com",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SENTINEL_PATH=readonly.txt",
		"ONEDRIVE_TEST_STANDALONE_SHARED_FOLDER_NAME=Standalone Shared Folder",
	}, "\n")+"\n"), 0o600))

	cfg, err := LoadLiveTestConfig(moduleRoot)
	require.NoError(t, err)

	assert.Equal(t, "personal:primaryaccta", cfg.PrimaryDrive)
	assert.Equal(t, "personal:secondarycct", cfg.SecondaryDrive)
	assert.Equal(t, "https://1drv.ms/example", cfg.Fixtures.SharedFileLink)
	assert.Equal(t, "https://1drv.ms/shared-folder", cfg.Fixtures.SharedFolderLink)
	assert.Equal(t, "shared:secondarycct:drive123:item123", cfg.Fixtures.WritableSharedFolderSelector)
	assert.Equal(t, "shared:primaryaccta:drive456:item456", cfg.Fixtures.ReadOnlySharedFolderSelector)
	assert.Equal(t, "personal:secondarycct", cfg.Fixtures.WritableShortcutParentDrive)
	assert.Equal(t, "Owner Shortcut", cfg.Fixtures.WritableShortcutName)
	assert.Equal(t, "primary@example.com", cfg.Fixtures.WritableShortcutSharerEmail)
	assert.Equal(t, "sentinel.txt", cfg.Fixtures.WritableShortcutSentinelPath)
	assert.Equal(t, "personal:primaryaccta", cfg.Fixtures.ReadOnlyShortcutParentDrive)
	assert.Equal(t, "Read-only Shortcut", cfg.Fixtures.ReadOnlyShortcutName)
	assert.Equal(t, "secondary@example.com", cfg.Fixtures.ReadOnlyShortcutSharerEmail)
	assert.Equal(t, "readonly.txt", cfg.Fixtures.ReadOnlyShortcutSentinelPath)
	assert.Equal(t, "Standalone Shared Folder", cfg.Fixtures.StandaloneSharedFolderName)
}

func TestLoadLiveTestConfig_Precedence(t *testing.T) {
	for _, key := range []string{
		"ONEDRIVE_TEST_DRIVE",
		"ONEDRIVE_TEST_DRIVE_2",
		"ONEDRIVE_TEST_SHARED_LINK",
		"ONEDRIVE_TEST_SHARED_FOLDER_LINK",
		"ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER",
		"ONEDRIVE_TEST_READONLY_SHARED_FOLDER",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_NAME",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SENTINEL_PATH",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_NAME",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SHARER_EMAIL",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SENTINEL_PATH",
		"ONEDRIVE_TEST_STANDALONE_SHARED_FOLDER_NAME",
	} {
		t.Setenv(key, "")
	}

	moduleRoot := t.TempDir()
	fixturesDir := filepath.Join(moduleRoot, ".testdata")
	require.NoError(t, os.MkdirAll(fixturesDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, ".env"), []byte(
		"ONEDRIVE_TEST_DRIVE=personal:envaccountaa\n"+
			"ONEDRIVE_TEST_SHARED_LINK=https://1drv.ms/env\n"+
			"ONEDRIVE_TEST_SHARED_FOLDER_LINK=https://1drv.ms/f/env\n",
	), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(fixturesDir, "fixtures.env"), []byte(
		"ONEDRIVE_TEST_DRIVE=personal:fixtureaccta\n"+
			"ONEDRIVE_TEST_SHARED_LINK=https://1drv.ms/fixture\n"+
			"ONEDRIVE_TEST_SHARED_FOLDER_LINK=https://1drv.ms/f/fixture\n",
	), 0o600))
	t.Setenv("ONEDRIVE_TEST_DRIVE", "personal:exportedacct")

	cfg, err := LoadLiveTestConfig(moduleRoot)
	require.NoError(t, err)

	assert.Equal(t, "personal:exportedacct", cfg.PrimaryDrive)
	assert.Equal(t, "https://1drv.ms/env", cfg.Fixtures.SharedFileLink)
	assert.Equal(t, "https://1drv.ms/f/env", cfg.Fixtures.SharedFolderLink)
}

// Validates: R-6.10.27
//
// The repository names no fixture: a run that leaves the shortcut names, the
// sentinel paths and the standalone shared folder's name unset gets none, so
// the tests that need one fail naming its variable. Nothing guesses which
// configured drive holds a shortcut; each sharer is the other fixture's parent
// account, the one fallback the loader applies and names.
func TestLoadLiveTestConfig_ShortcutFixturesHaveNoDefaultName(t *testing.T) {
	for _, key := range []string{
		"ONEDRIVE_TEST_DRIVE",
		"ONEDRIVE_TEST_DRIVE_2",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_NAME",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SENTINEL_PATH",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_NAME",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SHARER_EMAIL",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SENTINEL_PATH",
		"ONEDRIVE_TEST_STANDALONE_SHARED_FOLDER_NAME",
	} {
		t.Setenv(key, "")
	}

	moduleRoot := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, ".env"), []byte(
		"ONEDRIVE_TEST_DRIVE=personal:firstaccount\n"+
			"ONEDRIVE_TEST_DRIVE_2=personal:secondaccout\n",
	), 0o600))

	cfg, err := LoadLiveTestConfig(moduleRoot)
	require.NoError(t, err)

	assert.Empty(t, cfg.DefaultedFixtureVariables, "no fixture name or path has a default; a sharer without a parent drive has none")
	assert.Empty(t, cfg.Fixtures.WritableShortcutName)
	assert.Empty(t, cfg.Fixtures.WritableShortcutSentinelPath)
	assert.Empty(t, cfg.Fixtures.ReadOnlyShortcutName)
	assert.Empty(t, cfg.Fixtures.ReadOnlyShortcutSentinelPath)
	assert.Empty(t, cfg.Fixtures.StandaloneSharedFolderName)
	assert.Empty(t, cfg.Fixtures.WritableShortcutParentDrive, "no configured drive is guessed as a shortcut's parent")
	assert.Empty(t, cfg.Fixtures.ReadOnlyShortcutParentDrive)

	writeBundleCatalog(t, moduleRoot, map[string]string{
		"personal:firstaccount": "first@example.com", "personal:secondaccout": "second@example.com",
	})
	t.Setenv(ReadOnlyShortcutParentDriveEnvVar, "personal:firstaccount")
	t.Setenv(WritableShortcutParentDriveEnvVar, "personal:secondaccout")
	t.Setenv(writableShortcutNameEnvVar, "Invented Writable Shortcut")
	cfg, err = LoadLiveTestConfig(moduleRoot)
	require.NoError(t, err)

	assert.Equal(t, []string{writableShortcutSharerEmailEnvVar, readOnlyShortcutSharerEmailEnvVar},
		cfg.DefaultedFixtureVariables)
	assert.Equal(t, "Invented Writable Shortcut", cfg.Fixtures.WritableShortcutName, "a set variable is read as it is")
	assert.Equal(t, "first@example.com", cfg.Fixtures.WritableShortcutSharerEmail)
	assert.Equal(t, "second@example.com", cfg.Fixtures.ReadOnlyShortcutSharerEmail)
}

// Validates: R-6.10.27
//
// The test environment's sources declare no default for a fixture name or
// sentinel path, so the names cannot come back into the repository.
func TestTestEnvDeclaresNoFixtureNameDefault(t *testing.T) {
	t.Parallel()

	source, err := os.ReadFile("testenv.go")
	require.NoError(t, err)
	declared := regexp.MustCompile(`(?m)^\s*default\w*(ShortcutName|SentinelPath|SharedFolderName)\w*\s*=`)
	assert.False(t, declared.Match(source), "testenv.go declares a default for a fixture name or path")
}

// Validates: R-6.10.27
//
// An environment file that cannot be read is an error the loader returns; a
// missing one is not.
func TestLoadTestEnvFiles_ReturnsErrors(t *testing.T) {
	require.NoError(t, loadTestEnvFiles(t.TempDir()))

	unreadable := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(unreadable, ".env"), 0o700))
	require.ErrorContains(t, loadTestEnvFiles(unreadable), unreadable)

	t.Setenv("ONEDRIVE_TEST_ENV_FILE_KEY", "")
	moduleRoot := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, ".env"), []byte("=no key\nONEDRIVE_TEST_ENV_FILE_KEY='set'\n"), 0o600))
	require.NoError(t, loadTestEnvFiles(moduleRoot))
	assert.Equal(t, "set", os.Getenv("ONEDRIVE_TEST_ENV_FILE_KEY"))
}

// Validates: R-6.10.27
//
// A malformed fixture selector is named by its variable only: the suite
// prints this error before any role exists, and the selector holds an
// address, a drive and an item.
func TestLoadLiveTestConfig_InvalidSharedSelector(t *testing.T) {
	for _, key := range []string{
		"ONEDRIVE_TEST_DRIVE",
		"ONEDRIVE_TEST_DRIVE_2",
		"ONEDRIVE_TEST_SHARED_LINK",
		"ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER",
		"ONEDRIVE_TEST_READONLY_SHARED_FOLDER",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_NAME",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL",
		"ONEDRIVE_TEST_SHORTCUT_WRITABLE_SENTINEL_PATH",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_NAME",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SHARER_EMAIL",
		"ONEDRIVE_TEST_SHORTCUT_READONLY_SENTINEL_PATH",
		"ONEDRIVE_TEST_STANDALONE_SHARED_FOLDER_NAME",
	} {
		t.Setenv(key, "")
	}

	moduleRoot := t.TempDir()
	fixturesDir := filepath.Join(moduleRoot, ".testdata")
	require.NoError(t, os.MkdirAll(fixturesDir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, ".env"), []byte(
		"ONEDRIVE_TEST_DRIVE=personal:primaryaccta\n",
	), 0o600))
	malformed := "shared:plantedoneaa:0e1f2a3b4c5d6978"
	selectorVariables := []string{"ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER", "ONEDRIVE_TEST_READONLY_SHARED_FOLDER"}
	for _, variable := range selectorVariables {
		for _, key := range selectorVariables {
			t.Setenv(key, "")
		}
		require.NoError(t, os.WriteFile(filepath.Join(fixturesDir, "fixtures.env"), []byte(variable+"="+malformed+"\n"), 0o600))

		_, err := LoadLiveTestConfig(moduleRoot)
		require.Error(t, err)
		assert.Contains(t, err.Error(), variable)
		for _, part := range []string{"plantedoneaa", "0e1f2a3b4c5d6978"} {
			assert.NotContains(t, err.Error(), part, "the error quotes no part of the selector")
		}
	}
}

// writeBundleCatalog writes the catalog of a credential bundle under
// moduleRoot, with the address of each account.
func writeBundleCatalog(t *testing.T, moduleRoot string, emails map[string]string) {
	t.Helper()

	require.NoError(t, config.UpdateCatalogForDataDir(t.Context(), filepath.Join(moduleRoot, testBundleDir),
		func(catalog *config.Catalog) error {
			for account, email := range emails {
				catalog.UpsertAccount(&config.CatalogAccount{CanonicalID: account, Email: email})
			}

			return nil
		}))
}

// Validates: R-6.10.27
//
// A drive's ID names its account and not the address, so what a live test
// compares with the CLI's output, and what must never be printed or committed,
// comes from the credential bundle's catalog.
func TestLiveTestConfig_AccountsOfTheBundle(t *testing.T) {
	t.Setenv("ONEDRIVE_TEST_DRIVE", "personal:primaryaccta")
	t.Setenv("ONEDRIVE_TEST_DRIVE_2", "business:secondarycct")
	moduleRoot := t.TempDir()
	writeBundleCatalog(t, moduleRoot, map[string]string{
		"personal:primaryaccta": "primary@example.com",
		"business:secondarycct": "secondary@example.com",
		"business:thirdaccount": "third@example.com",
	})
	cfg, err := LoadLiveTestConfig(moduleRoot)
	require.NoError(t, err)

	assert.Equal(t, []string{"personal:primaryaccta", "business:secondarycct"}, cfg.CandidateDriveIDs())
	driveID, ok := cfg.DriveIDOfAccount("secondarycct")
	require.True(t, ok)
	assert.Equal(t, "business:secondarycct", driveID)
	_, ok = cfg.DriveIDOfAccount("missingaccta")
	assert.False(t, ok)

	assert.Equal(t, "secondary@example.com", cfg.AccountEmail("business:secondarycct"))
	assert.Empty(t, cfg.AccountEmail("personal:missingaccta"))
	assert.Empty(t, cfg.AccountEmail("not a drive"))
	assert.Equal(t, []IdentityRole{
		{Value: "primary@example.com", Role: "drive-1-account"},
		{Value: "secondary@example.com", Role: "drive-2-account"},
	}, cfg.AccountIdentities())
	assert.Equal(t, []IdentityRole{
		{Value: "primaryaccta", Role: "drive-1-account"},
		{Value: "primary@example.com", Role: "drive-1-account"},
		{Value: "secondarycct", Role: "drive-2-account"},
		{Value: "secondary@example.com", Role: "drive-2-account"},
		{Value: "allowedaccta", Role: "drive-3-account"},
		{Value: "thirdaccount", Role: "drive-4-account"},
		{Value: "third@example.com", Role: "drive-4-account"},
	}, cfg.TestAccounts("personal:primaryaccta, personal:allowedaccta"))
}

// Validates: R-6.10.27
//
// The error of a bundle whose catalog cannot be read says what to do and
// quotes nothing the catalog holds: TestMain prints it to a public log.
func TestLoadLiveTestConfig_AnUnreadableBundleCatalogIsNotQuoted(t *testing.T) {
	t.Setenv("ONEDRIVE_TEST_DRIVE", "personal:primaryaccta")
	moduleRoot := t.TempDir()
	dir := filepath.Join(moduleRoot, testBundleDir)
	require.NoError(t, os.MkdirAll(dir, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, testBundleCatalogFile),
		[]byte(`{"schema_version":2,"accounts":{"planted.one@example.test":{}}}`), 0o600))

	_, err := LoadLiveTestConfig(moduleRoot)
	require.ErrorContains(t, err, "scripts/bootstrap-test-credentials.sh")
	assert.NotContains(t, err.Error(), "planted.one")
	assert.NotContains(t, err.Error(), moduleRoot)
}

func TestFindModuleRoot(t *testing.T) {
	moduleRoot := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(moduleRoot, "go.mod"), []byte("module example.com/test\n"), 0o600))

	nested := filepath.Join(moduleRoot, "a", "b")
	require.NoError(t, os.MkdirAll(nested, 0o700))

	oldWD, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(nested))
	t.Cleanup(func() {
		require.NoError(t, os.Chdir(oldWD))
	})

	expected, err := filepath.EvalSymlinks(moduleRoot)
	require.NoError(t, err)

	actual, err := filepath.EvalSymlinks(FindModuleRoot("fallback"))
	require.NoError(t, err)

	assert.Equal(t, expected, actual)
}

func TestFindModuleRoot_Fallback(t *testing.T) {
	dir := t.TempDir()

	oldWD, err := os.Getwd()
	require.NoError(t, err)
	require.NoError(t, os.Chdir(dir))
	t.Cleanup(func() {
		require.NoError(t, os.Chdir(oldWD))
	})

	assert.Equal(t, "fallback", FindModuleRoot("fallback"))
}

func TestFindTestCredentialDir(t *testing.T) {
	moduleRoot := t.TempDir()
	credentialDir := filepath.Join(moduleRoot, ".testdata")
	require.NoError(t, os.MkdirAll(credentialDir, 0o700))

	assert.Equal(t, credentialDir, FindTestCredentialDir(moduleRoot))
}

func TestFindTestCredentialDir_Symlink(t *testing.T) {
	moduleRoot := t.TempDir()
	realCredentialDir := t.TempDir()
	credentialLink := filepath.Join(moduleRoot, ".testdata")
	require.NoError(t, os.Symlink(realCredentialDir, credentialLink))

	assert.Equal(t, credentialLink, FindTestCredentialDir(moduleRoot))
}

func TestValidateAllowlist(t *testing.T) {
	t.Setenv("ONEDRIVE_ALLOWED_TEST_ACCOUNTS", "personal:4x4liijxfons,business:7qk2vtr5m3zd")
	t.Setenv("ONEDRIVE_TEST_DRIVE", "business:7qk2vtr5m3zd")

	ValidateAllowlist("ONEDRIVE_TEST_DRIVE")
}

// Validates: R-6.10.27
//
// What the live suites record ends up in public CI artifacts. Every spelling
// of a configured drive a recorded line can hold, the identifier, the account
// address, the file-name form and the lower-cased and percent-encoded forms,
// becomes the drive's role.
func TestDriveRoles_RecordedLinesHoldNoConfiguredDrive(t *testing.T) {
	t.Parallel()

	const (
		first  = "personal:aliceaccount"
		second = "business:bobbaccounta"
	)
	roles := NewSuiteRoles([]string{first, second}, []IdentityRole{
		{Value: "Alice.A@example.test", Role: "drive-1-account"},
		{Value: "bob_b@example.test", Role: "drive-2-account"},
	})

	assert.Equal(t, "drive-1", roles.Role(first))
	assert.Equal(t, "drive-2", roles.Role(second))
	assert.Equal(t, "ls --drive drive-1 /", roles.Redact("ls --drive "+first+" /"))
	assert.Equal(t, "account drive-2-account signed in", roles.Redact("account bob_b@example.test signed in"))

	recorded := []string{
		"stat --drive " + first + " /e2e-file.txt",
		"TestE2E_AuthPreflight_Fast/personal_aliceaccount",
		"GET /me/drive drive=" + second,
		`{"account":"alice.a@example.test","drive":"personal:aliceaccount"}`,
		"https://graph.microsoft.com/v1.0/users/Alice.A%40example.test/drive and personal%3Aaliceaccount",
		"token_business_bobbaccounta.json",
	}
	for _, line := range recorded {
		redacted := strings.ToLower(roles.Redact(line))
		for _, value := range []string{"alice.a@example.test", "alice.a%40example.test", "aliceaccount", "bob_b@example.test", "bobbaccounta"} {
			assert.NotContains(t, redacted, value, "line %q", line)
		}
	}

	var unset DriveRoles
	assert.Equal(t, "ls --drive "+first, unset.Redact("ls --drive "+first), "with no drives configured, nothing changes")
	assert.Equal(t, "drive-1", NewDriveRoles(first, "").Role(first))
	assert.Empty(t, NewDriveRoles(first).Role(""))
}

func TestTokenFileName(t *testing.T) {
	assert.Equal(t, "token_personal_4x4liijxfons.json", TokenFileName("personal:4x4liijxfons"))
}

func TestCopyFile(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	src := filepath.Join(srcDir, "source.json")
	dst := filepath.Join(dstDir, "copied.json")
	require.NoError(t, os.WriteFile(src, []byte("payload"), 0o600))

	CopyFile(src, dst, 0o600)

	data, err := localpath.ReadFile(dst)
	require.NoError(t, err)
	assert.Equal(t, "payload", string(data))

	info, err := os.Stat(dst)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}

func TestCopyCatalogFile(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "catalog.json"), []byte("catalog"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "other.json"), []byte("ignore"), 0o600))

	CopyCatalogFile(srcDir, dstDir)

	catalogData, err := localpath.ReadFile(filepath.Join(dstDir, "catalog.json"))
	require.NoError(t, err)
	assert.Equal(t, "catalog", string(catalogData))

	_, err = os.Stat(filepath.Join(dstDir, "other.json"))
	assert.ErrorIs(t, err, os.ErrNotExist)
}

func TestCopyCatalogFile_CopiesManagedCatalog(t *testing.T) {
	srcDir := t.TempDir()
	dstDir := t.TempDir()

	catalog := `{
  "schema_version": 2,
  "accounts": {
    "personal:aliceaccount": {
      "canonical_id": "personal:aliceaccount",
      "display_name": "Alice Example",
      "primary_drive_id": "drive-alice"
    }
  },
  "drives": {
    "personal:aliceaccount": {
      "canonical_id": "personal:aliceaccount",
      "remote_drive_id": "drive-alice"
    }
	}
}`
	require.NoError(t, os.WriteFile(filepath.Join(srcDir, "catalog.json"), []byte(catalog), 0o600))

	CopyCatalogFile(srcDir, dstDir)

	catalogData, err := localpath.ReadFile(filepath.Join(dstDir, "catalog.json"))
	require.NoError(t, err)
	assert.JSONEq(t, catalog, string(catalogData))
}

// Validates: R-6.10.27
//
// The repository is public, so no tracked file may spell a test account. A
// finding names the file, the line and the account's role, never the
// address, and matches any case and the percent-encoded form.
func TestFindTestAccounts_NamesFileLineAndRoleNeverTheAddress(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	files := map[string]string{
		"docs/a.md":   "intro\nclean line\nsee /users/Alice.A%40example.test/drive here\n",
		"code/b.go":   "const x = \"ALICE.A@EXAMPLE.TEST\"\n",
		"c.txt":       "bob_b@example.test and alice.a@example.test\n",
		"clean.txt":   "user@example.com\n",
		"binary.bin":  "alice.a@example.test\x00\x01",
		"id.txt":      "personal:aliceaccount\n",
		"deleted.txt": "",
	}
	for name, content := range files {
		if name == "deleted.txt" {
			continue
		}
		require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(root, name), []byte(content), 0o600))
	}

	findings, err := FindTestAccounts(root,
		[]string{"docs/a.md", "code/b.go", "c.txt", "clean.txt", "binary.bin", "id.txt", "deleted.txt"},
		[]IdentityRole{
			{Value: "aliceaccount", Role: "drive-1-account"},
			{Value: "Alice.A@example.test", Role: "drive-1-account"},
			{Value: "", Role: "drive-2-account"},
			{Value: "bob_b@example.test", Role: "drive-2-account"},
		})
	require.NoError(t, err)

	assert.Equal(t, []AccountFinding{
		{File: "docs/a.md", Line: 3, Account: "drive-1-account"},
		{File: "code/b.go", Line: 1, Account: "drive-1-account"},
		{File: "c.txt", Line: 1, Account: "drive-1-account"},
		{File: "c.txt", Line: 1, Account: "drive-2-account"},
		{File: "binary.bin", Line: 1, Account: "drive-1-account"},
		{File: "id.txt", Line: 1, Account: "drive-1-account"},
	}, findings)
	for _, finding := range findings {
		assert.NotContains(t, strings.ToLower(finding.String()), "example.test")
	}
	assert.Equal(t, "docs/a.md:3 spells drive-1-account", findings[0].String())
}
