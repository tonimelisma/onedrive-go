package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/tokenfile"
)

// resolveLogoutAccountWithCatalog determines the account selector for logout
// from the offline account view: --account when given, after
// resolveAccountSelector accepts it; otherwise plain logout auto-selects only
// when exactly one known account still has a usable saved login, and
// purge-only cleanup may auto-select a single known account even when its
// saved login is already gone. The selector is the account's address, or its
// ID when a second account shares that address.
func resolveLogoutAccountWithCatalog(
	cfg *config.Config,
	stored *config.Catalog,
	accountFlag string,
	purge bool,
	logger *slog.Logger,
) (string, error) {
	if accountFlag != "" {
		if _, err := resolveAccountSelector(stored, accountFlag, "log out"); err != nil {
			return "", err
		}

		return accountFlag, nil
	}

	views, err := buildAccountViews(cfg, stored, logger)
	if err != nil {
		return "", err
	}
	if len(views) == 0 {
		return "", errors.New("no accounts configured — nothing to log out")
	}

	selectable := logoutSelectableAccountViews(views)
	if len(selectable) == 1 {
		return accountViewSelector(views, &selectable[0]), nil
	}

	if len(selectable) > 1 {
		return "", fmt.Errorf(
			"multiple accounts with saved logins — specify with --account:\n  %s",
			joinAccountViewSelectors(views, selectable),
		)
	}

	if purge && len(views) == 1 {
		return accountViewSelector(views, &views[0]), nil
	}

	return "", fmt.Errorf(
		"no accounts with saved logins are available for plain logout.\n"+
			"Retained data remains for:\n  %s\n"+
			"Run 'onedrive-go logout --purge --account <address or account ID>' to remove retained state",
		joinAccountViewSelectors(views, views),
	)
}

// accountViewSelector is what --account takes to name the view's account:
// its address, or its ID when another of the views has the same address.
func accountViewSelector(views []accountView, view *accountView) string {
	for i := range views {
		if strings.EqualFold(views[i].Email, view.Email) && !views[i].AccountCanonicalID.Equal(view.AccountCanonicalID) {
			return view.AccountCanonicalID.String()
		}
	}

	return view.Email
}

// joinAccountViewSelectors lists the accounts' selectors, one per indented
// line.
func joinAccountViewSelectors(views, entries []accountView) string {
	selectors := make([]string, 0, len(entries))
	for i := range entries {
		selectors = append(selectors, accountViewSelector(views, &entries[i]))
	}

	return strings.Join(selectors, "\n  ")
}

// logoutJSONOutput is `logout --json`: the account signed out, the drives
// removed from the config with it, and whether --purge also deleted their
// state. token_removed is false when the account had no saved login.
type logoutJSONOutput struct {
	Account      string   `json:"account"`
	TokenRemoved bool     `json:"token_removed"`
	Purged       bool     `json:"purged"`
	Drives       []string `json:"drives"`
}

func (out logoutJSONOutput) withEmptyLists() logoutJSONOutput {
	out.Drives = emptyIfNil(out.Drives)

	return out
}

// executeLogout performs the actual logout: finds affected drives, deletes
// the token, removes their config sections, tells a running watch, and with
// purge then deletes their state databases. The human confirmation goes to
// the result writer; the returned result is what --json prints.
func executeLogout(
	ctx context.Context,
	cc *CLIContext,
	cfg *config.Config,
	stored *config.Catalog,
	account string,
	purge bool,
) (logoutJSONOutput, error) {
	w := cc.resultWriter()
	logger := cc.Logger
	target, err := resolveAccountSelector(stored, account, "log out")
	if err != nil {
		return logoutJSONOutput{Account: account, Purged: purge}, err
	}
	result := logoutJSONOutput{Account: target.Label, Purged: purge}
	if target.Account.IsZero() {
		return result, fmt.Errorf("no account %s is known here; 'onedrive-go status' lists the accounts", target.Label)
	}
	affected := target.drives(cfg)
	for _, cid := range affected {
		result.Drives = append(result.Drives, cid.String())
	}

	result.TokenRemoved, err = removeLogoutToken(ctx, w, &target, purge, logger)
	if err != nil {
		return result, err
	}

	// Each drive's folder as its engine locked it, read before the config
	// forgets it, for the listing below and the purge's lock.
	syncDirs := make(map[driveid.CanonicalID]string, len(affected))
	for _, cid := range affected {
		syncDirs[cid] = driveSyncDir(cfg, cid, logger)
	}

	if err := printAffectedDrives(w, affected, syncDirs); err != nil {
		return result, err
	}

	removedDrives, configErr := removeAccountDriveConfigs(ctx, cc.CfgPath, affected, logger)
	if len(removedDrives) > 0 || result.TokenRemoved {
		// The reload retires the drives' runners, which closes their stores
		// before a purge deletes them, and drops the running watch's token
		// sources, so none of them refreshes the removed sign-in.
		notifyDaemonIfRunning(ctx, cc)
	}

	if purge {
		return result, executePurgeLogout(ctx, w, &target, affected, removedDrives, syncDirs, configErr, logger)
	}
	if configErr != nil {
		return result, fmt.Errorf("removing drive configs: %w", configErr)
	}

	return result, executePlainLogout(ctx, w, target.Account, logger)
}

// logoutPurgeCommand is the command that finishes a purge logout whose
// state databases were kept: the account's ID, which their names hold, finds
// them once the catalog has forgotten the account (purgeOrphanedFiles).
func logoutPurgeCommand(account driveid.CanonicalID) string {
	return "onedrive-go logout --purge --account " + account.String()
}

// tokenAlreadyRemovedFormat is what logout says of an account without a saved
// login.
const tokenAlreadyRemovedFormat = "Token already removed for %s.\n"

// removeLogoutToken deletes the account's saved login and reports whether
// there was one.
func removeLogoutToken(
	ctx context.Context,
	w io.Writer,
	target *accountTarget,
	purge bool,
	logger *slog.Logger,
) (bool, error) {
	tokenPath := config.DriveTokenPath(target.Account)
	if tokenPath == "" {
		return false, fmt.Errorf("cannot determine token path for account %s", target.Account)
	}

	removed, err := graph.Logout(ctx, tokenPath, logger)
	if err != nil {
		return false, err //nolint:wrapcheck // Logout names the step.
	}
	if purge {
		if err := tokenfile.RemoveLock(tokenPath); err != nil {
			return false, fmt.Errorf("remove token lock file: %w", err)
		}
	}
	if !removed {
		return false, writef(w, tokenAlreadyRemovedFormat, target.Label)
	}

	return true, writef(w, "Token removed for %s.\n", target.Label)
}

// executePurgeLogout deletes the state databases of a logged-out account:
// those of the configured drives whose section is gone (removedDrives; a
// drive whose section could not be removed keeps its state, configErr says
// why) and any the account left behind earlier, then removes the account
// from the catalog. Every step runs whatever an earlier one returned, and
// the command fails with all of them: a store an engine still has open is
// kept, and its error names the logout that finishes the purge.
func executePurgeLogout(
	ctx context.Context,
	w io.Writer,
	target *accountTarget,
	affected []driveid.CanonicalID,
	removedDrives []driveid.CanonicalID,
	syncDirs map[driveid.CanonicalID]string,
	configErr error,
	logger *slog.Logger,
) error {
	var errs []error
	if configErr != nil {
		errs = append(errs, fmt.Errorf("removing drive configs: %w", configErr))
	}
	rerun := logoutPurgeCommand(target.Account)
	if err := deleteAccountDriveStates(ctx, w, removedDrives, syncDirs, rerun, logger); err != nil {
		errs = append(errs, fmt.Errorf("purging account drives: %w", err))
	}
	handled := make(map[string]bool, len(affected))
	for _, cid := range affected {
		handled[config.DriveStatePath(cid)] = true
	}
	if err := purgeOrphanedFiles(ctx, w, target.Account, handled, logger); err != nil {
		errs = append(errs, fmt.Errorf("purging orphaned files: %w", err))
	}
	if err := config.ApplyPurgeLogout(ctx, config.DefaultDataDir(), target.Account); err != nil {
		errs = append(errs, fmt.Errorf("updating catalog after purge logout: %w", err))
	} else {
		logger.Info("removed account from the catalog", slog.String("account", target.Account.String()))
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}

	return writeln(w, "Sync directories untouched — your files remain on disk.")
}

// executePlainLogout finishes a logout without --purge, after the drives'
// config sections were removed: their state databases are kept.
func executePlainLogout(ctx context.Context, w io.Writer, account driveid.CanonicalID, logger *slog.Logger) error {
	if err := writeln(w, "\nState databases kept. Run 'onedrive-go login' to re-authenticate."); err != nil {
		return err
	}

	// Clearing the persisted auth requirement has one owner, so logout goes
	// through the same path as every other clear and is logged with its source.
	if err := clearAccountAuthRequirement(ctx, account, config.AuthClearSourceLogout, logger); err != nil {
		return fmt.Errorf("updating catalog after logout: %w", err)
	}

	return writeln(w, "Sync directories untouched — your files remain on disk.")
}

// purgeOrphanedFiles removes the state databases of the account that
// handled does not name (the configured drives' were purged already). Account
// and cached profile metadata live in the managed catalog, so purge cleanup
// only needs to clear retained per-drive state. Idempotent: a store that is
// not there is nothing to do. This handles cleanup after a prior non-purge
// logout, where config sections and tokens were removed but state DBs
// remained, and finishes a purge that kept a store an engine had open. Each
// store goes with its whole family under its store lock (deleteStateDB);
// their folders are no longer known.
func purgeOrphanedFiles(
	ctx context.Context,
	w io.Writer,
	account driveid.CanonicalID,
	handled map[string]bool,
	logger *slog.Logger,
) error {
	paths, err := config.DiscoverAccountStateDBs(account, logger)
	if err != nil {
		return fmt.Errorf("finding state databases to purge: %w", err)
	}

	var errs []error
	rerun := logoutPurgeCommand(account)
	for _, path := range paths {
		if handled[path] {
			continue
		}
		removed, deleteErr := deleteStateDB(ctx, path, "", rerun, logger)
		if deleteErr != nil {
			errs = append(errs, fmt.Errorf("%s: %w", filepath.Base(path), deleteErr))
			continue
		}
		if removed {
			if writeErr := writef(w, "Purged orphaned state DB: %s\n", filepath.Base(path)); writeErr != nil {
				errs = append(errs, writeErr)
			}
		}
	}

	return errors.Join(errs...)
}

// printAffectedDrives lists drives that can no longer sync after logout, each
// with the folder it synced, also when its section left sync_dir to the
// default.
func printAffectedDrives(w io.Writer, affected []driveid.CanonicalID, syncDirs map[driveid.CanonicalID]string) error {
	if len(affected) == 0 {
		return nil
	}

	if err := writeln(w, "Affected drives (can no longer sync):"); err != nil {
		return err
	}

	for _, id := range affected {
		if err := writef(w, "  %s (%s)\n", id.String(), syncDirs[id]); err != nil {
			return err
		}
	}

	return nil
}
