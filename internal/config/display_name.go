package config

import (
	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// DefaultDisplayName is the name of a drive whose section has no
// display_name. account is what a person knows the drive's account by
// (AccountLabel):
//
//   - personal/business: the account (e.g., "me@outlook.com")
//   - sharepoint with site+library: "site / library" (e.g., "marketing / Docs")
//   - sharepoint without site+library: the account
//   - shared: a placeholder with the account (drive add writes the
//     folder's own name into the section)
//
// It is computed when it is shown and never stored, so it always has the
// address the catalog has.
func DefaultDisplayName(cid driveid.CanonicalID, account string) string {
	switch {
	case cid.IsSharePoint() && cid.Site() != "" && cid.Library() != "":
		return cid.Site() + " / " + cid.Library()

	case cid.IsShared():
		return "Shared from " + account

	default:
		return account
	}
}

// driveDisplayName is the name a configured drive goes by: its section's
// display_name, or the default.
func (c *Catalog) driveDisplayName(cid driveid.CanonicalID, drive *Drive) string {
	if drive.DisplayName != "" {
		return drive.DisplayName
	}

	return DefaultDisplayName(cid, c.AccountLabel(cid))
}
