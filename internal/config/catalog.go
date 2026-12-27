package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

const (
	catalogFileName = "catalog.json"

	// catalogSchema is the version of the catalog file this version reads and
	// writes. A change that keeps an older file readable leaves it as it is:
	// another version means that everybody signs in again. A new field that must
	// survive a write by an older version needs one all the same, because that
	// write leaves out what it does not know (decodeCatalog).
	catalogSchema = 2
)

// Catalog is the managed inventory authority for accounts and drives.
// User-editable config.toml continues to own only configured drive sections
// and global settings.
type Catalog struct {
	SchemaVersion int                       `json:"schema_version"`
	Accounts      map[string]CatalogAccount `json:"accounts"`
	Drives        map[string]CatalogDrive   `json:"drives"`
	// PassedOver are the keys of the drive records the file has and this catalog
	// does not, because they are no drive IDs, in order (passOverDrives).
	PassedOver []string `json:"-"`
}

// CatalogAccount is one account. Its key holds its permanent ID and never
// changes; Email is the address Graph last reported for it. The account's own
// drive has the account's ID, so its record is the drive under the same key.
type CatalogAccount struct {
	// CanonicalID is the record's key, which the file says once.
	CanonicalID           string           `json:"-"`
	Email                 string           `json:"email"`
	UserID                string           `json:"user_id,omitempty"`
	DisplayName           string           `json:"display_name,omitempty"`
	OrgName               string           `json:"org_name,omitempty"`
	AuthRequirementReason authstate.Reason `json:"auth_requirement_reason,omitempty"`
	// IdentityCheckDueAt is when the account's identity (the email Graph
	// reports for it) is next asked for, RFC 3339 in UTC. Empty means due.
	// See RecordAccountIdentityCheck.
	IdentityCheckDueAt string `json:"identity_check_due_at,omitempty"`
}

// CatalogDrive is one drive. Its type and the account it is reached through
// follow from its ID (Catalog.OwnerOf).
type CatalogDrive struct {
	// CanonicalID is the record's key, which the file says once.
	CanonicalID   string `json:"-"`
	RemoteDriveID string `json:"remote_drive_id,omitempty"`
}

// ID returns the account's own canonical ID, and whether the record holds one.
func (a *CatalogAccount) ID() (driveid.CanonicalID, bool) {
	return parseCatalogID(a.CanonicalID)
}

// parseCatalogID is the one place a catalog record's ID is parsed. A catalog
// that was read or written holds only canonical IDs (decodeCatalog,
// encodeCatalog), so a value that is set parses; one that does not, which
// only a catalog built in memory past those checks could hold, reads as not
// set, and the parse error is dropped on purpose.
func parseCatalogID(value string) (driveid.CanonicalID, bool) {
	if value == "" {
		return driveid.CanonicalID{}, false
	}

	cid, err := driveid.NewCanonicalID(value)
	if err != nil {
		return driveid.CanonicalID{}, false
	}

	return cid, true
}

func DefaultCatalog() *Catalog {
	return &Catalog{
		SchemaVersion: catalogSchema,
		Accounts:      make(map[string]CatalogAccount),
		Drives:        make(map[string]CatalogDrive),
	}
}

func CatalogPathForDataDir(dataDir string) string {
	return filepath.Join(dataDir, catalogFileName)
}

func LoadCatalog() (*Catalog, error) {
	return LoadCatalogForDataDir(DefaultDataDir())
}

func LoadCatalogForDataDir(dataDir string) (*Catalog, error) {
	return loadCatalogFromPath(CatalogPathForDataDir(dataDir))
}

func loadCatalogFromPath(path string) (*Catalog, error) {
	data, exists, err := readManagedFileIfExists(defaultConfigIO(), path)
	if err != nil {
		return nil, fmt.Errorf("reading catalog: %w", err)
	}
	if !exists {
		return DefaultCatalog(), nil
	}

	return decodeCatalog(path, data)
}

// decodeCatalog decodes one catalog file's bytes (see "Catalog JSON Policy" in
// config.md); path only names the file in errors. Bytes that are no catalog are
// ErrInvalidConfig: they stay so until somebody changes the file.
func decodeCatalog(path string, data []byte) (*Catalog, error) {
	catalog, err := parseCatalog(path, data)

	return catalog, markInvalidConfig(err)
}

// parseCatalog leaves a field it does not know unread, and the next write
// leaves it out.
func parseCatalog(path string, data []byte) (*Catalog, error) {
	var schema struct {
		Version int `json:"schema_version"`
	}
	if err := json.NewDecoder(bytes.NewReader(data)).Decode(&schema); err != nil {
		return nil, fmt.Errorf("decoding catalog: %w", err)
	}
	if schema.Version != catalogSchema {
		return nil, fmt.Errorf("catalog %s has schema version %d, and this onedrive-go reads version %d; "+
			"remove the file and run 'onedrive-go login' for each account", path, schema.Version, catalogSchema)
	}

	var catalog Catalog
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&catalog); err != nil {
		return nil, fmt.Errorf("decoding catalog: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("decoding catalog: trailing data after top-level object")
		}
		return nil, fmt.Errorf("decoding catalog trailing data: %w", err)
	}

	catalog.normalize()
	catalog.passOverDrives()
	if err := catalog.checkCanonicalIDs(path); err != nil {
		return nil, err
	}

	return &catalog, nil
}

// passOverDrives takes each drive record whose key is no drive ID out of a
// catalog that was read, and keeps its key in PassedOver. No lookup could find
// such a record, and all it can hold is the drive's ID on OneDrive, which
// 'drive add' or a sign-in asks for again, so it is not worth stopping for. The
// file has it until the next write. Version 0.1.278 wrote one for a SharePoint ID
// without its site or library.
func (c *Catalog) passOverDrives() {
	for _, key := range c.SortedDriveKeys() {
		if _, err := driveid.NewCanonicalID(key); err != nil {
			c.PassedOver = append(c.PassedOver, key)
			delete(c.Drives, key)
		}
	}
}

// catalogRepairHint is what a refused catalog tells the user to do. Every
// command reads the catalog, so the way out is the file itself: correct or
// remove the entry, or remove the file and sign in again, which rebuilds the
// account and its primary drive (drive add then completes any other drive
// config.toml still names).
const catalogRepairHint = "correct or remove that entry, or remove the file and run 'onedrive-go login' for each account"

// checkCanonicalIDs refuses the whole catalog when a record's key is no drive
// ID (driveid.NewCanonicalID), because no lookup would find the record. On a
// read only an account's can be, whose record says who is signed in. A write
// that would store either fails, so no writer adds a record that the next read
// refuses or passes over.
func (c *Catalog) checkCanonicalIDs(path string) error {
	for _, table := range []struct {
		name string
		keys []string
	}{{name: "accounts", keys: c.SortedAccountKeys()}, {name: "drives", keys: c.SortedDriveKeys()}} {
		for _, key := range table.keys {
			if _, err := driveid.NewCanonicalID(key); err != nil {
				return fmt.Errorf("catalog %s: %s[%q] key is not a drive ID (%w); %s",
					path, table.name, key, err, catalogRepairHint)
			}
		}
	}

	return nil
}

// saveCatalogForDataDir writes the whole catalog without taking its lock: the
// caller holds it (updateCatalog) or plays another process that does (tests).
// Every other writer goes through UpdateCatalogForDataDir or AddDrive.
func saveCatalogForDataDir(dataDir string, catalog *Catalog) error {
	path := CatalogPathForDataDir(dataDir)
	data, err := encodeCatalog(path, catalog)
	if err != nil {
		return fmt.Errorf("writing catalog: %w", err)
	}

	if err := atomicWriteFile(path, data); err != nil {
		return fmt.Errorf("writing catalog: %w", err)
	}

	return nil
}

// encodeCatalog renders the catalog file, refusing a record whose key is no
// drive ID (checkCanonicalIDs); path only names the file in errors.
func encodeCatalog(path string, catalog *Catalog) ([]byte, error) {
	catalog.normalize()
	if err := catalog.checkCanonicalIDs(path); err != nil {
		return nil, err
	}

	data, err := json.MarshalIndent(catalog, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encoding catalog: %w", err)
	}

	return data, nil
}

// UpdateCatalog is UpdateCatalogForDataDir on the default data directory.
func UpdateCatalog(ctx context.Context, update func(*Catalog) error) error {
	return UpdateCatalogForDataDir(ctx, DefaultDataDir(), update)
}

// UpdateCatalogForDataDir is the catalog's read-modify-write under the
// catalog lock (see configLocker.updateCatalog). update must not take a config
// or catalog lock itself. The wait for the lock ends when ctx does.
func UpdateCatalogForDataDir(ctx context.Context, dataDir string, update func(*Catalog) error) error {
	return defaultConfigLocker().updateCatalog(ctx, dataDir, update)
}

func (c *Catalog) normalize() {
	if c.SchemaVersion == 0 {
		c.SchemaVersion = catalogSchema
	}
	if c.Accounts == nil {
		c.Accounts = make(map[string]CatalogAccount)
	}
	if c.Drives == nil {
		c.Drives = make(map[string]CatalogDrive)
	}
	for key, account := range c.Accounts {
		account.CanonicalID = key
		c.Accounts[key] = account
	}
	for key, drive := range c.Drives {
		drive.CanonicalID = key
		c.Drives[key] = drive
	}
}

func (c *Catalog) SortedAccountKeys() []string {
	keys := make([]string, 0, len(c.Accounts))
	for key := range c.Accounts {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (c *Catalog) SortedDriveKeys() []string {
	keys := make([]string, 0, len(c.Drives))
	for key := range c.Drives {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func (c *Catalog) DriveByCanonicalID(cid driveid.CanonicalID) (CatalogDrive, bool) {
	if c == nil || cid.IsZero() {
		return CatalogDrive{}, false
	}
	drive, ok := c.Drives[cid.String()]
	return drive, ok
}

func (c *Catalog) AccountByCanonicalID(cid driveid.CanonicalID) (CatalogAccount, bool) {
	if c == nil || cid.IsZero() {
		return CatalogAccount{}, false
	}
	account, ok := c.Accounts[cid.String()]
	return account, ok
}

func (c *Catalog) UpsertAccount(account *CatalogAccount) {
	c.normalize()
	c.Accounts[account.CanonicalID] = *account
}

func (c *Catalog) UpsertDrive(drive *CatalogDrive) {
	if drive == nil {
		return
	}
	c.normalize()
	c.Drives[drive.CanonicalID] = *drive
}

func (c *Catalog) DeleteAccount(cid driveid.CanonicalID) {
	if cid.IsZero() {
		return
	}
	delete(c.Accounts, cid.String())
}

func (c *Catalog) DeleteDrive(cid driveid.CanonicalID) {
	if cid.IsZero() {
		return
	}
	delete(c.Drives, cid.String())
}

// DrivesForAccount lists the records of the account's drives.
func (c *Catalog) DrivesForAccount(accountCID driveid.CanonicalID) []CatalogDrive {
	if accountCID.IsZero() {
		return nil
	}
	var out []CatalogDrive
	for _, key := range c.SortedDriveKeys() {
		drive := c.Drives[key]
		if cid, hasID := parseCatalogID(drive.CanonicalID); hasID && cid.AccountID() == accountCID.AccountID() {
			out = append(out, drive)
		}
	}
	return out
}
