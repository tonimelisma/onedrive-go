package config

import (
	"fmt"
	"path/filepath"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// A token file is named token_{type}_{account ID}.json for the account it signs in.
const (
	tokenFilePrefix = "token_"
	tokenFileSuffix = ".json"
)

// DriveTokenPath returns the token file path for a canonical drive ID.
// Personal and business drives have their own token. SharePoint drives
// share the business account's token (same OAuth session). Shared drives
// use the token of the account they are shared with, whose type the catalog
// knows. It is empty when the catalog does not have that account.
//
// Examples:
//
//	"personal:4x4liijxfons"                    -> "{dataDir}/token_personal_4x4liijxfons.json"
//	"sharepoint:7qk2m5vxj3wd:marketing:Docs"   -> "{dataDir}/token_business_7qk2m5vxj3wd.json"
//	"shared:4x4liijxfons:drv123:item456"       -> "{dataDir}/token_personal_4x4liijxfons.json"
func DriveTokenPath(canonicalID driveid.CanonicalID) string {
	tokenCID, err := TokenAccountCanonicalID(canonicalID)
	if err != nil || tokenCID.IsZero() {
		return ""
	}

	return filepath.Join(DefaultDataDir(), tokenFilePrefix+tokenCID.DriveType()+"_"+tokenCID.AccountID()+tokenFileSuffix)
}

// TokenAccountCanonicalID is the account whose sign-in the drive uses
// (Catalog.OwnerOf). Only a shared drive needs the catalog read, for the type
// of its account; it is zero when the catalog does not have that account.
func TokenAccountCanonicalID(cid driveid.CanonicalID) (driveid.CanonicalID, error) {
	if !cid.IsShared() {
		return (*Catalog)(nil).OwnerOf(cid), nil
	}

	catalog, err := LoadCatalog()
	if err != nil {
		return driveid.CanonicalID{}, fmt.Errorf("loading catalog for the account of %s: %w", cid, err)
	}

	return catalog.OwnerOf(cid), nil
}
