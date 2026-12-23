package config

import (
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// accountCIDForDrive returns the account canonical ID that owns this drive.
// Personal and business drives own themselves. SharePoint drives belong to the
// business account with the same email. Shared drives are resolved separately
// from the catalog drive record.
func accountCIDForDrive(cid driveid.CanonicalID) driveid.CanonicalID {
	switch {
	case cid.IsPersonal(), cid.IsBusiness():
		return cid
	case cid.IsSharePoint():
		biz, err := driveid.Construct(driveid.DriveTypeBusiness, cid.Email())
		if err != nil {
			return driveid.CanonicalID{}
		}

		return biz
	default:
		return driveid.CanonicalID{}
	}
}

// DriveBelongsToAccount reports whether the drive cid belongs to account:
// the owner its catalog record names, or else the account of its kind at the
// address. A shared folder with no owner on record belongs to neither of two
// accounts at one address.
func (c *Catalog) DriveBelongsToAccount(cid, account driveid.CanonicalID) bool {
	if record, found := c.DriveByCanonicalID(cid); found {
		if owner, hasOwner := record.Owner(); hasOwner {
			return owner.Equal(account)
		}
	}

	return kindBelongsToAccount(cid.DriveType(), account)
}

// StateDBBelongsToAccount reports whether the state database at path is a
// drive of account, for an address two accounts share. A store is named by
// its drive's ID, so it follows the rule of DriveBelongsToAccount: the owner
// on the record of the drive that uses path, or else the account of the kind
// its name carries.
func (c *Catalog) StateDBBelongsToAccount(path string, account driveid.CanonicalID) bool {
	if DriveStatePath(account) == path {
		return true
	}
	for key := range c.Drives {
		cid, err := driveid.NewCanonicalID(c.Drives[key].CanonicalID)
		if err == nil && DriveStatePath(cid) == path {
			return c.DriveBelongsToAccount(cid, account)
		}
	}

	return kindBelongsToAccount(stateDBDriveType(filepath.Base(path)), account)
}

// kindBelongsToAccount gives a drive to the account of its kind at its
// address: a personal drive to the personal account, a work or SharePoint
// drive to the work or school account, a shared folder to neither.
func kindBelongsToAccount(driveType string, account driveid.CanonicalID) bool {
	switch driveType {
	case driveid.DriveTypePersonal:
		return account.IsPersonal()
	case driveid.DriveTypeBusiness, driveid.DriveTypeSharePoint:
		return account.IsBusiness()
	default:
		return false
	}
}

// stateDBDriveType is the drive type the file name of a state database
// carries, or "" for a name that is not one.
func stateDBDriveType(name string) string {
	inner, hasPrefix := strings.CutPrefix(name, stateDBPrefix)
	inner, hasSuffix := strings.CutSuffix(inner, stateDBSuffix)
	driveType, _, named := strings.Cut(inner, "_")
	if !hasPrefix || !hasSuffix || !named {
		return ""
	}

	return driveType
}
