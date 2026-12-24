package config

import (
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// OwnerOf is the account the drive cid is reached through, whose sign-in it
// uses. The drive's ID holds the account's ID, and the account is named by
// its primary drive: a personal or work drive is its own account's, a
// SharePoint library its work or school account's, and a shared folder the
// one of either type the catalog has. It is zero for a shared folder of an
// account the catalog does not have.
func (c *Catalog) OwnerOf(cid driveid.CanonicalID) driveid.CanonicalID {
	switch {
	case cid.IsPersonal(), cid.IsBusiness():
		return cid
	case cid.IsSharePoint():
		return accountNamed(driveid.DriveTypeBusiness, cid.AccountID())
	case cid.IsShared():
		for _, driveType := range []string{driveid.DriveTypePersonal, driveid.DriveTypeBusiness} {
			account := accountNamed(driveType, cid.AccountID())
			if _, found := c.AccountByCanonicalID(account); found {
				return account
			}
		}
	}

	return driveid.CanonicalID{}
}

// accountNamed is the account with the ID accountID whose primary drive has
// driveType. accountID comes from a parsed drive ID, so it always builds one.
func accountNamed(driveType, accountID string) driveid.CanonicalID {
	account, err := driveid.Construct(driveType, accountID)
	if err != nil {
		return driveid.CanonicalID{}
	}

	return account
}

// AccountEmail is the address of the account the drive cid is reached
// through, "" when the catalog has no such account.
func (c *Catalog) AccountEmail(cid driveid.CanonicalID) string {
	account, _ := c.AccountByCanonicalID(c.OwnerOf(cid))

	return account.Email
}

// AccountLabel names the account of the drive cid to a person: its address,
// or its ID when the catalog has no address for it.
func (c *Catalog) AccountLabel(cid driveid.CanonicalID) string {
	if email := c.AccountEmail(cid); email != "" {
		return email
	}

	return cid.AccountID()
}

// AccountsWithEmail lists the accounts at an address, in any case, sorted.
// Two accounts can have one address, so an address alone may name neither.
func (c *Catalog) AccountsWithEmail(email string) []driveid.CanonicalID {
	if c == nil || email == "" {
		return nil
	}

	var accounts []driveid.CanonicalID
	for _, key := range c.SortedAccountKeys() {
		account := c.Accounts[key]
		if cid, hasID := account.ID(); hasID && strings.EqualFold(account.Email, email) {
			accounts = append(accounts, cid)
		}
	}

	return accounts
}
