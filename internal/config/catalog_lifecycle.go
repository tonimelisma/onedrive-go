package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// AccountLogin is what a sign-in learned about the account. Login hands it to
// AddDrive, which records it in the catalog in the same transaction that
// enrolls the account's primary drive. The CLI owns the Graph flow; config
// owns how these facts are represented in the catalog.
type AccountLogin struct {
	Email          string
	UserID         string
	DisplayName    string
	OrgName        string
	PrimaryDriveID driveid.ID
}

// IdentityCheckAnsweredInterval is how long after an identity check OneDrive
// answered (or a sign-in, which reads the same user) the next one is due. The
// address is a label: nothing is found by it, so learning of a new one up to
// this late breaks nothing.
const IdentityCheckAnsweredInterval = 24 * time.Hour

// IdentityCheckUnansweredInterval is how long after an identity check OneDrive
// did not answer the next one is due.
const IdentityCheckUnansweredInterval = 15 * time.Minute

// IdentityCheckDue reports whether the account's identity check is due at
// now: when the record holds no time, one that does not parse, a time not
// after now, or a time further ahead than IdentityCheckAnsweredInterval, which
// only a clock that went back leaves.
func (a *CatalogAccount) IdentityCheckDue(now time.Time) bool {
	if a.IdentityCheckDueAt == "" {
		return true
	}
	dueAt, err := time.Parse(time.RFC3339, a.IdentityCheckDueAt)
	if err != nil {
		return true
	}

	return !dueAt.After(now) || dueAt.Sub(now) > IdentityCheckAnsweredInterval
}

// recordIdentityCheck sets when the account's next identity check is due:
// IdentityCheckAnsweredInterval after now when OneDrive answered,
// IdentityCheckUnansweredInterval after now when it did not.
func (a *CatalogAccount) recordIdentityCheck(now time.Time, answered bool) {
	interval := IdentityCheckUnansweredInterval
	if answered {
		interval = IdentityCheckAnsweredInterval
	}
	a.IdentityCheckDueAt = now.Add(interval).UTC().Format(time.RFC3339)
}

// AccountIdentity is who OneDrive says a saved sign-in belongs to.
type AccountIdentity struct {
	UserID string
	Email  string
}

// IdentityCheck is what RecordAccountIdentityCheck found.
type IdentityCheck struct {
	// PreviousEmail is the address the account had, set only when the answer
	// brought another one.
	PreviousEmail string
	// OtherAccount means the answer named another user than the account's, so
	// its address was not taken.
	OtherAccount bool
}

// RecordAccountIdentityCheck records an identity check of the account in the
// catalog: when the next one is due, and the address OneDrive answered with.
// answer is nil for a check OneDrive did not answer. It is one catalog write,
// so checks of several accounts that end together keep each other's record. An
// account the catalog no longer holds is left alone.
func RecordAccountIdentityCheck(
	ctx context.Context,
	accountCID driveid.CanonicalID,
	now time.Time,
	answer *AccountIdentity,
) (IdentityCheck, error) {
	var check IdentityCheck
	err := UpdateCatalog(ctx, func(catalog *Catalog) error {
		account, found := catalog.AccountByCanonicalID(accountCID)
		if !found {
			return nil
		}
		account.recordIdentityCheck(now, answer != nil)
		if answer != nil {
			check = account.takeIdentity(accountCID, answer)
		}
		catalog.UpsertAccount(&account)

		return nil
	})
	if err != nil {
		return IdentityCheck{}, fmt.Errorf("record identity check of %s: %w", accountCID, err)
	}

	return check, nil
}

// takeIdentity gives the account the address of the answer when the answer is
// the account's own user.
func (a *CatalogAccount) takeIdentity(accountCID driveid.CanonicalID, answer *AccountIdentity) IdentityCheck {
	accountID, err := driveid.AccountID(accountCID.DriveType(), answer.UserID)
	if err != nil || accountID != accountCID.AccountID() {
		return IdentityCheck{OtherAccount: true}
	}
	if answer.Email == "" || answer.Email == a.Email {
		return IdentityCheck{}
	}

	check := IdentityCheck{PreviousEmail: a.Email}
	a.Email = answer.Email

	return check
}

// recordLogin upserts the account and its primary drive with what a sign-in
// learned. The account's record is written without an auth requirement: the
// sign-in it records works, so a requirement that stood ends in this same
// write.
func (c *Catalog) recordLogin(accountCID driveid.CanonicalID, login *AccountLogin, now time.Time) {
	cachedAt := now.UTC().Format(time.RFC3339)
	account := CatalogAccount{
		CanonicalID:           accountCID.String(),
		Email:                 login.Email,
		DriveType:             accountCID.DriveType(),
		UserID:                login.UserID,
		DisplayName:           login.DisplayName,
		OrgName:               login.OrgName,
		PrimaryDriveID:        login.PrimaryDriveID.String(),
		PrimaryDriveCanonical: accountCID.String(),
	}
	// The sign-in read the user, which is the identity check's answer.
	account.recordIdentityCheck(now, true)

	drive, _ := c.DriveByCanonicalID(accountCID)
	drive.CanonicalID = accountCID.String()
	drive.DriveType = accountCID.DriveType()
	drive.PrimaryForAccount = true
	drive.RemoteDriveID = login.PrimaryDriveID.String()
	drive.CachedAt = cachedAt

	c.UpsertAccount(&account)
	c.UpsertDrive(&drive)
}

// registerDrive upserts the record of a drive that is not an account's
// primary one through a sign-in, keeping what an earlier record knew.
func (c *Catalog) registerDrive(cid driveid.CanonicalID) {
	drive, _ := c.DriveByCanonicalID(cid)
	drive.CanonicalID = cid.String()
	drive.DriveType = cid.DriveType()

	c.UpsertDrive(&drive)
}

// ApplyPurgeLogout removes the catalog account, named by its canonical ID,
// and every drive record it owns. A zero account, or one the catalog does not
// hold, changes nothing.
func ApplyPurgeLogout(ctx context.Context, dataDir string, accountCID driveid.CanonicalID) error {
	if accountCID.IsZero() {
		return nil
	}

	return UpdateCatalogForDataDir(ctx, dataDir, func(catalog *Catalog) error {
		if _, found := catalog.AccountByCanonicalID(accountCID); !found {
			return nil
		}

		drives := catalog.DrivesForAccount(accountCID)
		for i := range drives {
			delete(catalog.Drives, drives[i].CanonicalID)
		}
		catalog.DeleteAccount(accountCID)
		return nil
	})
}

// PruneDriveAfterPurge removes non-primary retained drive records once local
// purge cleanup has completed, while preserving primary drives as durable
// inventory anchors.
func PruneDriveAfterPurge(ctx context.Context, dataDir string, cid driveid.CanonicalID) error {
	if cid.IsZero() {
		return nil
	}

	return UpdateCatalogForDataDir(ctx, dataDir, func(catalog *Catalog) error {
		drive, found := catalog.DriveByCanonicalID(cid)
		if !found {
			return nil
		}

		if drive.PrimaryForAccount || accountOwnsPrimaryDrive(catalog, catalog.OwnerOf(cid), cid) {
			return nil
		}

		catalog.DeleteDrive(cid)
		return nil
	})
}

// HasPersistedAccountAuthRequirement reports whether the catalog currently
// marks the account, named by its canonical ID (see MarkAccountAuthRequired),
// as requiring re-authentication.
func HasPersistedAccountAuthRequirement(catalog *Catalog, account driveid.CanonicalID) bool {
	record, found := catalog.AccountByCanonicalID(account)
	if !found {
		return false
	}

	return record.AuthRequirementReason != ""
}

func LoadHasPersistedAccountAuthRequirement(dataDir string, account driveid.CanonicalID) (bool, error) {
	catalog, err := LoadCatalogForDataDir(dataDir)
	if err != nil {
		return false, err
	}

	return HasPersistedAccountAuthRequirement(catalog, account), nil
}

// AuthenticatedAccounts returns the catalog's accounts that still have a
// token file, sorted.
func AuthenticatedAccounts(dataDir string) ([]driveid.CanonicalID, error) {
	catalog, err := LoadCatalogForDataDir(dataDir)
	if err != nil {
		return nil, err
	}

	var accounts []driveid.CanonicalID
	for _, key := range catalog.SortedAccountKeys() {
		account := catalog.Accounts[key]
		accountCID, hasID := account.ID()
		if !hasID {
			return nil, fmt.Errorf("catalog account %q holds no canonical ID", key)
		}

		tokenPath := DriveTokenPath(accountCID)
		if tokenPath == "" || !catalogTokenPathExists(tokenPath) {
			continue
		}
		accounts = append(accounts, accountCID)
	}

	return accounts, nil
}

func accountOwnsPrimaryDrive(catalog *Catalog, accountCID, driveCID driveid.CanonicalID) bool {
	if accountCID.IsZero() || driveCID.IsZero() {
		return false
	}

	account, found := catalog.AccountByCanonicalID(accountCID)
	if !found {
		return false
	}

	return account.PrimaryDriveCanonical == driveCID.String()
}

// catalogTokenPathExists reports whether a token file may be on disk: only a
// file that is certainly missing counts as absent, so an unreadable data
// directory never hides an account. It stats the file; the token is never
// read here.
func catalogTokenPathExists(path string) bool {
	if path == "" {
		return false
	}

	_, err := statManagedPath(path)
	return err == nil || !errors.Is(err, os.ErrNotExist)
}
