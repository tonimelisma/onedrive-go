package cli

import (
	"cmp"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// accountView is one catalog account, as buildAccountViews projects it.
type accountView struct {
	// AccountCanonicalID names the account, and with it the one saved login
	// the account has.
	AccountCanonicalID    driveid.CanonicalID
	Email                 string
	DriveType             string
	DisplayName           string
	OrgName               string
	Configured            bool
	ConfiguredDriveIDs    []driveid.CanonicalID
	StateDBCount          int
	SavedLoginReason      authstate.Reason
	AuthRequirementReason authstate.Reason
	AuthHealth            authHealth
	// Degraded are the live sources that did not answer for the account.
	Degraded []string
}

// accountFinding is what one live discovery learned about one account: why
// its saved login failed, and the source that did not answer, each empty when
// there is none.
type accountFinding struct {
	SignIn   authstate.Reason
	Degraded string
}

// add records what a live discovery learned about the account. A sign-in the
// account already needed keeps its reason: only a proven sign-in ends it
// (authProofRecorder).
func (v *accountView) add(finding accountFinding) {
	if finding.SignIn != "" && v.AuthHealth.State != authStateRequired {
		v.AuthHealth = requiredAuthHealth(finding.SignIn)
	}
	if finding.Degraded != "" {
		v.Degraded = append(v.Degraded, finding.Degraded)
	}
}

// buildAccountViews projects config and catalog into one view per catalog
// account, with its saved login, sign-in requirement, configured drives and
// state databases. Two accounts at one address are two views. Views are ordered
// by address, then canonical ID. It fails when the data directory cannot be listed: the state-database counts and
// saved-login checks below would otherwise describe a directory nobody read
// as one with nothing in it.
func buildAccountViews(
	cfg *config.Config,
	stored *config.Catalog,
	logger *slog.Logger,
) ([]accountView, error) {
	if stored == nil {
		stored = config.DefaultCatalog()
	}
	byKey := populateStoredAccounts(stored)
	populateConfiguredAccountViews(byKey, cfg)

	views := make([]*accountView, 0, len(byKey))
	for _, view := range byKey {
		views = append(views, view)
	}
	slices.SortFunc(views, func(a, b *accountView) int {
		return cmp.Or(cmp.Compare(a.Email, b.Email), compareCanonicalID(a.AccountCanonicalID, b.AccountCanonicalID))
	})

	result := make([]accountView, 0, len(views))
	for _, view := range views {
		slices.SortFunc(view.ConfiguredDriveIDs, compareCanonicalID)
		statePaths, err := config.DiscoverAccountStateDBs(view.AccountCanonicalID, logger)
		if err != nil {
			return nil, fmt.Errorf("discover state databases for %s: %w", view.Email, err)
		}
		view.StateDBCount = len(statePaths)
		view.SavedLoginReason = inspectSavedLogin(view.AccountCanonicalID, logger)
		view.AuthHealth = evaluateAccountViewAuth(view.SavedLoginReason, view.AuthRequirementReason)

		result = append(result, *view)
	}

	return result, nil
}

// populateStoredAccounts makes one view per catalog account, keyed by
// its canonical ID, with the account's names, drive type, sign-in requirement
// and its own saved login.
func populateStoredAccounts(stored *config.Catalog) map[string]*accountView {
	byKey := make(map[string]*accountView, len(stored.Accounts))
	for _, key := range stored.SortedAccountKeys() {
		account := stored.Accounts[key]
		// The catalog's keys are its accounts' canonical IDs, checked as it
		// is read (config.Catalog).
		accountCID, hasID := account.ID()
		if !hasID {
			continue
		}

		byKey[accountCID.String()] = &accountView{
			AccountCanonicalID:    accountCID,
			Email:                 stored.AccountLabel(accountCID),
			DriveType:             cmp.Or(account.DriveType, accountCID.DriveType()),
			DisplayName:           account.DisplayName,
			OrgName:               account.OrgName,
			AuthRequirementReason: account.AuthRequirementReason,
		}
	}

	return byKey
}

// populateConfiguredAccountViews files each configured drive under the
// account its ID names. A drive of an account the catalog does not have is in
// no account's view.
func populateConfiguredAccountViews(byKey map[string]*accountView, cfg *config.Config) {
	if cfg == nil {
		return
	}
	for _, view := range byKey {
		for cid := range cfg.Drives {
			if cid.AccountID() == view.AccountCanonicalID.AccountID() {
				view.Configured = true
				view.ConfiguredDriveIDs = append(view.ConfiguredDriveIDs, cid)
			}
		}
	}
}

// accountViewAuthByDrive is each configured drive's account sign-in health,
// from the view of the account that owns the drive.
func accountViewAuthByDrive(views []accountView) map[driveid.CanonicalID]authHealth {
	result := make(map[driveid.CanonicalID]authHealth)
	for i := range views {
		for _, cid := range views[i].ConfiguredDriveIDs {
			result[cid] = views[i].AuthHealth
		}
	}

	return result
}

// accountViewAuthRequirements is the sign-in notice of each account that
// needs one, in the order of the views.
func accountViewAuthRequirements(views []accountView, include func(accountView) bool) []accountAuthRequirement {
	var result []accountAuthRequirement

	for i := range views {
		view := &views[i]
		if !include(*view) {
			continue
		}
		if view.AuthHealth.State != authStateRequired {
			continue
		}

		result = append(result, authRequirement(view))
	}

	return result
}

// accountViewDegradedNotices is a notice for each source that did not answer
// for each account, in the order of the views.
func accountViewDegradedNotices(views []accountView) []accountDegradedNotice {
	var result []accountDegradedNotice
	for i := range views {
		for _, reason := range views[i].Degraded {
			result = append(result, degradedNotice(&views[i], reason))
		}
	}

	return result
}

func everyAccount(accountView) bool { return true }

// searchableBusinessAccounts lists the signed-in work or school accounts
// SharePoint search can ask: the named account alone when account is not nil.
func searchableBusinessAccounts(views []accountView, account *accountTarget) []*accountView {
	var result []*accountView

	for i := range views {
		view := &views[i]
		if account != nil && !account.includesView(view) {
			continue
		}
		if view.DriveType != driveid.DriveTypeBusiness {
			continue
		}
		if view.AuthHealth.State == authStateRequired {
			continue
		}
		result = append(result, view)
	}

	return result
}

func compareCanonicalID(a, b driveid.CanonicalID) int {
	return cmp.Compare(a.String(), b.String())
}

func evaluateAccountViewAuth(savedLoginReason, authRequirementReason authstate.Reason) authHealth {
	if savedLoginReason != "" {
		return requiredAuthHealth(savedLoginReason)
	}
	if authRequirementReason != "" {
		return requiredAuthHealth(authRequirementReason)
	}
	return readyAuthHealth()
}

// accountTarget is the account an --account selector names.
type accountTarget struct {
	// Label is what a person knows the account by: its address, or its ID
	// when the catalog has no address for it.
	Label string
	// Account is zero for an address no account in the catalog has.
	Account driveid.CanonicalID
}

// resolveAccountSelector reads an --account selector: an address, or the ID
// of a personal or work or school account. An address that two catalog
// accounts share is refused, naming the IDs that tell them apart, so every
// command that takes --account names one account: logout deletes a saved
// login and drive sections, and guessing which account was meant could delete
// the other one's; status would otherwise mix the two. An ID need not be in
// the catalog: it still names what the account left on disk. action completes
// "name the account to ..." in the refusal.
func resolveAccountSelector(stored *config.Catalog, selector, action string) (accountTarget, error) {
	if strings.Contains(selector, ":") {
		cid, err := driveid.NewCanonicalID(selector)
		if err != nil || (!cid.IsPersonal() && !cid.IsBusiness()) {
			return accountTarget{}, fmt.Errorf(
				"--account %q is neither an address nor an account ID, such as personal:4x4liijxfons; "+
					"'onedrive-go drive list' shows the IDs", selector)
		}

		label := cid.String()
		if email := stored.AccountEmail(cid); email != "" {
			label = email
		}

		return accountTarget{Label: label, Account: cid}, nil
	}

	accounts := stored.AccountsWithEmail(selector)
	switch len(accounts) {
	case 0:
		return accountTarget{Label: selector}, nil
	case 1:
		return accountTarget{Label: stored.AccountEmail(accounts[0]), Account: accounts[0]}, nil
	default:
		names := make([]string, 0, len(accounts))
		for _, cid := range accounts {
			names = append(names, "--account "+cid.String())
		}

		return accountTarget{}, fmt.Errorf(
			"%s is the email of more than one account; name the account to %s:\n  %s",
			selector, action, strings.Join(names, "\n  "))
	}
}

// drives is the configured drives of the named account, the ones a logout
// removes, sorted.
func (t *accountTarget) drives(cfg *config.Config) []driveid.CanonicalID {
	var owned []driveid.CanonicalID
	for cid := range cfg.Drives {
		if t.includesDrive(cid) {
			owned = append(owned, cid)
		}
	}
	slices.SortFunc(owned, compareCanonicalID)

	return owned
}

// selectedAccount reads --account through resolveAccountSelector; selected
// is false when the flag is not given. action completes the refusal of a
// shared email.
func (cc *CLIContext) selectedAccount(stored *config.Catalog, action string) (target accountTarget, selected bool, err error) {
	if cc.Flags.Account == "" {
		return accountTarget{}, false, nil
	}

	target, err = resolveAccountSelector(stored, cc.Flags.Account, action)
	if err != nil {
		return accountTarget{}, false, err
	}

	return target, true, nil
}

// orNone is the target, or nil when nothing was selected.
func (t *accountTarget) orNone(selected bool) *accountTarget {
	if !selected {
		return nil
	}

	return t
}

// includesDrive reports whether the drive cid is one of the named account's.
func (t *accountTarget) includesDrive(cid driveid.CanonicalID) bool {
	return !t.Account.IsZero() && cid.AccountID() == t.Account.AccountID()
}

// includesView reports whether the account view is the named account's.
func (t *accountTarget) includesView(view *accountView) bool {
	return !t.Account.IsZero() && view.AccountCanonicalID.Equal(t.Account)
}
