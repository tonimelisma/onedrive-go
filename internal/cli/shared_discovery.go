package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
)

// sharedDiscoveryTarget is one item shared with an account.
type sharedDiscoveryTarget struct {
	ID            driveid.CanonicalID
	IsFolder      bool
	Name          string
	Account       driveid.CanonicalID
	AccountEmail  string
	SharedByName  string
	SharedByEmail string
	ModifiedAt    string
	Size          int64
}

// ownerIdentityStatus says whether OneDrive told who shares the item.
func (t *sharedDiscoveryTarget) ownerIdentityStatus() sharedOwnerIdentityStatus {
	if t.SharedByName != "" || t.SharedByEmail != "" {
		return sharedOwnerIdentityStatusAvailable
	}

	return sharedOwnerIdentityStatusUnavailableRetryable
}

type sharedOwnerIdentityStatus string

const (
	sharedOwnerIdentityStatusAvailable            sharedOwnerIdentityStatus = "available"
	sharedOwnerIdentityStatusUnavailableRetryable sharedOwnerIdentityStatus = "unavailable_retryable"
	sharedOwnerUnavailableRetryLaterText                                    = "owner unavailable from Microsoft Graph; try again later"
)

// sharedDiscoveryResult is a shared search as a command prints it.
type sharedDiscoveryResult struct {
	Targets               []sharedDiscoveryTarget
	AccountsRequiringAuth []accountAuthRequirement
	AccountsDegraded      []accountDegradedNotice
}

// discoverSharedTargets finds the items shared with each account, each item
// once per account, and what the search learned about the accounts, at their
// index.
func discoverSharedTargets(
	ctx context.Context,
	cc *CLIContext,
	runtime *driveops.SessionRuntime,
	accounts []accountView,
) ([]sharedDiscoveryTarget, []accountFinding) {
	// Each account is searched at the same time (runBounded), and its worker
	// writes at the account's index alone.
	perAccount := make([][]sharedDiscoveryTarget, len(accounts))
	findings := make([]accountFinding, len(accounts))
	runBounded(ctx, cc.Logger, len(accounts),
		func(i int) string { return "while searching the items shared with " + accounts[i].Email },
		func(i int) {
			if accounts[i].AuthHealth.State != authStateRequired {
				perAccount[i], findings[i] = discoverSharedTargetsForAccount(ctx, cc, runtime, &accounts[i])
			}
		},
		// A panic is this account's failed search, reported the way a
		// failed search is, while the other accounts are searched.
		func(i int) { findings[i] = accountFinding{Degraded: sharedDiscoveryUnavailableReason} },
	)

	var targets []sharedDiscoveryTarget
	seen := make(map[driveid.CanonicalID]struct{})
	for _, accountTargets := range perAccount {
		for j := range accountTargets {
			if _, ok := seen[accountTargets[j].ID]; ok {
				continue
			}

			seen[accountTargets[j].ID] = struct{}{}
			targets = append(targets, accountTargets[j])
		}
	}

	slices.SortFunc(targets, func(a, b sharedDiscoveryTarget) int {
		if a.IsFolder != b.IsFolder {
			if a.IsFolder {
				return 1
			}
			return -1
		}
		if a.SharedByEmail != b.SharedByEmail {
			return strings.Compare(a.SharedByEmail, b.SharedByEmail)
		}
		if a.Name != b.Name {
			return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
		}
		return strings.Compare(a.ID.String(), b.ID.String())
	})

	cc.Logger.Debug("shared discovery finished", "accounts", len(accounts), "items", len(targets))

	return targets, findings
}

// discoverSelectedSharedTargets finds the items shared with the accounts, or
// with the one --account names; purpose words the refusal of a name that fits
// several. A stop is not an account that did not answer: the search ends with
// it, as every command does.
func discoverSelectedSharedTargets(ctx context.Context, cc *CLIContext, purpose string) (sharedDiscoveryResult, error) {
	snapshot, err := loadAccountViewSnapshotWithBestEffortIdentityRefresh(ctx, cc)
	if err != nil {
		return sharedDiscoveryResult{}, err
	}
	account, err := cc.selectedAccount(snapshot.Stored, purpose)
	if err != nil {
		return sharedDiscoveryResult{}, err
	}
	accounts := filterAccountViews(snapshot.Accounts, account)
	targets, findings := discoverSharedTargets(ctx, cc, cc.runtime(), accounts)
	if err := ctx.Err(); err != nil {
		return sharedDiscoveryResult{}, fmt.Errorf("searching shared items: %w", err)
	}

	for i := range accounts {
		accounts[i].add(findings[i])
	}

	return sharedDiscoveryResult{
		Targets:               targets,
		AccountsRequiringAuth: accountViewAuthRequirements(accounts, everyAccount),
		AccountsDegraded:      accountViewDegradedNotices(accounts),
	}, nil
}

func discoverSharedTargetsForAccount(
	ctx context.Context,
	cc *CLIContext,
	runtime *driveops.SessionRuntime,
	entry *accountView,
) ([]sharedDiscoveryTarget, accountFinding) {
	logger := cc.Logger
	account := entry.AccountCanonicalID
	unknown := accountFinding{Degraded: sharedDiscoveryUnavailableReason}

	tokenPath := config.DriveTokenPath(account)
	if tokenPath == "" {
		logger.Debug("shared discovery missing token path", "account", account.String())
		return nil, unknown
	}

	client, err := runtime.BootstrapClient(tokenPath)
	if err != nil {
		logger.Debug("shared discovery token load failed", "account", account.String(), "error", err)
		return nil, accountFinding{SignIn: signInFailureReason(err)}
	}
	attachAccountAuthProof(client, newAuthProofRecorder(logger), account, "shared-discovery")

	targets, err := searchSharedTargets(ctx, client, entry, logger)
	if errors.Is(err, graph.ErrUnauthorized) {
		logger.Debug("shared discovery rejected the saved login", "account", account.String(), "error", err)
		return nil, accountFinding{SignIn: signInFailureReason(err)}
	}
	if ctx.Err() != nil {
		return nil, unknown
	}
	if err != nil {
		logger.Warn("degrading shared discovery after search failure", "account", account.String(), "error", err)
		return nil, unknown
	}

	return targets, accountFinding{}
}

func searchSharedTargets(
	ctx context.Context,
	client *graph.Client,
	entry *accountView,
	logger *slog.Logger,
) ([]sharedDiscoveryTarget, error) {
	account := entry.AccountCanonicalID
	items, err := client.SearchDriveItems(ctx, "*")
	if err != nil {
		return nil, fmt.Errorf("search shared items: %w", err)
	}

	targets := make([]sharedDiscoveryTarget, 0, len(items))
	ignoredCount := 0

	for i := range items {
		item := items[i]
		id, idErr := driveid.ConstructShared(account.AccountID(), item.RemoteDriveID, item.RemoteItemID)
		if idErr != nil {
			ignoredCount++
			continue
		}

		targets = append(targets, sharedDiscoveryTarget{
			ID:            id,
			IsFolder:      item.IsFolder || item.RemoteIsFolder,
			Name:          item.Name,
			Account:       account,
			AccountEmail:  entry.Email,
			SharedByName:  item.SharedOwnerName,
			SharedByEmail: item.SharedOwnerEmail,
			ModifiedAt:    formatAPITime(item.ModifiedAt),
			Size:          item.Size,
		})
	}

	if ignoredCount > 0 {
		logger.Debug("shared discovery ignored search results without actionable remote identity",
			"account", account.String(),
			"ignored_count", ignoredCount,
			"actionable_count", len(targets),
			"search_count", len(items),
		)
	}

	enrichSharedTargets(ctx, client, targets, logger)

	return targets, nil
}

// discoveryConcurrency is how many lookups a discovery has under way at once:
// the accounts drive list reads, and the shared items whose sharers it looks
// up. Each lookup is Graph requests of its own, so the number of accounts or
// shared items never sets how many requests are in flight.
const discoveryConcurrency = 5

// runBounded calls work for each index below count, at most
// discoveryConcurrency at once, and returns when every call it started has
// returned. Once ctx ends it starts no more; the caller reads the stop from
// ctx. A panic in one call is that item's failure (R-6.3.10): it is logged,
// where(i) completing "Internal error ...", failed(i) records it when failed
// is set, and the other calls go on.
func runBounded(
	ctx context.Context,
	logger *slog.Logger,
	count int,
	where func(i int) string,
	work func(i int),
	failed func(i int),
) {
	var wg sync.WaitGroup
	slots := make(chan struct{}, discoveryConcurrency)

launch:
	for i := range count {
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
			break launch
		}

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			defer func() {
				if r := recover(); r != nil {
					//nolint:errcheck // failed records the item's failure; the error is only logged.
					panicguard.Recovered(logger, where(i), r)
					if failed != nil {
						failed(i)
					}
				}
			}()

			work(i)
		}()
	}

	wg.Wait()
}

func enrichSharedTargets(
	ctx context.Context,
	client *graph.Client,
	targets []sharedDiscoveryTarget,
	logger *slog.Logger,
) {
	runBounded(ctx, logger, len(targets),
		func(i int) string { return "while looking up who shared " + targets[i].Name },
		func(i int) { enrichSharedTarget(ctx, client, &targets[i], logger) },
		// A panic leaves the item without its sharer's identity, as a failed
		// lookup does: nothing more to record.
		nil,
	)
}

func enrichSharedTarget(
	ctx context.Context,
	client *graph.Client,
	target *sharedDiscoveryTarget,
	logger *slog.Logger,
) {
	if target.SharedByName != "" && target.SharedByEmail != "" {
		return
	}

	enriched, err := client.GetItem(ctx, driveid.New(target.ID.SourceDriveID()), target.ID.SourceItemID())
	if err != nil {
		logger.Debug("could not enrich shared item identity",
			"name", target.Name,
			"error", err,
		)

		return
	}

	if enriched.SharedOwnerName != "" {
		target.SharedByName = enriched.SharedOwnerName
	}

	if enriched.SharedOwnerEmail != "" {
		target.SharedByEmail = enriched.SharedOwnerEmail
	}
}

type sharedFolderInfo struct {
	target      sharedDiscoveryTarget
	displayName string
}

func projectSharedFolders(
	cfg *config.Config,
	stored *config.Catalog,
	targets []sharedDiscoveryTarget,
) []sharedFolderInfo {
	existingNames := collectExistingDisplayNames(cfg, stored)
	folders := make([]sharedFolderInfo, 0, len(targets))

	for i := range targets {
		target := targets[i]
		if !target.IsFolder {
			continue
		}

		if cfg != nil {
			if _, exists := cfg.Drives[target.ID]; exists {
				continue
			}
		}

		displayName := deriveSharedDisplayName(&target, existingNames)
		existingNames[displayName] = true

		folders = append(folders, sharedFolderInfo{
			target:      target,
			displayName: displayName,
		})
	}

	return folders
}

func deriveSharedDisplayName(item *sharedDiscoveryTarget, existingNames map[string]bool) string {
	folderName := strings.TrimSpace(item.Name)
	if folderName == "" {
		folderName = fallbackSharedItemName
	}

	if item.SharedByName == "" && item.SharedByEmail == "" {
		return firstAvailableSharedDisplayName(existingNames,
			sharedRemoteIdentityDisplayName(item.ID, folderName),
		)
	}

	if item.SharedByName == "" {
		return firstAvailableSharedDisplayName(existingNames,
			fmt.Sprintf("%s (shared by %s)", folderName, item.SharedByEmail),
			sharedRemoteIdentityDisplayName(item.ID, folderName),
		)
	}

	candidates := []string{
		fmt.Sprintf("%s's %s", extractFirstName(item.SharedByName), folderName),
		fmt.Sprintf("%s's %s", item.SharedByName, folderName),
	}
	if item.SharedByEmail != "" {
		candidates = append(candidates, fmt.Sprintf("%s's %s (%s)", item.SharedByName, folderName, item.SharedByEmail))
	}
	candidates = append(candidates, sharedRemoteIdentityDisplayName(item.ID, folderName))

	return firstAvailableSharedDisplayName(existingNames, candidates...)
}

func extractFirstName(fullName string) string {
	if i := strings.Index(fullName, " "); i > 0 {
		return fullName[:i]
	}

	return fullName
}

func firstAvailableSharedDisplayName(existingNames map[string]bool, candidates ...string) string {
	for _, candidate := range candidates {
		if !existingNames[candidate] {
			return candidate
		}
	}

	return fallbackSharedItemName
}

func sharedRemoteIdentityDisplayName(id driveid.CanonicalID, name string) string {
	return fmt.Sprintf("%s (shared %s:%s)", name, id.SourceDriveID(), id.SourceItemID())
}
