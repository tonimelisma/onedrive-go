// Command carrysignins makes the live tests' credential bundle readable by
// this version of onedrive-go. The bundle in the CI Key Vault was made by a
// version that named accounts by their address: its catalog has schema version
// 1, and its token files, config sections, shared-folder fixtures and the test
// drives and allowlist beside it spell the address. A live job runs this
// command right after it downloaded the bundle. It names every account by the
// ID a sign-in gives it now, from the user ID the catalog holds, and hands the
// new names to the job's later steps. The vault keeps its content and its
// secret names, so a rotated token goes back where it came from, and jobs of
// other versions still read the bundle.
//
// A bundle of the current schema is left as it is, and the command does
// nothing. Delete the command and its workflow steps once the vault holds such
// a bundle: one made with scripts/bootstrap-test-credentials.sh and uploaded
// with scripts/migrate-test-data-to-ci.sh.
//
// A live job's log is public. The command prints mask commands and counts, and
// its errors name a variable or a file by its role, never a value.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/testutil"
)

const (
	bundleDir         = ".testdata"
	addressSchema     = 1
	allowlistVariable = "ONEDRIVE_ALLOWED_TEST_ACCOUNTS"
	tokenFileSuffix   = "_TOKEN_FILE"
	masksFile         = "onedrive-test-masks"
	filePermissions   = 0o600
)

func main() {
	err := carry(context.Background(), &job{
		dir: bundleDir, getenv: os.Getenv, stdout: os.Stdout,
		envFile: os.Getenv("GITHUB_ENV"), runnerTemp: os.Getenv("RUNNER_TEMP"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "carry the test sign-ins over: %s\n", err)
		os.Exit(1)
	}
}

// job is what one run reads and writes: the bundle's folder and the runner's
// environment.
type job struct {
	dir        string
	getenv     func(string) string
	stdout     io.Writer
	envFile    string
	runnerTemp string
}

// addressCatalog is the catalog the bundle holds.
type addressCatalog struct {
	SchemaVersion int                       `json:"schema_version"`
	Accounts      map[string]addressAccount `json:"accounts"`
	Drives        map[string]addressDrive   `json:"drives"`
}

type addressAccount struct {
	Email                 string           `json:"email"`
	DriveType             string           `json:"drive_type"`
	UserID                string           `json:"user_id"`
	DisplayName           string           `json:"display_name"`
	OrgName               string           `json:"org_name"`
	PrimaryDriveID        string           `json:"primary_drive_id"`
	PrimaryDriveCanonical string           `json:"primary_drive_canonical_id"`
	AuthRequirementReason authstate.Reason `json:"auth_requirement_reason"`
}

type addressDrive struct {
	Owner             string `json:"owner_account_canonical_id"`
	DriveType         string `json:"drive_type"`
	CachedAt          string `json:"cached_at"`
	PrimaryForAccount bool   `json:"primary_for_account"`
	RemoteDriveID     string `json:"remote_drive_id"`
}

// accountIDs is the ID of each account of the bundle, by its type:address name.
type accountIDs map[string]string

func carry(ctx context.Context, j *job) error {
	catalogPath := config.CatalogPathForDataDir(j.dir)
	data, err := localpath.ReadFile(catalogPath)
	if err != nil {
		return errors.New("the bundle's catalog.json cannot be read")
	}
	var bundle addressCatalog
	if json.Unmarshal(data, &bundle) != nil {
		return errors.New("the bundle's catalog.json is not a catalog")
	}
	if bundle.SchemaVersion != addressSchema {
		return nil
	}

	ids := bundle.accountIDs()
	// Masked before anything else can print them.
	if maskErr := j.mask(ids); maskErr != nil {
		return maskErr
	}

	exports, tokens, err := j.driveVariables(&bundle, ids)
	if err != nil {
		return err
	}
	if err := j.renameTokenFiles(tokens); err != nil {
		return err
	}
	carried := func(name string) (string, bool) { return bundle.carried(ids, name) }
	if err := errors.Join(
		j.rewriteLines("config.toml", configSectionPattern, carried),
		j.rewriteLines("fixtures.env", fixtureDrivePattern, carried),
	); err != nil {
		return err
	}
	if err := bundle.write(ctx, j.dir, ids); err != nil {
		return err
	}
	if err := appendLines(j.envFile, exports); err != nil {
		return errors.New("the job's environment file cannot be written")
	}

	return j.printf("named %d test accounts by their ID\n", len(ids))
}

// accountIDs is the ID of each account of the bundle that has a user ID.
func (c *addressCatalog) accountIDs() accountIDs {
	ids := accountIDs{}
	for name := range c.Accounts {
		driveType, _, _ := strings.Cut(name, ":")
		if id, err := driveid.AccountID(driveType, c.Accounts[name].UserID); err == nil {
			ids[name] = id
		}
	}

	return ids
}

// renameTokenFiles gives the bundle's token files their new names. One the
// job did not download is no error.
func (j *job) renameTokenFiles(tokens map[string]string) error {
	for from, to := range tokens {
		err := localpath.Rename(filepath.Join(j.dir, from), filepath.Join(j.dir, to))
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return errors.New("a token file cannot be renamed")
		}
	}

	return nil
}

// carried is a drive ID the bundle spells with an address, spelled with its
// account's ID. It is false for one whose account the bundle does not hold or
// cannot tell: two accounts at one address and no record of which one.
func (c *addressCatalog) carried(ids accountIDs, name string) (string, bool) {
	driveType, rest, _ := strings.Cut(name, ":")
	address, item, hasItem := strings.Cut(rest, ":")

	var owners []string
	switch {
	case driveType != driveid.DriveTypeShared:
		if driveType == driveid.DriveTypeSharePoint {
			driveType = driveid.DriveTypeBusiness
		}
		owners = []string{driveType + ":" + address}
	case c.Drives[name].Owner != "":
		owners = []string{c.Drives[name].Owner}
	default:
		for account := range c.Accounts {
			if _, accountAddress, _ := strings.Cut(account, ":"); accountAddress == address {
				owners = append(owners, account)
			}
		}
	}
	if len(owners) != 1 || ids[owners[0]] == "" {
		return "", false
	}

	carried := name[:strings.Index(name, ":")+1] + ids[owners[0]]
	if hasItem {
		carried += ":" + item
	}
	if _, err := driveid.NewCanonicalID(carried); err != nil {
		return "", false
	}

	return carried, true
}

// driveVariables is the job's drive variables with the drives' new IDs, as
// lines of its environment file, and each test drive's token file, by its name
// in the bundle. An allowlist entry of an account the bundle does not hold is
// left out: no test can sign in to it.
func (j *job) driveVariables(bundle *addressCatalog, ids accountIDs) (exports []string, tokens map[string]string, err error) {
	tokens = map[string]string{}
	for _, variable := range []string{
		"ONEDRIVE_TEST_DRIVE", "ONEDRIVE_TEST_DRIVE_2",
		testutil.WritableShortcutParentDriveEnvVar, testutil.ReadOnlyShortcutParentDriveEnvVar,
	} {
		drive := strings.TrimSpace(j.getenv(variable))
		if drive == "" {
			continue
		}
		carried, ok := bundle.carried(ids, drive)
		if !ok {
			return nil, nil, fmt.Errorf("the bundle's catalog.json holds no user ID of the account %s names; "+
				"make a new bundle with scripts/bootstrap-test-credentials.sh", variable)
		}
		exports = append(exports, variable+"="+carried)
		if tokenFile := j.getenv(variable + tokenFileSuffix); tokenFile != "" {
			tokens[tokenFile] = testutil.TokenFileName(carried)
			exports = append(exports, variable+tokenFileSuffix+"="+tokens[tokenFile])
		}
	}

	var allowed []string
	for _, entry := range strings.Split(j.getenv(allowlistVariable), ",") {
		if carried, ok := bundle.carried(ids, strings.TrimSpace(entry)); ok {
			allowed = append(allowed, carried)
		}
	}
	exports = append(exports, allowlistVariable+"="+strings.Join(allowed, ","))

	return exports, tokens, nil
}

var (
	// configSectionPattern finds the drive a section of config.toml is for.
	configSectionPattern = regexp.MustCompile(`^\s*\["([a-z]+:[^"]+)"\]`)
	// fixtureDrivePattern finds the drive or shared folder a variable of
	// fixtures.env holds.
	fixtureDrivePattern = regexp.MustCompile(`^\s*\w+\s*=\s*["']?((?:personal|business|sharepoint|shared):[^"'\s]+)`)
)

// rewriteLines rewrites the drive pattern's first group finds in each line of
// one of the bundle's files. A file the job did not download is no error.
func (j *job) rewriteLines(name string, pattern *regexp.Regexp, carried func(string) (string, bool)) error {
	path := filepath.Join(j.dir, name)
	data, err := localpath.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("the bundle's %s cannot be read", name)
	}

	lines := strings.Split(string(data), "\n")
	for i, line := range lines {
		at := pattern.FindStringSubmatchIndex(line)
		if at == nil {
			continue
		}
		drive, ok := carried(line[at[2]:at[3]])
		if !ok {
			return fmt.Errorf("line %d of the bundle's %s names an account its catalog.json does not tell", i+1, name)
		}
		lines[i] = line[:at[2]] + drive + line[at[3]:]
	}
	if err := localpath.WriteDisposableFile(path, []byte(strings.Join(lines, "\n")), filePermissions); err != nil {
		return fmt.Errorf("the bundle's %s cannot be written", name)
	}

	return nil
}

// write replaces the bundle's catalog with the one a sign-in to each of its
// accounts writes now.
func (c *addressCatalog) write(ctx context.Context, dir string, ids accountIDs) error {
	if err := localpath.Remove(config.CatalogPathForDataDir(dir)); err != nil {
		return errors.New("the bundle's catalog.json cannot be replaced")
	}
	if err := config.UpdateCatalogForDataDir(ctx, dir, func(catalog *config.Catalog) error {
		for name := range ids {
			account := c.Accounts[name]
			id, _ := c.carried(ids, name)
			primary, _ := c.carried(ids, account.PrimaryDriveCanonical)
			catalog.UpsertAccount(&config.CatalogAccount{
				CanonicalID: id, Email: account.Email, DriveType: account.DriveType, UserID: account.UserID,
				DisplayName: account.DisplayName, OrgName: account.OrgName, PrimaryDriveID: account.PrimaryDriveID,
				PrimaryDriveCanonical: primary, AuthRequirementReason: account.AuthRequirementReason,
			})
		}
		for name := range c.Drives {
			drive := c.Drives[name]
			if id, ok := c.carried(ids, name); ok {
				catalog.UpsertDrive(&config.CatalogDrive{
					CanonicalID: id, DriveType: drive.DriveType, CachedAt: drive.CachedAt,
					PrimaryForAccount: drive.PrimaryForAccount, RemoteDriveID: drive.RemoteDriveID,
				})
			}
		}

		return nil
	}); err != nil {
		return errors.New("the bundle's catalog.json cannot be written")
	}

	return nil
}

// mask hides the accounts' IDs in the job's log and lists them for the step
// that redacts its artifacts.
func (j *job) mask(ids accountIDs) error {
	values := make([]string, 0, len(ids))
	for _, id := range ids {
		values = append(values, id)
	}
	slices.Sort(values)
	for _, value := range values {
		if err := j.printf("::add-mask::%s\n", value); err != nil {
			return err
		}
	}
	if err := appendLines(filepath.Join(j.runnerTemp, masksFile), values); err != nil {
		return errors.New("the job's list of masks cannot be written")
	}

	return nil
}

func (j *job) printf(format string, args ...any) error {
	if _, err := fmt.Fprintf(j.stdout, format, args...); err != nil {
		return fmt.Errorf("print: %w", err)
	}

	return nil
}

func appendLines(path string, lines []string) (err error) {
	file, err := localpath.OpenFile(path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, filePermissions)
	if err != nil {
		return fmt.Errorf("open: %w", err)
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	for _, line := range lines {
		if _, err := file.WriteString(line + "\n"); err != nil {
			return fmt.Errorf("write: %w", err)
		}
	}

	return nil
}
