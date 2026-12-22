package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// sharePointSiteLimit caps the number of SharePoint sites fetched during
// drive list. Use "drive search" for targeted queries, or --all to lift this cap.
const sharePointSiteLimit = 10

// sharePointSiteUnlimited is the site limit drive list --all passes: a higher
// cap, not none, as SearchSites stops at the limit it is given.
const sharePointSiteUnlimited = 999

const fallbackSharedItemName = "shared item"

const driveStateAvailable = "available"

// driveListEntry represents one drive in the list output.
type driveListEntry struct {
	CanonicalID         string                    `json:"canonical_id"`
	DisplayName         string                    `json:"display_name,omitempty"`
	SyncDir             string                    `json:"sync_dir,omitempty"`
	State               string                    `json:"state"`
	AuthState           string                    `json:"auth_state,omitempty"`
	AuthReason          string                    `json:"auth_reason,omitempty"`
	Source              string                    `json:"source"` // "configured" or "available"
	SiteName            string                    `json:"site_name,omitempty"`
	LibraryName         string                    `json:"library_name,omitempty"`
	OwnerName           string                    `json:"owner_name,omitempty"`
	OwnerEmail          string                    `json:"owner_email,omitempty"`
	OwnerIdentityStatus sharedOwnerIdentityStatus `json:"owner_identity_status,omitempty"`
	HasStateDB          bool                      `json:"has_state_db,omitempty"`

	// parsedCID holds the pre-parsed canonical ID, avoiding string→CanonicalID
	// re-parsing in annotateStateDB. Not serialized to JSON — internal only.
	parsedCID driveid.CanonicalID
}

// buildConfiguredDriveEntries creates list entries from the config. Each
// entry's state comes from configuredDriveState, the derivation status uses,
// so drive list and status never disagree about a drive.
func buildConfiguredDriveEntries(
	ctx context.Context,
	cfg *config.Config,
	syncQ syncStateQuerier,
	logger *slog.Logger,
) []driveListEntry {
	if len(cfg.Drives) == 0 {
		return nil
	}

	entries := make([]driveListEntry, 0, len(cfg.Drives))

	for id := range cfg.Drives {
		d := cfg.Drives[id]
		state, _ := configuredDriveState(ctx, id, &d, syncQ)

		// Use explicit display_name from config, falling back to auto-derived.
		displayName := d.DisplayName
		if displayName == "" {
			displayName = config.DefaultDisplayName(id)
		}

		entries = append(entries, driveListEntry{
			CanonicalID: id.String(),
			DisplayName: displayName,
			SyncDir:     config.EffectiveSyncDir(cfg, id, d.SyncDir, logger),
			State:       state,
			Source:      "configured",
			parsedCID:   id,
		})
	}

	slices.SortFunc(entries, func(a, b driveListEntry) int {
		return cmp.Compare(a.CanonicalID, b.CanonicalID)
	})

	return entries
}

func annotateConfiguredDriveAuth(entries []driveListEntry, authByDrive map[driveid.CanonicalID]authstate.Health) {
	for i := range entries {
		health, ok := authByDrive[entries[i].parsedCID]
		if !ok {
			continue
		}

		entries[i].AuthState = health.State
		entries[i].AuthReason = string(health.Reason)
	}
}

// discoverAvailableDrives queries the network for all drives accessible via
// existing tokens, at most discoveryConcurrency accounts at once. Filters out
// drives already in config. spSiteLimit controls how many SharePoint sites are
// fetched (sharePointSiteLimit for default, sharePointSiteUnlimited when --all
// is passed). The gaps are the SharePoint sources that did not answer.
func discoverAvailableDrives(
	ctx context.Context,
	cfg *config.Config,
	accounts []accountView,
	spSiteLimit int,
	logger *slog.Logger,
	recorder *authProofRecorder,
	runtime *driveops.SessionRuntime,
) ([]driveListEntry, []accountAuthRequirement, []accountDegradedNotice, sharePointGaps) {
	tokens := accountViewTokenIDs(accounts)
	if len(tokens) == 0 {
		return nil, nil, nil, sharePointGaps{}
	}

	var (
		mu           sync.Mutex // guards entries/authRequired/degraded/gaps while token workers append results
		entries      []driveListEntry
		authRequired []accountAuthRequirement
		degraded     []accountDegradedNotice
		gaps         sharePointGaps
	)
	// record is the one holder of mu, and releases it with defer: a token
	// worker's panic boundary records through it, and would wait forever on a
	// lock a panic left held.
	record := func(
		tokenEntries []driveListEntry,
		tokenAuthRequired []accountAuthRequirement,
		tokenDegraded []accountDegradedNotice,
		tokenGaps sharePointGaps,
	) {
		mu.Lock()
		defer mu.Unlock()
		entries = append(entries, tokenEntries...)
		authRequired = append(authRequired, tokenAuthRequired...)
		degraded = append(degraded, tokenDegraded...)
		gaps.UnlistedSites = append(gaps.UnlistedSites, tokenGaps.UnlistedSites...)
		gaps.FailedSiteSearches = append(gaps.FailedSiteSearches, tokenGaps.FailedSiteSearches...)
	}

	runBounded(ctx, logger, len(tokens),
		func(i int) string { return "while listing the drives of " + tokens[i].Email() },
		func(i int) {
			record(discoverDrivesForToken(ctx, tokens[i], cfg, accounts, spSiteLimit, logger, recorder, runtime))
		},
		// A panic is this account's failure to load, reported the way a
		// failed /me/drives is, while the other accounts load.
		func(i int) {
			record(nil, nil, []accountDegradedNotice{tokenDriveCatalogDegradedNotice(accounts, tokens[i], logger)}, sharePointGaps{})
		},
	)

	slices.SortFunc(entries, func(a, b driveListEntry) int {
		return cmp.Compare(a.CanonicalID, b.CanonicalID)
	})
	// Token workers record in the order they finish.
	sortSharePointGaps(&gaps)

	return entries, mergeAuthRequirements(authRequired), mergeDegradedNotices(degraded), gaps
}

// discoverDrivesForToken discovers all available drives for a single token.
func discoverDrivesForToken(
	ctx context.Context,
	tokenCID driveid.CanonicalID,
	cfg *config.Config,
	accounts []accountView,
	spSiteLimit int,
	logger *slog.Logger,
	recorder *authProofRecorder,
	runtime *driveops.SessionRuntime,
) ([]driveListEntry, []accountAuthRequirement, []accountDegradedNotice, sharePointGaps) {
	tokenPath := config.DriveTokenPath(tokenCID)
	if tokenPath == "" {
		return nil, nil, nil, sharePointGaps{}
	}

	client, err := runtime.BootstrapClient(tokenPath)
	if err != nil {
		logger.Debug("skipping token for drive discovery", "token", tokenCID.String(), "error", err)

		return nil, []accountAuthRequirement{tokenAuthRequirement(tokenCID, err, logger)}, nil, sharePointGaps{}
	}
	attachAccountAuthProof(client, recorder, tokenCID, "drive-list")

	entries, authRequired, degraded := discoverAccessibleDrives(
		ctx,
		client,
		cfg,
		accounts,
		tokenCID,
		logger,
	)
	if len(authRequired) > 0 {
		return nil, authRequired, nil, sharePointGaps{}
	}

	// For business accounts, discover SharePoint sites.
	var gaps sharePointGaps
	if tokenCID.DriveType() == driveid.DriveTypeBusiness {
		var spEntries []driveListEntry
		spEntries, gaps = discoverSharePointDrives(ctx, client, cfg, tokenCID.Email(), spSiteLimit, logger)
		entries = append(entries, spEntries...)
	}

	return entries, nil, degraded, gaps
}

type accessibleDriveCatalogClient interface {
	Drives(context.Context) ([]graph.Drive, error)
	PrimaryDrive(context.Context) (*graph.Drive, error)
}

func discoverAccessibleDrives(
	ctx context.Context,
	client accessibleDriveCatalogClient,
	cfg *config.Config,
	accounts []accountView,
	tokenCID driveid.CanonicalID,
	logger *slog.Logger,
) ([]driveListEntry, []accountAuthRequirement, []accountDegradedNotice) {
	drives, err := client.Drives(ctx)
	if err != nil {
		logger.Debug("failed to list drives for token", "token", tokenCID.String(), "error", err)

		if errors.Is(err, graph.ErrUnauthorized) {
			return nil, []accountAuthRequirement{tokenAuthRequirement(tokenCID, err, logger)}, nil
		}
		logger.Warn("degrading drive-list live discovery after /me/drives failure",
			degradedDiscoveryLogAttrs(tokenCID.Email(), graphMeDrivesEndpoint, err)...,
		)

		notice := tokenDriveCatalogDegradedNotice(accounts, tokenCID, logger)
		entries := appendPrimaryDriveFallbackEntry(ctx, nil, client, cfg, tokenCID.Email(), logger)
		return entries, nil, []accountDegradedNotice{notice}
	}

	var entries []driveListEntry
	for _, d := range drives {
		entries = appendAvailableCatalogDrive(entries, cfg, tokenCID.Email(), d, logger)
	}

	return entries, nil, nil
}

func tokenDriveCatalogDegradedNotice(
	accounts []accountView,
	tokenCID driveid.CanonicalID,
	logger *slog.Logger,
) accountDegradedNotice {
	entry, found := accountViewByCanonicalID(accounts, tokenCID)
	if found {
		return driveCatalogDegradedNotice(entry.Email, entry.DisplayName, entry.DriveType)
	}

	return driveCatalogDegradedNotice(
		tokenCID.Email(),
		readAccountDisplayName(tokenCID.Email(), []driveid.CanonicalID{tokenCID}, logger),
		tokenCID.DriveType(),
	)
}

// appendAvailableCatalogDrive appends drive to entries unless config already
// has it. A drive whose type names no drive of the account's own (a document
// library, listed through its SharePoint site instead) is left out, at Debug.
func appendAvailableCatalogDrive(
	entries []driveListEntry,
	cfg *config.Config,
	email string,
	drive graph.Drive,
	logger *slog.Logger,
) []driveListEntry {
	cid, cidErr := driveid.Construct(drive.DriveType, email)
	if cidErr != nil {
		logger.Debug("skipping drive with no account drive ID",
			"account", email, "drive_type", drive.DriveType, "error", cidErr)

		return entries
	}

	if _, exists := cfg.Drives[cid]; exists {
		logger.Debug("drive already configured; not listed as available", "drive", cid.String())
		return entries
	}

	return append(entries, driveListEntry{
		CanonicalID: cid.String(),
		State:       driveStateAvailable,
		Source:      "available",
		parsedCID:   cid,
	})
}

func appendPrimaryDriveFallbackEntry(
	ctx context.Context,
	entries []driveListEntry,
	client accessibleDriveCatalogClient,
	cfg *config.Config,
	email string,
	logger *slog.Logger,
) []driveListEntry {
	primary, err := client.PrimaryDrive(ctx)
	if err != nil {
		logger.Warn("primary drive fallback unavailable during drive-list degradation",
			"account", email,
			"error", err,
		)
		return entries
	}

	return appendAvailableCatalogDrive(entries, cfg, email, *primary, logger)
}

// tokenAuthRequirement is the sign-in requirement of the account whose token
// failed with err, on loading it or on a request.
func tokenAuthRequirement(
	tokenCID driveid.CanonicalID,
	err error,
	logger *slog.Logger,
) accountAuthRequirement {
	return authRequirement(
		tokenCID.Email(),
		readAccountDisplayName(tokenCID.Email(), []driveid.CanonicalID{tokenCID}, logger),
		tokenCID.DriveType(),
		stateDBCountForEmail(tokenCID.Email(), logger),
		authstate.RequiredHealth(signInFailureReason(err)),
	)
}

// unlistedSite is a SharePoint site whose document libraries could not be
// listed: the account that asked, the site's name (newUnlistedSite), and why,
// in the words sharePointGapReason chooses.
type unlistedSite struct {
	Account  string `json:"account"`
	SiteName string `json:"site_name"`
	Error    string `json:"error"`
}

// newUnlistedSite names the site by its display name, as the commands print
// sites, or by its URL name when it has none, so a note never names an empty
// site.
func newUnlistedSite(email string, site graph.Site, err error) unlistedSite {
	name := site.DisplayName
	if name == "" {
		name = site.Name
	}

	return unlistedSite{Account: email, SiteName: name, Error: sharePointGapReason(err)}
}

// failedSiteSearch is an account whose SharePoint site search failed while
// the command went on with what else answered.
type failedSiteSearch struct {
	Account string
	Reason  string
}

// sharePointGaps are the SharePoint sources a listing could not read. drive
// list and drive search name each of them, so a listing that missed one never
// reads as complete (R-3.3.14).
type sharePointGaps struct {
	UnlistedSites      []unlistedSite
	FailedSiteSearches []failedSiteSearch
}

// sortSharePointGaps puts the gaps in one order every run, whatever order
// they were found in: by account, then by site.
func sortSharePointGaps(gaps *sharePointGaps) {
	slices.SortFunc(gaps.UnlistedSites, func(a, b unlistedSite) int {
		return cmp.Or(cmp.Compare(a.Account, b.Account), cmp.Compare(a.SiteName, b.SiteName), cmp.Compare(a.Error, b.Error))
	})
	slices.SortFunc(gaps.FailedSiteSearches, func(a, b failedSiteSearch) int {
		return cmp.Or(cmp.Compare(a.Account, b.Account), cmp.Compare(a.Reason, b.Reason))
	})
}

// The reasons sharePointGapReason chooses from.
const (
	gapReasonSignIn         = "sign-in required"
	gapReasonReadOnly       = "OneDrive is temporarily read-only"
	gapReasonDenied         = "access denied"
	gapReasonNotFound       = "not found"
	gapReasonThrottled      = "OneDrive is limiting requests"
	gapReasonServerProblem  = "OneDrive had a temporary server problem"
	gapReasonStatusFormat   = "OneDrive answered HTTP %d"
	gapReasonTimeoutFormat  = "%s did not answer in time"
	gapReasonNetworkFormat  = "the connection to %s failed"
	gapReasonRequestFailure = "the request failed"
)

// sharePointGapReason says why a SharePoint source did not answer in words of
// its own, chosen by the kind of failure: a sign-in, the answer's status, a
// timeout, the network. No text of the answer (its body, OneDrive's message
// or code, the request id) or of the request (a URL) reaches them, so a note
// or a JSON entry never prints a response, whatever OneDrive answered. The
// log lines keep the whole error.
func sharePointGapReason(err error) string {
	var graphErr *graph.GraphError
	switch {
	case authErrorMessage(err) != "":
		return gapReasonSignIn
	// A read-only window arrives as 403 accessDenied, so it goes first.
	case errors.Is(err, graph.ErrProviderReadOnly):
		return gapReasonReadOnly
	case errors.Is(err, graph.ErrForbidden):
		return gapReasonDenied
	case errors.Is(err, graph.ErrNotFound):
		return gapReasonNotFound
	case errors.Is(err, graph.ErrThrottled):
		return gapReasonThrottled
	case errors.Is(err, graph.ErrServerError):
		return gapReasonServerProblem
	case errors.As(err, &graphErr):
		return fmt.Sprintf(gapReasonStatusFormat, graphErr.StatusCode)
	case errors.Is(err, context.DeadlineExceeded), isTimeout(err):
		return fmt.Sprintf(gapReasonTimeoutFormat, failedService(err))
	case networkErrorReason(err) != "":
		return fmt.Sprintf(gapReasonNetworkFormat, failedService(err))
	default:
		return gapReasonRequestFailure
	}
}

// The stderr notes for the gaps, in the form status gives an account whose
// live details did not arrive.
const (
	failedSiteSearchNoteFormat = "Note: could not search the SharePoint sites of %s: %s.\n"
	unlistedSiteNoteFormat     = "Note: could not list the libraries of SharePoint site %s of %s: %s.\n"
	incompleteListingNote      = "Note: this listing is incomplete.\n"
)

// printSharePointGapNotes writes one stderr note per source that did not
// answer and one that says the listing is incomplete, in text and --json mode
// alike, so --json stdout stays one document. --quiet keeps them, as it keeps
// warnings: without them the listing would read as complete. It writes
// nothing when every source answered.
func printSharePointGapNotes(cc *CLIContext, gaps sharePointGaps) {
	printSharePointSourceNotes(cc, gaps)
	if len(gaps.FailedSiteSearches) > 0 || len(gaps.UnlistedSites) > 0 {
		cc.warnf("%s", incompleteListingNote)
	}
}

// printSharePointSourceNotes writes the stderr note of each source that did
// not answer: each failed site search, then each unlisted site.
func printSharePointSourceNotes(cc *CLIContext, gaps sharePointGaps) {
	for _, failed := range gaps.FailedSiteSearches {
		cc.warnf(failedSiteSearchNoteFormat, failed.Account, failed.Reason)
	}
	for _, site := range gaps.UnlistedSites {
		cc.warnf(unlistedSiteNoteFormat, site.SiteName, site.Account, site.Error)
	}
}

// discoverSharePointDrives queries SharePoint sites and their document libraries.
// spSiteLimit controls how many sites are fetched from the API. A failed site
// search, and each site whose libraries could not be listed, is a gap the
// command names; the logs keep their levels. A stop is neither: discovery
// ends with what it has, and the command with the cancellation.
func discoverSharePointDrives(
	ctx context.Context,
	client *graph.Client,
	cfg *config.Config,
	email string,
	spSiteLimit int,
	logger *slog.Logger,
) ([]driveListEntry, sharePointGaps) {
	sites, err := client.SearchSites(ctx, "*", spSiteLimit)
	if err != nil {
		if ctx.Err() != nil {
			return nil, sharePointGaps{}
		}
		// The warning says the plain reason the note gives; a Graph error's
		// text carries the request id and the answer's body, which only a
		// debug log is for.
		reason := sharePointGapReason(err)
		logger.Warn("SharePoint site search failed", "account", email, "reason", reason)
		logger.Debug("SharePoint site search failed", "account", email, "error", err)

		return nil, sharePointGaps{FailedSiteSearches: []failedSiteSearch{{Account: email, Reason: reason}}}
	}

	libraries, unlisted, err := listSiteLibraries(ctx, client, email, sites, logger)
	if err != nil {
		logger.Debug("SharePoint listing stopped", "account", email, "error", err)
	}

	entries := make([]driveListEntry, 0, len(libraries))
	for i := range libraries {
		library := &libraries[i]
		if _, exists := cfg.Drives[library.cid]; exists {
			continue // already configured
		}

		entries = append(entries, driveListEntry{
			CanonicalID: library.cid.String(),
			State:       driveStateAvailable,
			Source:      "available",
			SiteName:    library.site.DisplayName,
			LibraryName: library.name,
			parsedCID:   library.cid,
		})
	}

	return entries, sharePointGaps{UnlistedSites: unlisted}
}

// siteLibrary is one document library of a SharePoint site, under the drive
// ID it would have here.
type siteLibrary struct {
	cid  driveid.CanonicalID
	site graph.Site
	name string
}

// listSiteLibraries lists the document libraries of sites for the account at
// email. A site whose libraries could not be listed is returned as unlisted,
// and the others are still listed. Only a stop is an error: it ends the
// listing, with what was found until then.
func listSiteLibraries(
	ctx context.Context,
	client *graph.Client,
	email string,
	sites []graph.Site,
	logger *slog.Logger,
) (libraries []siteLibrary, unlisted []unlistedSite, err error) {
	for _, site := range sites {
		siteDrives, driveErr := client.SiteDrives(ctx, site.ID)
		if driveErr != nil {
			logger.Debug("failed to list drives for site", "site", site.Name, "error", driveErr)
			if ctx.Err() != nil {
				return libraries, unlisted, fmt.Errorf("listing SharePoint libraries for %s: %w", email, driveErr)
			}
			unlisted = append(unlisted, newUnlistedSite(email, site, driveErr))

			continue
		}

		for _, d := range siteDrives {
			cid, cidErr := driveid.ConstructSharePoint(email, site.Name, d.Name)
			if cidErr != nil {
				logger.Debug("skipping SharePoint drive with invalid ID",
					"site", site.Name, "library", d.Name, "error", cidErr)

				continue
			}
			libraries = append(libraries, siteLibrary{cid: cid, site: site, name: d.Name})
		}
	}

	return libraries, unlisted, nil
}

// sharedFoldersToEntries converts validated shared folders to drive list entries.
func sharedFoldersToEntries(folders []sharedFolderInfo) []driveListEntry {
	entries := make([]driveListEntry, 0, len(folders))

	for i := range folders {
		f := &folders[i]
		entries = append(entries, driveListEntry{
			CanonicalID:         f.cid.String(),
			DisplayName:         f.displayName,
			State:               driveStateAvailable,
			Source:              "available",
			OwnerName:           f.target.SharedByName,
			OwnerEmail:          f.target.SharedByEmail,
			OwnerIdentityStatus: f.target.OwnerIdentityStatus,
			parsedCID:           f.cid,
		})
	}

	return entries
}

// configuredDriveListState is what drive list can say without contacting
// OneDrive. A drive with no state database has never completed a sync here,
// so calling it up to date would be false.
// It returns an error when the state database cannot be checked, which is
// neither "not synced" nor "ready".
func configuredDriveListState(cid driveid.CanonicalID, paused bool) (string, error) {
	if paused {
		return driveStatePaused, nil
	}

	path := config.DriveStatePath(cid)
	if path == "" {
		return driveStateNotSynced, nil
	}
	exists, err := managedPathExists(path)
	if err != nil {
		return "", err
	}
	if !exists {
		return driveStateNotSynced, nil
	}

	return driveStateReady, nil
}

// annotateStateDB sets HasStateDB on available drive entries that have a state
// database on disk from a previous configuration. This is a post-processing
// step separate from network discovery — keeping filesystem I/O out of the
// discovery functions preserves their single responsibility. Uses the
// pre-parsed parsedCID field to avoid string→CanonicalID re-parsing. A state
// database that cannot be checked is an error: "no state database" would
// present a drive with retained state as a clean add.
func annotateStateDB(entries []driveListEntry) error {
	for i := range entries {
		if entries[i].parsedCID.IsZero() {
			continue
		}

		path := config.DriveStatePath(entries[i].parsedCID)
		if path == "" {
			continue
		}

		exists, err := managedPathExists(path)
		if err != nil {
			return fmt.Errorf("checking for the state database of %s: %w", entries[i].CanonicalID, err)
		}
		if exists {
			entries[i].HasStateDB = true
		}
	}

	return nil
}

// stateDBCountForEmail is the advisory "N state databases" count in a sign-in
// notice. The discovery itself warns when the data directory cannot be read,
// and the account snapshot built before this notice already failed on that
// same directory, so a failure here is logged at Debug and counted as none
// rather than failing the notice.
func stateDBCountForEmail(email string, logger *slog.Logger) int {
	paths, err := config.DiscoverStateDBsForEmail(email, logger)
	if err != nil {
		logger.Debug("state database count unavailable for sign-in notice", "account", email, "error", err)
		return 0
	}

	return len(paths)
}

// resolveExactDriveSelector resolves --drive for commands that delete state
// (drive remove, drive reset-sync-state). They accept an exact canonical ID,
// which may name a drive no longer in config.toml so its leftovers can be
// purged, or a display name only one configured drive has. Unlike sync and pause they
// never take a partial match, so a substring can't select the wrong drive.
func resolveExactDriveSelector(cfg *config.Config, selector string) (driveid.CanonicalID, bool, error) {
	if cid, err := driveid.NewCanonicalID(selector); err == nil {
		_, inConfig := cfg.Drives[cid]
		return cid, inConfig, nil
	}

	named, found, err := config.MatchDisplayName(cfg, selector)
	if err != nil || found {
		//nolint:wrapcheck // The refusal names the selector and every drive it matches.
		return named, found, err
	}

	configured := make([]string, 0, len(cfg.Drives))
	for cid := range cfg.Drives {
		configured = append(configured, cid.String())
	}
	slices.Sort(configured)

	if len(configured) == 0 {
		return driveid.CanonicalID{}, false, fmt.Errorf("no drive matching %q, and no drives are configured", selector)
	}

	return driveid.CanonicalID{}, false, fmt.Errorf("no drive matching %q; use its full ID or display name. Configured drives: %s",
		selector, strings.Join(configured, ", "))
}
