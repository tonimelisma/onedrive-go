package testutil

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

// allowlistEnvVar holds the drives a live run may touch.
const allowlistEnvVar = "ONEDRIVE_ALLOWED_TEST_ACCOUNTS"

// recordedNamesFile, in the credential bundle, holds the names a live run met
// that no fixture and no catalog gives: one JSON string on each line.
const recordedNamesFile = "recorded-names"

// LiveValues is everything a live job knows about its test accounts: what the
// credential bundle, the fixtures and the job's variables say, and the names
// the run records as it meets them.
type LiveValues struct {
	drives     []string
	identities []IdentityRole
	namesPath  string
	// recordedSize is the size of the names' file that roles was built with.
	recordedSize int64
	roles        DriveRoles
}

// LoadLiveValues reads the values of the module at moduleRoot. Without the
// bundle's catalog, its fixtures, a configured drive's account or the drive ID
// of an account's own drive it fails: whoever asks is about to print. Its errors name files and variables, never
// a value.
func LoadLiveValues(moduleRoot string) (*LiveValues, error) {
	bundle := filepath.Join(moduleRoot, testBundleDir)
	for _, name := range []string{testBundleCatalogFile, testBundleFixturesFile} {
		if _, err := localpath.Stat(filepath.Join(bundle, name)); err != nil {
			return nil, fmt.Errorf("the credential bundle's %s cannot be read: %s", name, pathlessError(err))
		}
	}
	cfg, err := LoadLiveTestConfig(moduleRoot)
	if err != nil {
		return nil, err
	}
	catalog, err := config.LoadCatalogForDataDir(bundle)
	if err != nil {
		return nil, fmt.Errorf("the credential bundle's %s cannot be read", testBundleCatalogFile)
	}

	values := &LiveValues{
		drives:    []string{cfg.PrimaryDrive, cfg.SecondaryDrive},
		namesPath: filepath.Join(bundle, recordedNamesFile),
	}
	for i, driveID := range values.drives {
		if driveID != "" && cfg.AccountEmail(driveID) == "" {
			return nil, fmt.Errorf("the credential bundle's %s does not describe the account of %s%d",
				testBundleCatalogFile, driveRolePrefix, i+1)
		}
	}
	others := strings.Split(os.Getenv(allowlistEnvVar), ",")
	for _, cid := range slices.Concat(catalog.SortedAccountKeys(), catalog.SortedDriveKeys()) {
		others = append(others, cid.String())
	}
	for _, driveID := range others {
		if driveID = strings.TrimSpace(driveID); driveID != "" && !slices.Contains(values.drives, driveID) {
			values.drives = append(values.drives, driveID)
		}
	}
	for _, cid := range catalog.SortedAccountKeys() {
		if i := slices.Index(values.drives, cid.String()); catalog.Drives[cid].RemoteDriveID == "" {
			return nil, fmt.Errorf("the credential bundle's %s has no drive ID of %s%d, which no log may show; "+
				"run scripts/bootstrap-test-credentials.sh to make a new bundle", testBundleCatalogFile, driveRolePrefix, i+1)
		}
	}
	values.identities = append(catalogIdentities(catalog, values.drives), FixtureIdentities(&cfg.Fixtures)...)

	if err := values.build(); err != nil {
		return nil, err
	}

	return values, nil
}

// Roles names every value by its role, the names recorded so far among them.
func (v *LiveValues) Roles() (DriveRoles, error) {
	info, err := localpath.Stat(v.namesPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return DriveRoles{}, fmt.Errorf("the recorded names cannot be read: %s", pathlessError(err))
	}
	// The file only grows.
	if err == nil && info.Size() != v.recordedSize {
		if err := v.build(); err != nil {
			return DriveRoles{}, err
		}
	}

	return v.roles, nil
}

func (v *LiveValues) build() error {
	recorded, err := localpath.ReadFile(v.namesPath)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("the recorded names cannot be read: %s", pathlessError(err))
	}
	// A line another process is still writing is read once it is whole.
	recorded = recorded[:bytes.LastIndexByte(recorded, '\n')+1]
	identities := slices.Clone(v.identities)
	for line := range bytes.Lines(recorded) {
		var name string
		if err := json.Unmarshal(line, &name); err != nil {
			return errors.New("the recorded names hold a line that is no name")
		}
		identities = append(identities, IdentityRole{Value: name, Role: "recorded-name", IsName: true})
	}
	v.recordedSize = int64(len(recorded))
	v.roles = NewSuiteRoles(v.drives, identities)

	return nil
}

// NameRecorder adds names a live run met to the ones Redact replaces, before
// anything prints them.
type NameRecorder struct {
	path string
	// mu guards seen and keeps the appends to the file whole.
	mu sync.Mutex
	// seen holds the names this process recorded.
	seen map[string]bool
}

// NewNameRecorder records for the live run of the module at moduleRoot.
func NewNameRecorder(moduleRoot string) *NameRecorder {
	return &NameRecorder{path: filepath.Join(moduleRoot, testBundleDir, recordedNamesFile), seen: map[string]bool{}}
}

// Record adds names. When it returns nil, whatever prints one of them from
// now on is redacted.
func (r *NameRecorder) Record(names ...string) (err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var added []byte
	for _, name := range names {
		if name == "" || r.seen[name] {
			continue
		}
		line, marshalErr := json.Marshal(name)
		if marshalErr != nil {
			return errors.New("record a name: it is no text")
		}
		added = append(append(added, line...), '\n')
		r.seen[name] = true
	}
	if len(added) == 0 {
		return nil
	}

	file, err := localpath.OpenFile(r.path, os.O_APPEND|os.O_WRONLY|os.O_CREATE, metadataFilePerms)
	if err != nil {
		return fmt.Errorf("record names: %s", pathlessError(err))
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if _, err := file.Write(added); err != nil {
		return fmt.Errorf("record names: %s", pathlessError(err))
	}

	return nil
}

// RecordListing records the names a command's --json output gives to what
// other people share: whom something belongs to (ownerNameKeys), a person's
// first name too, and the names of the shared items. Any other output holds
// none. A name isOwn reports is the run's own and stays readable.
func (r *NameRecorder) RecordListing(output string, isOwn func(string) bool) error {
	if !json.Valid([]byte(output)) {
		return nil
	}
	var document any
	if err := json.Unmarshal([]byte(output), &document); err != nil {
		return errors.New("record the names of a listing: it cannot be decoded")
	}

	return r.Record(slices.DeleteFunc(listedNames(document), isOwn)...)
}

func listedNames(node any) []string {
	var names []string
	switch node := node.(type) {
	case []any:
		for _, element := range node {
			names = append(names, listedNames(element)...)
		}
	case map[string]any:
		for key, value := range node {
			text, isText := value.(string)
			switch {
			case !isText:
				names = append(names, listedNames(value)...)
			case slices.Contains(ownerNameKeys(), key):
				names = append(names, text, sharerFirstName(text))
			case (key == "name" || key == "display_name") && isSharedItem(node):
				names = append(names, text)
			}
		}
	}

	return names
}

// isSharedItem reports a listing's object that says how to reach something
// another person shares, or who does.
func isSharedItem(object map[string]any) bool {
	return slices.ContainsFunc([]string{
		"selector", "shared_selector", "shared_by_name", "shared_by_email", "owner_name", "owner_email",
	}, func(key string) bool {
		value, isText := object[key].(string)
		return isText && value != ""
	})
}

// catalogIdentities lists what the catalog holds about each drive and its
// account, by the drive's role: the drive's Graph ID as drive-N-id (the
// drive's record and the account's primary drive), the account's address as
// drive-N-account, and its user ID, display name, the first name shared
// discovery labels its folders with, and organization as drive-N-account-id,
// -name, -first-name and -org.
func catalogIdentities(catalog *config.Catalog, driveIDs []string) []IdentityRole {
	var identities []IdentityRole
	for i, driveID := range driveIDs {
		cid, err := driveid.NewCanonicalID(driveID)
		if err != nil {
			continue
		}
		role := driveRolePrefix + strconv.Itoa(i+1)
		accountCID := cid
		if drive, found := catalog.DriveByCanonicalID(cid); found {
			identities = append(identities, IdentityRole{Value: drive.RemoteDriveID, Role: role + "-id"})
			if owner := catalog.OwnerOf(cid); !owner.IsZero() {
				accountCID = owner
			}
		}
		if account, found := catalog.AccountByCanonicalID(accountCID); found {
			accountRole := role + driveAccountSuffix
			identities = append(identities,
				IdentityRole{Value: catalog.Drives[accountCID].RemoteDriveID, Role: role + "-id"},
				IdentityRole{Value: account.UserID, Role: accountRole + "-id"},
				IdentityRole{Value: account.Email, Role: accountRole},
				IdentityRole{Value: account.OrgName, Role: accountRole + "-org", IsName: true},
			)
			identities = append(identities, AccountNameIdentities(account.DisplayName, accountRole)...)
		}
	}

	return identities
}

// pathlessError is err's text without the path a filesystem error carries,
// whose folder can be a person's own: the filter's errors are printed as they
// are.
func pathlessError(err error) string {
	var pathErr *fs.PathError
	if errors.As(err, &pathErr) {
		return pathErr.Op + ": " + pathErr.Err.Error()
	}

	return err.Error()
}
