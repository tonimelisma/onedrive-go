package cli

import (
	"context"
	"fmt"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// accountViewSnapshot is the shared validated account/auth snapshot used by
// status and drive-management commands. Keeping config loading, warning
// handling, and account-view construction in one place prevents each command
// family from rebuilding its own auth/account semantics.
type accountViewSnapshot struct {
	Config   *config.Config
	Stored   *config.Catalog
	Accounts []accountView
}

type driveListSnapshot struct {
	Configured            []driveListEntry
	Available             []driveListEntry
	AccountsRequiringAuth []accountAuthRequirement
	AccountsDegraded      []accountDegradedNotice
	SharePointGaps        sharePointGaps
}

func loadAccountViewSnapshot(cc *CLIContext) (accountViewSnapshot, error) {
	logger := cc.Logger

	validated, warnings, err := config.LoadValidatedState(cc.CfgPath, logger)
	if err != nil {
		return accountViewSnapshot{}, fmt.Errorf("loading config and catalog: %w", err)
	}

	config.LogWarnings(cc.CfgPath, warnings, logger)

	accounts, err := buildAccountViews(validated.Config, validated.Catalog, logger)
	if err != nil {
		return accountViewSnapshot{}, fmt.Errorf("loading accounts: %w", err)
	}

	for i := range accounts {
		logger.Debug("account state read",
			"account", accounts[i].Email,
			"drive_type", accounts[i].DriveType,
			"saved_login_reason", string(accounts[i].SavedLoginReason),
			"auth_state", authStateOf(accounts[i].SignIn),
			"configured_drives", len(accounts[i].ConfiguredDriveIDs),
			"state_dbs", accounts[i].StateDBCount,
		)
	}

	return accountViewSnapshot{
		Config:   validated.Config,
		Stored:   validated.Catalog,
		Accounts: accounts,
	}, nil
}

// loadAccountViewSnapshotWithBestEffortIdentityRefresh refreshes token-backed
// account identity, for every account at the same time and under one budget
// (probeAccountIdentities), before building the offline account view. The
// snapshot owns this best-effort freshness step so command handlers and
// downstream discovery helpers do not duplicate `/me` probe logic.
func loadAccountViewSnapshotWithBestEffortIdentityRefresh(
	ctx context.Context,
	cc *CLIContext,
) (accountViewSnapshot, error) {
	logger := cc.Logger

	// Config warnings are reported by the loadAccountViewSnapshot call below;
	// reporting them here too would print every warning twice.
	validated, _, err := config.LoadValidatedState(cc.CfgPath, logger)
	if err != nil {
		return accountViewSnapshot{}, fmt.Errorf("loading config and catalog: %w", err)
	}

	var tokenCIDs []driveid.CanonicalID
	for _, key := range validated.Catalog.SortedAccountKeys() {
		account := validated.Catalog.Accounts[key]
		if tokenCID, hasID := account.ID(); hasID {
			tokenCIDs = append(tokenCIDs, tokenCID)
		}
	}
	errs := cc.probeAccountIdentities(ctx, tokenCIDs, "account-view")
	for i, err := range errs {
		if err != nil {
			logger.Debug("account identity check failed during account view refresh",
				"account", tokenCIDs[i].String(),
				"error", err,
			)
		}
	}

	return loadAccountViewSnapshot(cc)
}

func statusAccounts(ctx context.Context, cc *CLIContext, snapshot accountViewSnapshot) []statusAccount {
	return buildStatusAccountsFromViews(ctx, snapshot.Config, snapshot.Stored,
		loadShortcutRootStatusSnapshots(snapshot.Config, cc.Logger), snapshot.Accounts, &liveSyncStateQuerier{
			logger:  cc.Logger,
			verbose: cc.Flags.Verbose,
		})
}

func loadDriveListSnapshot(
	ctx context.Context,
	cc *CLIContext,
	showAll bool,
) (driveListSnapshot, error) {
	viewSnapshot, err := loadAccountViewSnapshotWithBestEffortIdentityRefresh(ctx, cc)
	if err != nil {
		return driveListSnapshot{}, err
	}

	logger := cc.Logger
	configured := buildConfiguredDriveEntries(ctx, viewSnapshot.Config, viewSnapshot.Stored, &liveSyncStateQuerier{
		logger: logger,
	}, logger)
	configuredAuth := accountViewAuthByDrive(viewSnapshot.Accounts)
	annotateConfiguredDriveAuth(configured, configuredAuth)

	siteLimit := sharePointSiteLimit
	if showAll {
		siteLimit = sharePointSiteUnlimited
	}

	// The drive discovery and the shared search run side by side. Each
	// guards its own accounts' panics; a panic outside them is the whole
	// discovery's failure, reported for every account as a failed one is.
	// The runtime is built here, on the command goroutine, and handed to the
	// discoveries, which run on goroutines of their own (CLIContext.runtime).
	runtime := cc.runtime()
	recorder := newAuthProofRecorder(logger)
	var (
		available     []driveListEntry
		gaps          sharePointGaps
		sharedTargets []sharedDiscoveryTarget
	)
	// A stop can end the discoveries before they start, and leaves nothing
	// found.
	accounts := len(viewSnapshot.Accounts)
	driveFindings := make([]accountFinding, accounts)
	sharedFindings := make([]accountFinding, accounts)
	discoveries := []func(){
		func() {
			available, driveFindings, gaps = discoverAvailableDrives(
				ctx,
				viewSnapshot.Config,
				viewSnapshot.Accounts,
				siteLimit,
				logger,
				recorder,
				runtime,
			)
		},
		func() {
			sharedTargets, sharedFindings = discoverSharedTargets(ctx, cc, runtime, viewSnapshot.Accounts)
		},
	}
	discoveryFailed := []func(){
		func() {
			driveFindings = slices.Repeat([]accountFinding{{Degraded: driveCatalogUnavailableReason}}, accounts)
		},
		func() {
			sharedFindings = slices.Repeat([]accountFinding{{Degraded: sharedDiscoveryUnavailableReason}}, accounts)
		},
	}
	runBounded(ctx, logger, len(discoveries),
		func(int) string { return "while discovering drives" },
		func(i int) { discoveries[i]() },
		func(i int) { discoveryFailed[i]() },
	)
	shared := projectSharedFolders(viewSnapshot.Config, viewSnapshot.Stored, sharedTargets)
	available = append(available, sharedFoldersToEntries(shared)...)
	slices.SortFunc(available, func(a, b driveListEntry) int {
		return compareCanonicalID(a.CanonicalID, b.CanonicalID)
	})
	if err := annotateStateDB(available); err != nil {
		return driveListSnapshot{}, err
	}

	for i := range viewSnapshot.Accounts {
		viewSnapshot.Accounts[i].add(driveFindings[i])
		viewSnapshot.Accounts[i].add(sharedFindings[i])
	}
	authRequired := accountViewAuthRequirements(viewSnapshot.Accounts, everyAccount)
	degraded := accountViewDegradedNotices(viewSnapshot.Accounts)

	logger.Debug("drive list assembled",
		"configured", len(configured),
		"available", len(available),
		"accounts_requiring_auth", len(authRequired),
		"accounts_degraded", len(degraded),
		"sites_unlisted", len(gaps.UnlistedSites),
		"site_searches_failed", len(gaps.FailedSiteSearches),
		"site_limit", siteLimit,
	)

	return driveListSnapshot{
		Configured:            configured,
		Available:             available,
		AccountsRequiringAuth: authRequired,
		AccountsDegraded:      degraded,
		SharePointGaps:        gaps,
	}, nil
}
