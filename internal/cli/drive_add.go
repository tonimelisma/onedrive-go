package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
)

func runDriveAddWithContext(ctx context.Context, cc *CLIContext, args []string) error {
	if cc.SharedTarget != nil {
		result, err := addDriveFromSharedTarget(ctx, cc)
		return finishDriveAdd(ctx, cc, result, err)
	}

	selector, err := driveAddSelector(cc, args)
	if err != nil {
		return err
	}

	if selector == "" {
		if cc.Flags.JSON {
			// Without a selector, drive add only prints guidance; the
			// listing a script wants is `drive list --json`.
			return &usageError{
				commandPath: "onedrive-go drive add",
				err:         errors.New("drive add --json needs a drive to add; run 'onedrive-go drive list --json' to see available drives"),
			}
		}

		return listAvailableDrives(cc.Output())
	}

	cid, parseErr := driveid.NewCanonicalID(selector)
	cc.Logger.Debug("drive to add read from its selector",
		"canonical_id", parseErr == nil, "shared", parseErr == nil && cid.IsShared())
	if parseErr != nil {
		if strings.Contains(selector, ":") {
			return fmt.Errorf("invalid canonical ID %q: %w\n"+
				"Run 'onedrive-go drive list' to see valid canonical IDs", selector, parseErr)
		}

		result, addErr := addSharedDriveByName(ctx, cc, selector)
		return finishDriveAdd(ctx, cc, result, addErr)
	}

	if cid.IsShared() {
		result, addErr := addSharedDriveByCanonicalID(ctx, cc, cid)
		return finishDriveAdd(ctx, cc, result, addErr)
	}

	result, addErr := addOwnDrive(ctx, cc, cid)
	return finishDriveAdd(ctx, cc, result, addErr)
}

// driveAddSelector is the drive to add: the argument, else a single --drive.
func driveAddSelector(cc *CLIContext, args []string) (string, error) {
	if len(args) > 0 && args[0] != "" {
		return args[0], nil
	}

	return cc.Flags.SingleDrive()
}

// addDriveFromSharedTarget adds the shared folder the command's shared target
// names.
func addDriveFromSharedTarget(ctx context.Context, cc *CLIContext) (driveAddResult, error) {
	item, _, err := cc.resolveSharedItem(ctx)
	if err != nil {
		return driveAddResult{}, err
	}
	if !item.IsFolder {
		return driveAddResult{}, errors.New("shared files are direct stat/get/put targets, not drives")
	}

	displayName, err := newSharedDriveName(cc, cc.SharedTarget.ID, item)
	if err != nil {
		return driveAddResult{}, err
	}

	return addSharedDrive(ctx, cc, cc.SharedTarget, displayName)
}

// addSharedDriveByCanonicalID adds a shared folder given as a shared
// canonical ID, as the shared target it names.
func addSharedDriveByCanonicalID(ctx context.Context, cc *CLIContext, cid driveid.CanonicalID) (driveAddResult, error) {
	target, err := newSharedTarget(cc.Flags.Account, cid)
	if err != nil {
		return driveAddResult{}, err
	}
	cc.SharedTarget = target

	return addDriveFromSharedTarget(ctx, cc)
}

// driveAddResult is what drive add did, and is also `drive add --json`.
// added is false when the drive was already configured; completed is true
// when it was configured but not fully set up (a section written by hand or by
// an earlier version of the client, or a sync folder removed since) and this
// run finished it.
type driveAddResult struct {
	Drive       string `json:"drive"`
	DisplayName string `json:"display_name,omitempty"`
	SyncDir     string `json:"sync_dir"`
	Added       bool   `json:"added"`
	Completed   bool   `json:"completed"`
}

// finishDriveAdd tells a running sync about the new drive and, under --json,
// prints the result.
func finishDriveAdd(ctx context.Context, cc *CLIContext, result driveAddResult, err error) error {
	if err != nil {
		return err
	}
	cc.Logger.Info("drive add finished",
		"drive", result.Drive, "sync_dir", result.SyncDir, "added", result.Added, "completed", result.Completed)
	notifyDaemonIfRunning(ctx, cc)

	if cc.Flags.JSON {
		return writeJSONDocument(cc.Output(), result)
	}

	return nil
}

// addOwnDrive enrolls one of a signed-in account's own drives (its primary
// drive or a SharePoint library) through config.AddDrive. The account's
// token must exist. A library's ID on OneDrive is looked up first when the
// catalog does not have it.
func addOwnDrive(ctx context.Context, cc *CLIContext, cid driveid.CanonicalID) (driveAddResult, error) {
	stored, err := config.LoadCatalog()
	if err != nil {
		return driveAddResult{}, fmt.Errorf("loading catalog: %w", err)
	}
	if loginErr := requireSavedLogin(config.DriveTokenPath(cid), stored.AccountLabel(cid)); loginErr != nil {
		return driveAddResult{}, loginErr
	}

	var remoteID driveid.ID
	if record, _ := stored.DriveByCanonicalID(cid); cid.IsSharePoint() && record.RemoteDriveID == "" {
		if remoteID, err = findSharePointLibrary(ctx, cc, stored, cid); err != nil {
			return driveAddResult{}, fmt.Errorf("adding drive %s: %w", cid, err)
		}
	}

	enrolled, err := config.AddDrive(ctx, &config.AddDriveRequest{
		ConfigPath:    cc.CfgPath,
		DataDir:       config.DefaultDataDir(),
		Drive:         cid,
		RemoteDriveID: remoteID,
		MakeSyncDir:   materializeDriveSyncDir,
	}, cc.Logger)
	if err != nil {
		return driveAddResult{}, fmt.Errorf("adding drive %s: %w", cid, err)
	}

	return reportDriveAdd(cc.resultWriter(), cid, &enrolled)
}

// findSharePointLibrary asks OneDrive for the drive ID of the SharePoint
// library cid, which names it by its site's URL name and its own name. A site
// directly under /sites/ or /teams/ is read by its path; the search, which need
// not give every site of the name, adds one elsewhere, below another site. Two
// libraries can go by the same two names, and then neither is chosen.
func findSharePointLibrary(
	ctx context.Context, cc *CLIContext, stored *config.Catalog, cid driveid.CanonicalID,
) (driveid.ID, error) {
	account := accountView{AccountCanonicalID: stored.OwnerOf(cid), Email: stored.AccountLabel(cid)}
	client, err := cc.runtime().BootstrapClient(config.DriveTokenPath(account.AccountCanonicalID))
	if err != nil {
		return driveid.ID{}, fmt.Errorf("load sign-in to find the SharePoint library: %w", err)
	}
	attachAccountAuthProof(client, newAuthProofRecorder(cc.Logger), account.AccountCanonicalID, "drive-add")

	sites, err := client.SitesAtName(ctx, cid.Site())
	if err != nil {
		return driveid.ID{}, fmt.Errorf("find SharePoint site %s: %w", cid.Site(), err)
	}
	searched, err := client.SearchSites(ctx, cid.Site(), sharePointSearchLimit)
	if err != nil {
		return driveid.ID{}, fmt.Errorf("find SharePoint site %s: %w", cid.Site(), err)
	}
	for _, site := range searched {
		if !slices.ContainsFunc(sites, func(known graph.Site) bool { return known.ID == site.ID }) {
			sites = append(sites, site)
		}
	}
	sites = slices.DeleteFunc(sites, func(site graph.Site) bool { return site.Name != cid.Site() })

	libraries, unlisted, err := listSiteLibraries(ctx, client, &account, sites, cc.Logger)
	if err != nil {
		return driveid.ID{}, err
	}
	// One site can come in two spellings of its ID, and then its library twice.
	found := make(map[driveid.ID]bool)
	libraries = slices.DeleteFunc(libraries, func(library siteLibrary) bool {
		if library.cid != cid || found[library.driveID] {
			return true
		}
		found[library.driveID] = true

		return false
	})
	cc.Logger.Debug("SharePoint library looked up", "drive", cid.String(),
		"sites", len(sites), "libraries", len(libraries), "sites_unlisted", len(unlisted))

	switch {
	case len(unlisted) > 0:
		return driveid.ID{}, fmt.Errorf("could not list the libraries of SharePoint site %s: %s",
			unlisted[0].SiteName, unlisted[0].Error)
	case len(libraries) == 0:
		return driveid.ID{}, fmt.Errorf("found no library %s in a SharePoint site %s; "+
			"run 'onedrive-go drive search' to see the libraries there are", cid.Library(), cid.Site())
	case len(libraries) > 1:
		return driveid.ID{}, fmt.Errorf("more than one library is named %s in a SharePoint site named %s, "+
			"and onedrive-go cannot tell them apart", cid.Library(), cid.Site())
	}

	return libraries[0].driveID, nil
}

// requireSavedLogin fails unless the token file at tokenPath holds a login:
// drive add only enrolls a drive of an account that is signed in.
func requireSavedLogin(tokenPath, email string) error {
	if err := graph.CheckSavedLogin(tokenPath); err != nil {
		return fmt.Errorf("check the saved login of %s: %w", email, config.MarkFailedRead(err))
	}

	return nil
}

// reportDriveAdd prints what the enrollment did and returns it as the
// command's result.
func reportDriveAdd(w io.Writer, cid driveid.CanonicalID, enrolled *config.AddDriveResult) (driveAddResult, error) {
	result := driveAddResult{
		Drive:       cid.String(),
		DisplayName: enrolled.DisplayName,
		SyncDir:     enrolled.SyncDir,
		Added:       enrolled.Added,
		Completed:   enrolled.Completed,
	}

	switch {
	case enrolled.Added:
		return result, writef(w, "Added drive %s (%s) -> %s\n", result.DisplayName, result.Drive, result.SyncDir)
	case enrolled.Completed:
		return result, writef(w, "Completed drive %s (%s) -> %s: it was configured but not fully set up.\n",
			result.DisplayName, result.Drive, result.SyncDir)
	default:
		return result, writef(w, "Drive %s is already configured.\n", result.Drive)
	}
}

// listAvailableDrives lists drives that can be added. Shows usage guidance
// when no canonical ID argument is provided.
func listAvailableDrives(w io.Writer) error {
	if err := writeln(w, "Run 'onedrive-go drive add <canonical-id>' to add a drive."); err != nil {
		return err
	}

	return writeln(w, "Run 'onedrive-go drive list' to see available drives.")
}

// addSharedDrive enrolls the shared folder target through config.AddDrive,
// which gives a section without a name displayName and never replaces one.
func addSharedDrive(
	ctx context.Context,
	cc *CLIContext,
	target *sharedTarget,
	displayName string,
) (driveAddResult, error) {
	cid := target.ID
	if loginErr := requireSavedLogin(config.DriveTokenPath(target.Account), target.Email); loginErr != nil {
		return driveAddResult{}, loginErr
	}

	enrolled, err := config.AddDrive(ctx, &config.AddDriveRequest{
		ConfigPath:  cc.CfgPath,
		DataDir:     config.DefaultDataDir(),
		Drive:       cid,
		DisplayName: displayName,
		MakeSyncDir: materializeDriveSyncDir,
	}, cc.Logger)
	if err != nil {
		return driveAddResult{}, fmt.Errorf("adding drive %s: %w", cid, err)
	}

	return reportDriveAdd(cc.resultWriter(), cid, &enrolled)
}

// newSharedDriveName is a name no configured drive has for the shared folder
// cid, whose item OneDrive answered with.
func newSharedDriveName(cc *CLIContext, cid driveid.CanonicalID, item *graph.Item) (string, error) {
	cfg, err := config.LoadOrDefault(cc.CfgPath, cc.Logger)
	if err != nil {
		return "", fmt.Errorf("loading config: %w", err)
	}
	stored, err := config.LoadCatalog()
	if err != nil {
		return "", fmt.Errorf("loading catalog: %w", err)
	}

	return deriveSharedDisplayName(&sharedDiscoveryTarget{
		ID:            cid,
		Name:          item.Name,
		SharedByName:  item.SharedOwnerName,
		SharedByEmail: item.SharedOwnerEmail,
	}, collectExistingDisplayNames(cfg, stored)), nil
}

// collectExistingDisplayNames gathers all configured drive display names
// for collision detection during shared drive naming.
func collectExistingDisplayNames(cfg *config.Config, stored *config.Catalog) map[string]bool {
	names := make(map[string]bool, len(cfg.Drives))

	for id := range cfg.Drives {
		drive := cfg.Drives[id]
		names[stored.DriveDisplayName(id, &drive)] = true
	}

	return names
}

func sharedDiscoveryNoMatchesError(
	selector string,
	authRequired []accountAuthRequirement,
	degraded []accountDegradedNotice,
) error {
	var buf strings.Builder

	if len(authRequired) > 0 {
		if err := printAccountAuthRequirementsText(&buf, authRequired); err != nil {
			return fmt.Errorf("render auth-required shared discovery error: %w", err)
		}
		_, _ = buf.WriteString("\n")
	}

	if len(degraded) > 0 {
		if err := printAccountDegradedText(&buf, "Accounts with degraded shared discovery:", degraded); err != nil {
			return fmt.Errorf("render degraded shared discovery error: %w", err)
		}
		_, _ = buf.WriteString("\n")
	}

	_, _ = fmt.Fprintf(
		&buf,
		"no shared folders matching %q found — Graph shared discovery also checks external shares, "+
			"but Microsoft can still omit some cross-org items; if you have the original share URL, "+
			"run 'onedrive-go drive add <share-url>' to bypass discovery, or use 'onedrive-go shared' "+
			"or 'onedrive-go drive list' to confirm what the API exposed",
		selector,
	)

	return errors.New(strings.TrimSpace(buf.String()))
}

// addSharedDriveByName searches discovered shared folders for a match against
// the given search term (case-insensitive substring match against folder name
// and derived display name). Single match -> add. Multiple -> show list.
func addSharedDriveByName(
	ctx context.Context,
	cc *CLIContext,
	selector string,
) (driveAddResult, error) {
	logger := cc.Logger
	cfg, err := config.LoadOrDefault(cc.CfgPath, logger)
	if err != nil {
		return driveAddResult{}, fmt.Errorf("loading config: %w", err)
	}

	stored, err := config.LoadCatalog()
	if err != nil {
		return driveAddResult{}, fmt.Errorf("loading catalog: %w", err)
	}

	discovery, err := discoverSelectedSharedTargets(ctx, cc, "search shared folders of")
	if err != nil {
		return driveAddResult{}, err
	}
	matches := searchSharedDrives(selector, projectSharedFolders(cfg, stored, discovery.Targets))

	logger.Debug("shared folders matched by name", "shared_items", len(discovery.Targets), "matches", len(matches))

	switch len(matches) {
	case 0:
		return driveAddResult{}, sharedDiscoveryNoMatchesError(selector, discovery.AccountsRequiringAuth, discovery.AccountsDegraded)

	case 1:
		match := &matches[0]

		return addSharedDrive(ctx, cc, &sharedTarget{
			ID: match.target.ID, Account: match.target.Account, Email: match.target.AccountEmail,
		}, match.displayName)

	default:
		if err := writef(cc.Status(), "Multiple shared folders match %q — be more specific:\n\n", selector); err != nil {
			return driveAddResult{}, err
		}

		for i := range matches {
			ownerInfo := ""
			if matches[i].target.SharedByEmail != "" {
				ownerInfo = fmt.Sprintf(" (shared by %s)", matches[i].target.SharedByEmail)
			}

			if err := writef(
				cc.Status(),
				"  %d. %s%s [via %s]\n     %s\n",
				i+1,
				matches[i].displayName,
				ownerInfo,
				matches[i].target.AccountEmail,
				matches[i].target.ID.String(),
			); err != nil {
				return driveAddResult{}, err
			}
		}

		// Nothing was added, so this is a failure for scripts, and the list
		// is guidance rather than the command's result: stderr.
		if err := writeln(cc.Status(), "\nRun 'onedrive-go drive add <canonical-id>' to add a specific drive."); err != nil {
			return driveAddResult{}, err
		}

		// Two or more match here, so the verb stays plural.
		return driveAddResult{}, fmt.Errorf("%s match %q; nothing was added", humanunit.Count(len(matches), "shared folder"), selector)
	}
}

// searchSharedDrives filters discovered shared folders against the user query.
func searchSharedDrives(selector string, folders []sharedFolderInfo) []sharedFolderInfo {
	lowerSelector := strings.ToLower(selector)
	var matches []sharedFolderInfo

	for i := range folders {
		if !strings.Contains(strings.ToLower(folders[i].target.Name), lowerSelector) &&
			!strings.Contains(strings.ToLower(folders[i].displayName), lowerSelector) {
			continue
		}

		matches = append(matches, folders[i])
	}

	return matches
}
