package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// identityCheckBudget bounds a check of who an account is: one account's, or
// the several a command checks at the same time (R-6.8.31). The check only
// refreshes a label, so a OneDrive slower than this costs the refresh, never
// the command.
const identityCheckBudget = 5 * time.Second

// errIdentityCheckBudgetSpent is the cause a check's context ends with when
// identityCheckBudget runs out.
var errIdentityCheckBudgetSpent = errors.New("account identity check budget spent")

// errIdentityCheckPanicked is the failure of an account's check that a panic
// cut short; the log line names the bug.
var errIdentityCheckPanicked = errors.New("an internal error stopped the account identity check")

// identityCheckBudgetContext is ctx under identityCheckBudget, or the test's
// stand-in for it.
func identityCheckBudgetContext(ctx context.Context, cc *CLIContext) (context.Context, context.CancelFunc) {
	return budgetContext(ctx, cc.seams.identityCheckBudgetContext, identityCheckBudget, errIdentityCheckBudgetSpent)
}

// probeAccountIdentity asks OneDrive who the account is, when that check is
// due, and records the address it answers with. The check refreshes a label
// and is never a precondition of the command (R-6.8.31):
//   - It is asked only when due (config.CatalogAccount.IdentityCheckDue);
//     otherwise it returns at once without a request.
//   - It waits on OneDrive for at most identityCheckBudget, retries included.
//   - A failure other than a sign-in failure is logged at Debug and returns
//     no address, and the command goes on with the stored one.
//
// It returns the account's address when the answer changed it, "" otherwise.
// The errors it returns are: the catalog cannot be read; and a sign-in failure
// (isSignInRequired), from loading the saved login or from the request,
// which the drive requests would meet the same way. An answer records the
// next check 24 hours on, and a failed one 15 minutes on; a check the
// command's own end cut short and a sign-in failure record nothing, so the
// next command asks again. A catalog write that fails is logged at Debug and
// fails nothing; the next command then asks again too.
func (cc *CLIContext) probeAccountIdentity(
	ctx context.Context,
	accountCID driveid.CanonicalID,
	scope string,
) (newEmail string, err error) {
	askCtx, cancel := identityCheckBudgetContext(ctx, cc)
	defer cancel()

	user, answered, err := cc.askAccountIdentityIfDue(ctx, askCtx, cc.runtime(), accountCID, scope)
	if err != nil || !answered {
		return "", err
	}

	return cc.recordAccountIdentity(ctx, accountCID, user), nil
}

// probeAccountIdentities is probeAccountIdentity for several accounts: it
// asks them at the same time under one identityCheckBudget, then records
// their answers in order. Each account's error is at its index.
func (cc *CLIContext) probeAccountIdentities(
	ctx context.Context,
	accountCIDs []driveid.CanonicalID,
	scope string,
) []error {
	users := make([]*graph.User, len(accountCIDs))
	answered := make([]bool, len(accountCIDs))
	errs := make([]error, len(accountCIDs))

	// The runtime is built here, on the command goroutine: the checks below
	// run on goroutines of their own and receive it (CLIContext.runtime).
	runtime := cc.runtime()
	askCtx, cancel := identityCheckBudgetContext(ctx, cc)
	runBounded(askCtx, cc.Logger, len(accountCIDs),
		func(i int) string { return "while checking the identity of " + accountCIDs[i].String() },
		func(i int) {
			users[i], answered[i], errs[i] = cc.askAccountIdentityIfDue(ctx, askCtx, runtime, accountCIDs[i], scope)
		},
		func(i int) { errs[i] = errIdentityCheckPanicked },
	)
	cancel()

	for i := range accountCIDs {
		if errs[i] == nil && answered[i] {
			cc.recordAccountIdentity(ctx, accountCIDs[i], users[i])
		}
	}

	return errs
}

// askAccountIdentityIfDue asks OneDrive for the account's user when its
// check is due, waiting for at most askCtx; ctx is the command's own, and
// runtime the command's session runtime.
// answered is false when the check was not due, the catalog holds no user
// for the account, or the request failed for a reason other than sign-in;
// it records a failed request's next check itself.
func (cc *CLIContext) askAccountIdentityIfDue(
	ctx context.Context,
	askCtx context.Context,
	runtime *driveops.SessionRuntime,
	accountCID driveid.CanonicalID,
	scope string,
) (user *graph.User, answered bool, err error) {
	catalog, err := config.LoadCatalog()
	if err != nil {
		return nil, false, fmt.Errorf("load catalog for account identity check: %w", err)
	}
	account, found := catalog.AccountByCanonicalID(accountCID)
	if !found || account.UserID == "" || !account.IdentityCheckDue(cc.now()) {
		cc.Logger.Debug("account identity check not due", "account", accountCID.String(), "scope", scope,
			"in_catalog", found, "due_at", account.IdentityCheckDueAt)

		return nil, false, nil
	}

	user, err = cc.askAccountIdentity(askCtx, runtime, accountCID, scope)
	switch {
	case err == nil:
		cc.Logger.Debug("account identity check answered", "account", accountCID.String(), "scope", scope,
			"email_changed", user.Email != account.Email)

		return user, true, nil
	case isSignInRequired(err):
		return nil, false, err
	case ctx.Err() != nil:
		cc.Logger.Debug("account identity check stopped with the command",
			"account", accountCID.String(), "error", err)
		return nil, false, nil //nolint:nilerr // the command's own stop is not the check's failure
	default:
		cc.Logger.Debug("account identity check failed; keeping the stored identity",
			"account", accountCID.String(), "error", err, "cause", context.Cause(askCtx))
		cc.recordAccountIdentity(ctx, accountCID, nil)
		return nil, false, nil
	}
}

// askAccountIdentity is the request: the account's user, from its saved
// login in runtime, under askCtx.
func (cc *CLIContext) askAccountIdentity(
	askCtx context.Context,
	runtime *driveops.SessionRuntime,
	accountCID driveid.CanonicalID,
	scope string,
) (*graph.User, error) {
	tokenPath := config.DriveTokenPath(accountCID)
	if tokenPath == "" {
		return nil, fmt.Errorf("cannot determine token path for account %q", accountCID)
	}

	client, err := runtime.BootstrapClient(tokenPath)
	if err != nil {
		return nil, fmt.Errorf("load sign-in for %s: %w", accountCID, err)
	}

	attachAccountAuthProof(client, newAuthProofRecorder(cc.Logger), accountCID, scope)

	user, err := client.Me(askCtx)
	if err != nil {
		return nil, fmt.Errorf("fetch authenticated user for %s: %w", accountCID, err)
	}

	return user, nil
}

// recordAccountIdentity records the identity check of the account: when the
// next one is due, and, when user, OneDrive's answer, is not nil, the address
// it gave, which it returns when it is a new one. The user is told, and so is a
// running watch, whose engines read the permissions of shared folders by the
// address. A write that fails is logged and fails nothing: the next command
// asks again.
func (cc *CLIContext) recordAccountIdentity(
	ctx context.Context,
	accountCID driveid.CanonicalID,
	user *graph.User,
) (newEmail string) {
	var answer *config.AccountIdentity
	if user != nil {
		answer = &config.AccountIdentity{UserID: user.ID, Email: user.Email}
	}

	check, err := config.RecordAccountIdentityCheck(ctx, accountCID, cc.now(), answer)
	if err != nil {
		cc.Logger.Debug("could not record the account identity check",
			"account", accountCID.String(), "error", err)

		return ""
	}
	if check.OtherAccount {
		cc.Logger.Warn("the saved sign-in answered as another account; keeping the recorded address",
			"account", accountCID.String())
	}
	if check.PreviousEmail == "" {
		return ""
	}

	cc.Logger.Info("account address changed", "account", accountCID.String())
	cc.Statusf("Account email changed from %s to %s.\n", check.PreviousEmail, user.Email)
	if !cc.isWatchCommand {
		notifyDaemonIfRunning(ctx, cc)
	}

	return user.Email
}

// now is the command's clock.
func (cc *CLIContext) now() time.Time {
	if cc.seams.now != nil {
		return cc.seams.now()
	}

	return time.Now()
}

func accountIDsFromResolvedDrives(
	drives []*config.ResolvedDrive,
) ([]driveid.CanonicalID, error) {
	seen := make(map[string]struct{})
	var accounts []driveid.CanonicalID

	for _, rd := range drives {
		accountCID, err := config.TokenAccountCanonicalID(rd.CanonicalID)
		if err != nil {
			return nil, fmt.Errorf("resolve account for %s: %w", rd.CanonicalID, err)
		}
		if accountCID.IsZero() {
			continue
		}

		if _, exists := seen[accountCID.String()]; exists {
			continue
		}

		seen[accountCID.String()] = struct{}{}
		accounts = append(accounts, accountCID)
	}

	return accounts, nil
}
