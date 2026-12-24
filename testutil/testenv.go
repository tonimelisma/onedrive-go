// Package testutil provides shared test-environment helpers for E2E and
// integration tests.
package testutil

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/testutil/liveenv"
)

const metadataDirPerms = 0o755

const (
	testBundleDir         = ".testdata"
	testBundleConfigFile  = "config.toml"
	testBundleCatalogFile = "catalog.json"
	testConfigFilePerms   = 0o644
)

const (

	// WritableShortcutParentDriveEnvVar and ReadOnlyShortcutParentDriveEnvVar
	// name the configured drives that hold the two shortcut fixtures. Nothing
	// guesses them: the repository names no test account, so a run that does
	// not set them cannot run the shortcut tests. CI's masking script sets
	// both from the e2e job's drives by role.
	WritableShortcutParentDriveEnvVar = "ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE"
	ReadOnlyShortcutParentDriveEnvVar = "ONEDRIVE_TEST_SHORTCUT_READONLY_PARENT_DRIVE"
)

// The shortcut and shared-folder fixture variables. A shortcut has the
// name of its shared folder. The names and sentinel paths have no default: the
// repository names no fixture, so they come only from the environment (CI's
// fixtures secret, a root .env or .testdata/fixtures.env), and a test that
// needs one fails naming it. Each sharer falls back to the other fixture's
// parent account.
const (
	writableShortcutNameEnvVar         = "ONEDRIVE_TEST_SHORTCUT_WRITABLE_NAME"
	writableShortcutSharerEmailEnvVar  = "ONEDRIVE_TEST_SHORTCUT_WRITABLE_SHARER_EMAIL"
	writableShortcutSentinelPathEnvVar = "ONEDRIVE_TEST_SHORTCUT_WRITABLE_SENTINEL_PATH"
	readOnlyShortcutNameEnvVar         = "ONEDRIVE_TEST_SHORTCUT_READONLY_NAME"
	readOnlyShortcutSharerEmailEnvVar  = "ONEDRIVE_TEST_SHORTCUT_READONLY_SHARER_EMAIL"
	readOnlyShortcutSentinelPathEnvVar = "ONEDRIVE_TEST_SHORTCUT_READONLY_SENTINEL_PATH"
	standaloneSharedFolderNameEnvVar   = "ONEDRIVE_TEST_STANDALONE_SHARED_FOLDER_NAME"
)

// LiveFixtures captures durable live Graph fixtures loaded from the test
// environment. The values stay as strings so testutil's exported API does not
// leak internal package types.
type LiveFixtures struct {
	SharedFileLink               string
	SharedFolderLink             string
	WritableSharedFolderSelector string
	ReadOnlySharedFolderSelector string
	WritableShortcutParentDrive  string
	WritableShortcutName         string
	WritableShortcutSharerEmail  string
	WritableShortcutSentinelPath string
	ReadOnlyShortcutParentDrive  string
	ReadOnlyShortcutName         string
	ReadOnlyShortcutSharerEmail  string
	ReadOnlyShortcutSentinelPath string
	StandaloneSharedFolderName   string
}

// LiveTestConfig is the typed live-test view over the loaded environment.
// PrimaryDrive is required for all live suites; SecondaryDrive is optional.
type LiveTestConfig struct {
	PrimaryDrive   string
	SecondaryDrive string
	Fixtures       LiveFixtures
	// accountEmails is the address of each account of the credential bundle,
	// by its account ID.
	accountEmails map[string]string
	// DefaultedFixtureVariables names, in a fixed order, each fixture
	// variable the run left unset and whose fallback applied: only a
	// shortcut's sharer has one.
	DefaultedFixtureVariables []string
}

// openLocalFile is liveenv's file capability over localpath.
func openLocalFile(path string) (io.ReadCloser, error) {
	f, err := localpath.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open local file: %w", err)
	}

	return f, nil
}

// loadTestEnvFiles loads the live-test environment files in repo precedence
// order. Exported process env wins over both files. Root .env overrides
// durable fixture defaults from .testdata/fixtures.env.
func loadTestEnvFiles(moduleRoot string) error {
	if err := liveenv.LoadEnvFiles(openLocalFile, moduleRoot); err != nil {
		return fmt.Errorf("load test env files: %w", err)
	}

	return nil
}

// LoadLiveTestConfig loads the live-test env files and returns a typed view of
// the resulting configuration. Optional shared-folder fixtures are validated as
// real shared selectors up front so E2E code does not re-parse raw env vars.
func LoadLiveTestConfig(moduleRoot string) (LiveTestConfig, error) {
	if err := loadTestEnvFiles(moduleRoot); err != nil {
		return LiveTestConfig{}, fmt.Errorf("load live test config: %w", err)
	}

	cfg := LiveTestConfig{
		PrimaryDrive:   os.Getenv("ONEDRIVE_TEST_DRIVE"),
		SecondaryDrive: os.Getenv("ONEDRIVE_TEST_DRIVE_2"),
		Fixtures: LiveFixtures{
			SharedFileLink:               os.Getenv("ONEDRIVE_TEST_SHARED_LINK"),
			SharedFolderLink:             os.Getenv("ONEDRIVE_TEST_SHARED_FOLDER_LINK"),
			WritableSharedFolderSelector: os.Getenv("ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER"),
			ReadOnlySharedFolderSelector: os.Getenv("ONEDRIVE_TEST_READONLY_SHARED_FOLDER"),
			WritableShortcutParentDrive:  os.Getenv(WritableShortcutParentDriveEnvVar),
			WritableShortcutName:         os.Getenv(writableShortcutNameEnvVar),
			WritableShortcutSharerEmail:  os.Getenv(writableShortcutSharerEmailEnvVar),
			WritableShortcutSentinelPath: os.Getenv(writableShortcutSentinelPathEnvVar),
			ReadOnlyShortcutParentDrive:  os.Getenv(ReadOnlyShortcutParentDriveEnvVar),
			ReadOnlyShortcutName:         os.Getenv(readOnlyShortcutNameEnvVar),
			ReadOnlyShortcutSharerEmail:  os.Getenv(readOnlyShortcutSharerEmailEnvVar),
			ReadOnlyShortcutSentinelPath: os.Getenv(readOnlyShortcutSentinelPathEnvVar),
			StandaloneSharedFolderName:   os.Getenv(standaloneSharedFolderNameEnvVar),
		},
	}

	if cfg.PrimaryDrive == "" {
		return LiveTestConfig{}, errors.New("load live test config: ONEDRIVE_TEST_DRIVE not set")
	}

	accountEmails, err := bundleAccountEmails(filepath.Join(moduleRoot, testBundleDir))
	if err != nil {
		return LiveTestConfig{}, fmt.Errorf("load live test config: %w", err)
	}
	cfg.accountEmails = accountEmails

	applyShortcutFixtureDefaults(&cfg)

	for _, selector := range []struct {
		name  string
		value string
	}{
		{
			name:  "ONEDRIVE_TEST_WRITABLE_SHARED_FOLDER",
			value: cfg.Fixtures.WritableSharedFolderSelector,
		},
		{
			name:  "ONEDRIVE_TEST_READONLY_SHARED_FOLDER",
			value: cfg.Fixtures.ReadOnlySharedFolderSelector,
		},
	} {
		if selector.value == "" {
			continue
		}

		// The parse error quotes the whole selector, its IDs included, and
		// TestMain prints this error before any role exists: name the
		// variable only.
		if item, err := driveid.NewCanonicalID(selector.value); err != nil || !item.IsShared() {
			return LiveTestConfig{}, fmt.Errorf("load live test config: %s is not a shared folder selector", selector.name)
		}
	}

	return cfg, nil
}

// applyShortcutFixtureDefaults fills each shortcut's sharer, when a run leaves
// it unset, from the other fixture's parent account, and names each variable
// it filled in DefaultedFixtureVariables. The parent drives, the shortcut
// names, the sentinel paths and the standalone shared folder's name have no
// default: they come only from their variables.
func applyShortcutFixtureDefaults(cfg *LiveTestConfig) {
	fixtures := &cfg.Fixtures
	for _, fixture := range []struct {
		variable string
		value    *string
		fallback string
	}{
		{
			variable: writableShortcutSharerEmailEnvVar, value: &fixtures.WritableShortcutSharerEmail,
			fallback: cfg.AccountEmail(fixtures.ReadOnlyShortcutParentDrive),
		},
		{
			variable: readOnlyShortcutSharerEmailEnvVar, value: &fixtures.ReadOnlyShortcutSharerEmail,
			fallback: cfg.AccountEmail(fixtures.WritableShortcutParentDrive),
		},
	} {
		if *fixture.value == "" && fixture.fallback != "" {
			*fixture.value = fixture.fallback
			cfg.DefaultedFixtureVariables = append(cfg.DefaultedFixtureVariables, fixture.variable)
		}
	}
}

// CandidateDriveIDs returns the configured live drive IDs without duplicates.
func (cfg *LiveTestConfig) CandidateDriveIDs() []string {
	candidates := make([]string, 0, 2)
	seen := map[string]struct{}{}

	for _, candidate := range []string{cfg.PrimaryDrive, cfg.SecondaryDrive} {
		if candidate == "" {
			continue
		}
		if _, exists := seen[candidate]; exists {
			continue
		}

		seen[candidate] = struct{}{}
		candidates = append(candidates, candidate)
	}

	return candidates
}

// DriveIDOfAccount returns the configured drive of the account with the given
// ID.
func (cfg *LiveTestConfig) DriveIDOfAccount(accountID string) (string, bool) {
	for _, driveID := range cfg.CandidateDriveIDs() {
		if accountIDOfDrive(driveID) == accountID {
			return driveID, true
		}
	}

	return "", false
}

// AccountEmail is the address of driveID's account, or "" when the credential
// bundle's catalog does not have it.
func (cfg *LiveTestConfig) AccountEmail(driveID string) string {
	return cfg.accountEmails[accountIDOfDrive(driveID)]
}

// AccountIdentities names the address of each configured drive's account by
// the drive's role, which NewSuiteRoles also gives its account ID.
func (cfg *LiveTestConfig) AccountIdentities() []IdentityRole {
	var identities []IdentityRole
	for i, driveID := range []string{cfg.PrimaryDrive, cfg.SecondaryDrive} {
		if address := cfg.AccountEmail(driveID); address != "" {
			identities = append(identities, IdentityRole{Value: address, Role: accountRole(i)})
		}
	}

	return identities
}

// TestAccounts lists the ID and the address of every account a live run
// knows: those of the configured drives, then of allowlist's comma-separated
// drives, then the bundle's other accounts, each by its role in that order.
func (cfg *LiveTestConfig) TestAccounts(allowlist string) []IdentityRole {
	accountIDs := []string{accountIDOfDrive(cfg.PrimaryDrive), accountIDOfDrive(cfg.SecondaryDrive)}
	for _, entry := range strings.Split(allowlist, ",") {
		accountIDs = append(accountIDs, accountIDOfDrive(strings.TrimSpace(entry)))
	}
	accountIDs = append(accountIDs, slices.Sorted(maps.Keys(cfg.accountEmails))...)

	var accounts []IdentityRole
	seen := map[string]bool{"": true}
	for _, accountID := range accountIDs {
		if seen[accountID] {
			continue
		}
		role := accountRole(len(seen) - 1)
		seen[accountID] = true
		accounts = append(accounts, IdentityRole{Value: accountID, Role: role})
		if address := cfg.accountEmails[accountID]; address != "" {
			accounts = append(accounts, IdentityRole{Value: address, Role: role})
		}
	}

	return accounts
}

// accountRole is the role of the account of the drive at index.
func accountRole(index int) string {
	return driveRolePrefix + strconv.Itoa(index+1) + driveAccountSuffix
}

// accountIDOfDrive is the ID of the account a canonical drive ID names, or ""
// for text that is none. It never fails: a live run's own values reach it
// before the suite has a role to name a bad one by.
func accountIDOfDrive(driveID string) string {
	cid, err := driveid.NewCanonicalID(driveID)
	if err != nil {
		return ""
	}

	return cid.AccountID()
}

// bundleAccountEmails reads the address of each account from the catalog in
// the credential bundle at dir; a missing catalog has none. The error of an
// unreadable one can quote what the catalog holds, and TestMain prints it to a
// public log, so it is not passed on.
func bundleAccountEmails(dir string) (map[string]string, error) {
	catalog, err := config.LoadCatalogForDataDir(dir)
	if err != nil {
		return nil, fmt.Errorf("the credential bundle's %s cannot be read by this version of onedrive-go; "+
			"run scripts/bootstrap-test-credentials.sh to make a new bundle", testBundleCatalogFile)
	}

	emails := map[string]string{}
	for key := range catalog.Accounts {
		account := catalog.Accounts[key]
		if accountID := accountIDOfDrive(account.CanonicalID); accountID != "" && account.Email != "" {
			emails[accountID] = account.Email
		}
	}

	return emails, nil
}

// ValidateAllowlist crashes the process if ONEDRIVE_ALLOWED_TEST_ACCOUNTS
// is not set or if the drive driveEnvVar names is not in the allowlist.
func ValidateAllowlist(driveEnvVar string) {
	if err := liveenv.CheckDriveAllowed(driveEnvVar, os.Getenv(driveEnvVar)); err != nil {
		// CheckDriveAllowed's errors name variables, never a value.
		fmt.Fprintf(os.Stderr, "FATAL: %s\n", pathlessError(err))
		os.Exit(1)
	}
}

// FindModuleRoot walks up from the current directory to find go.mod.
// Returns the fallback if the root is not found.
func FindModuleRoot(fallback string) string {
	dir, err := os.Getwd()
	if err != nil {
		return fallback
	}
	for {
		if _, err := localpath.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return fallback
		}

		dir = parent
	}
}

// FindTestCredentialDir locates the root .testdata/ test bundle relative
// to the module root. The durable bundle contract is config.toml,
// catalog.json, token_*.json, and optional fixtures.env.
func FindTestCredentialDir(moduleRoot string) string {
	dir := filepath.Join(moduleRoot, testBundleDir)

	if _, err := localpath.Stat(dir); err != nil {
		fmt.Fprintln(os.Stderr, "FATAL: .testdata/ directory not found under the module root")
		fmt.Fprintln(os.Stderr, "Run scripts/bootstrap-test-credentials.sh to create test credentials.")
		os.Exit(1)
	}

	return dir
}

// TokenFileName returns the token filename for the given canonical drive ID.
// Format: token_<type>_<account ID>.json (e.g., token_personal_4x4liijxfons.json).
func TokenFileName(driveID string) string {
	parts := strings.SplitN(driveID, ":", 2)
	if len(parts) < 2 {
		fmt.Fprintln(os.Stderr, "FATAL: cannot name a token file for a drive without a type prefix")
		os.Exit(1)
	}

	return tokenFilePrefix + parts[0] + "_" + parts[1] + ".json"
}

// metadataFilePerms is owner-only read/write for managed test credential files.
const metadataFilePerms = 0o600

// CopyCatalogFile copies the managed catalog from srcDir to dstDir when present.
// Missing catalogs are silently skipped; copy failures are fatal.
func CopyCatalogFile(srcDir, dstDir string) {
	src := filepath.Join(srcDir, testBundleCatalogFile)
	if _, err := localpath.Stat(src); err != nil {
		return
	}

	CopyFile(src, filepath.Join(dstDir, testBundleCatalogFile), metadataFilePerms)
}

// EnsureTestCredentialBundle verifies that the durable root bundle contains
// config.toml, catalog.json, and token files for the requested drive IDs.
// Crashes on failure because live tests cannot proceed without the bundle.
func EnsureTestCredentialBundle(dir string, driveIDs []string) {
	required := []string{
		filepath.Join(dir, testBundleConfigFile),
		filepath.Join(dir, testBundleCatalogFile),
	}
	for _, path := range required {
		if _, err := localpath.Stat(path); err != nil {
			fmt.Fprintf(os.Stderr, "FATAL: required test credential file not found: %s\n", credentialFileRole(path))
			fmt.Fprintln(os.Stderr, "Run scripts/bootstrap-test-credentials.sh to create test credentials.")
			os.Exit(1)
		}
	}

	roles := NewDriveRoles(driveIDs...)
	for _, driveID := range driveIDs {
		tokenPath := filepath.Join(dir, TokenFileName(driveID))
		if _, err := localpath.Stat(tokenPath); err != nil {
			fmt.Fprintf(os.Stderr, "FATAL: required token file of %s not found\n", roles.Role(driveID))
			fmt.Fprintln(os.Stderr, "Run scripts/bootstrap-test-credentials.sh to create test credentials.")
			os.Exit(1)
		}
	}
}

// CopyTestCredentialBundle copies the durable root credential bundle into an
// isolated config/data layout for tests.
func CopyTestCredentialBundle(srcDir, dstConfigDir, dstDataDir string, driveIDs []string) {
	EnsureTestCredentialBundle(srcDir, driveIDs)

	for _, driveID := range driveIDs {
		tokenName := TokenFileName(driveID)
		CopyFile(filepath.Join(srcDir, tokenName), filepath.Join(dstDataDir, tokenName), metadataFilePerms)
	}

	CopyCatalogFile(srcDir, dstDataDir)
	CopyFile(filepath.Join(srcDir, testBundleConfigFile), filepath.Join(dstConfigDir, testBundleConfigFile), testConfigFilePerms)
}

// CopyFile copies a file from src to dst with the given permissions.
// Crashes on failure because tests cannot proceed without the file.
func CopyFile(src, dst string, perm os.FileMode) {
	data, err := localpath.ReadFile(src)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: cannot read %s: %s\n", credentialFileRole(src), pathlessError(err))
		fmt.Fprintln(os.Stderr, "Run scripts/bootstrap-test-credentials.sh to create test credentials.")
		os.Exit(1)
	}

	if mkdirErr := localpath.MkdirAll(filepath.Dir(dst), metadataDirPerms); mkdirErr != nil {
		fmt.Fprintf(os.Stderr, "FATAL: creating destination directory for %s: %s\n", credentialFileRole(dst), pathlessError(mkdirErr))
		os.Exit(1)
	}

	file, err := localpath.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, perm)
	if err != nil {
		fmt.Fprintf(os.Stderr, "FATAL: opening destination file for %s: %s\n", credentialFileRole(dst), pathlessError(err))
		os.Exit(1)
	}

	if _, writeErr := file.Write(data); writeErr != nil {
		if closeErr := file.Close(); closeErr != nil {
			fmt.Fprintf(os.Stderr, "FATAL: writing %s: %s (close: %s)\n",
				credentialFileRole(dst), pathlessError(writeErr), pathlessError(closeErr))
			os.Exit(1)
		}

		fmt.Fprintf(os.Stderr, "FATAL: writing %s: %s\n", credentialFileRole(dst), pathlessError(writeErr))
		os.Exit(1)
	}

	if closeErr := file.Close(); closeErr != nil {
		fmt.Fprintf(os.Stderr, "FATAL: closing %s: %s\n", credentialFileRole(dst), pathlessError(closeErr))
		os.Exit(1)
	}
}

// The prints of this file go to a live job's stderr, which is public CI
// output, from TestMain, before the suite's masks exist. A credential path
// holds an account's ID in its file name (TokenFileName), so a print
// names a file by its role (credentialFileRole), a drive by its role
// (DriveRoles.Role) and an error by its text without its path
// (pathlessError); a source test holds every print of the file to that.

// tokenFilePrefix starts every token file's name (TokenFileName).
const tokenFilePrefix = "token_"

// credentialFileRole names a file of the credential bundle without its path:
// the bundle's config and catalog by their fixed names, a token file as one,
// and any other file as a test credential file.
func credentialFileRole(path string) string {
	switch name := filepath.Base(path); {
	case name == testBundleConfigFile, name == testBundleCatalogFile:
		return name
	case strings.HasPrefix(name, tokenFilePrefix):
		return "a token file"
	default:
		return "a test credential file"
	}
}

// pathlessError is err's text without the path a filesystem error carries:
// a *fs.PathError or *os.LinkError prints as its operation and cause.
func pathlessError(err error) string {
	if err == nil {
		return "<nil>"
	}
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Op + ": " + pathErr.Err.Error()
	}
	var linkErr *os.LinkError
	if errors.As(err, &linkErr) {
		return linkErr.Op + ": " + linkErr.Err.Error()
	}

	return err.Error()
}
