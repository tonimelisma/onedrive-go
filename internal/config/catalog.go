package config

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"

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

// Catalog is the managed inventory authority for accounts and drives, each
// record under its ID. User-editable config.toml continues to own only
// configured drive sections and global settings.
type Catalog struct {
	Accounts map[driveid.CanonicalID]CatalogAccount `json:"accounts"`
	Drives   map[driveid.CanonicalID]CatalogDrive   `json:"drives"`
	// PassedOver are the keys of the drive records the file has and this catalog
	// does not, because they are no drive IDs, in order (parseCatalog).
	PassedOver []string `json:"-"`
}

// CatalogAccount is one account. Its key holds its permanent ID and never
// changes; Email is the address Graph last reported for it. The account's own
// drive has the account's ID, so its record is the drive under the same key.
type CatalogAccount struct {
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
	RemoteDriveID string `json:"remote_drive_id,omitempty"`
}

func DefaultCatalog() *Catalog {
	return &Catalog{
		Accounts: make(map[driveid.CanonicalID]CatalogAccount),
		Drives:   make(map[driveid.CanonicalID]CatalogDrive),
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
// leaves it out. An account record whose key is no drive ID
// (driveid.NewCanonicalID) refuses the whole catalog, because it says who is
// signed in. Such a drive record is passed over: all it can hold is the drive's
// ID on OneDrive, which 'drive add' or a sign-in asks for again, so it is not
// worth stopping for. The file has it until the next write. Version 0.1.278
// wrote one for a SharePoint ID without its site or library.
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

	var file struct {
		Accounts map[string]CatalogAccount `json:"accounts"`
		Drives   map[string]CatalogDrive   `json:"drives"`
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(&file); err != nil {
		return nil, fmt.Errorf("decoding catalog: %w", err)
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return nil, errors.New("decoding catalog: trailing data after top-level object")
		}
		return nil, fmt.Errorf("decoding catalog trailing data: %w", err)
	}

	catalog := DefaultCatalog()
	for _, key := range slices.Sorted(maps.Keys(file.Accounts)) {
		id, err := driveid.NewCanonicalID(key)
		if err != nil {
			return nil, fmt.Errorf("catalog %s: accounts[%q] key is not a drive ID (%w); %s", path, key, err, catalogRepairHint)
		}
		catalog.Accounts[id] = file.Accounts[key]
	}
	for _, key := range slices.Sorted(maps.Keys(file.Drives)) {
		id, err := driveid.NewCanonicalID(key)
		if err != nil {
			catalog.PassedOver = append(catalog.PassedOver, key)
			continue
		}
		catalog.Drives[id] = file.Drives[key]
	}

	return catalog, nil
}

// catalogRepairHint is what a refused catalog tells the user to do. Every
// command reads the catalog, so the way out is the file itself: correct or
// remove the entry, or remove the file and sign in again, which rebuilds the
// account and its primary drive (drive add then completes any other drive
// config.toml still names).
const catalogRepairHint = "correct or remove that entry, or remove the file and run 'onedrive-go login' for each account"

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

// encodeCatalog renders the catalog file, refusing a record without an ID, the
// one key the next read would not take; path only names the file in errors.
func encodeCatalog(path string, catalog *Catalog) ([]byte, error) {
	_, account := catalog.Accounts[driveid.CanonicalID{}]
	_, drive := catalog.Drives[driveid.CanonicalID{}]
	if account || drive {
		return nil, fmt.Errorf("catalog %s: a record has no drive ID", path)
	}

	data, err := json.MarshalIndent(struct {
		SchemaVersion int `json:"schema_version"`
		*Catalog
	}{SchemaVersion: catalogSchema, Catalog: catalog}, "", "  ")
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

// SortedAccountKeys lists the IDs of the accounts, in order.
func (c *Catalog) SortedAccountKeys() []driveid.CanonicalID {
	return sortedIDs(c.Accounts)
}

// SortedDriveKeys lists the IDs of the drives, in order.
func (c *Catalog) SortedDriveKeys() []driveid.CanonicalID {
	return sortedIDs(c.Drives)
}

func (c *Catalog) DriveByCanonicalID(cid driveid.CanonicalID) (CatalogDrive, bool) {
	if c == nil {
		return CatalogDrive{}, false
	}
	drive, ok := c.Drives[cid]
	return drive, ok
}

func (c *Catalog) AccountByCanonicalID(cid driveid.CanonicalID) (CatalogAccount, bool) {
	if c == nil {
		return CatalogAccount{}, false
	}
	account, ok := c.Accounts[cid]
	return account, ok
}
