package cli

import (
	"context"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// Drive state constants for status and drive list display.
const (
	driveStateReady       = "up_to_date"
	driveStateSyncing     = "syncing"
	driveStatePending     = "pending"
	driveStatePaused      = "paused"
	driveStateIssues      = "issues"
	driveStateUnavailable = "unavailable"
	driveStateNotSynced   = "not_synced"

	// syncStateUnreadableReason is the state_reason of a configured drive
	// whose state database exists but cannot be checked or read; the drive
	// is "unavailable", not "up to date" with zero files.
	syncStateUnreadableReason = "sync_state_unreadable"
	syncStateUnreadableDetail = "Cannot read the sync state for this drive."
	syncStateUnreadableAction = "Check that the data directory and its state database are readable, " +
		"then run 'onedrive-go status' again."

	// storeVersionOlder and storeVersionNewer are syncStateInfo.StoreVersion:
	// which side of this version's store generation wrote the state DB
	// (R-2.5.9).
	storeVersionOlder = "older"
	storeVersionNewer = "newer"

	// A state DB an older version wrote is rebuilt by the next sync, so the
	// drive is not synced yet rather than unavailable.
	syncStateFromOlderVersionReason = "sync_state_from_older_version"
	syncStateFromOlderVersionDetail = "The sync state was written by an older version of onedrive-go."
	syncStateFromOlderVersionAction = "Nothing to do: the next sync rebuilds it from your files and OneDrive, " +
		"and deletes nothing."
	// A state DB a newer version wrote is that version's to read.
	syncStateFromNewerVersionReason = "sync_state_from_newer_version"
	syncStateFromNewerVersionDetail = "The sync state was written by a newer version of onedrive-go."
	syncStateFromNewerVersionAction = "Run the newer onedrive-go that wrote it."

	// driveStateLabelSyncing is the display word for an active sync, shared by
	// status and the sync console.
	driveStateLabelSyncing = "Syncing"
	syncDirNotSet          = "(not set)"
)

const (
	statusDriveKindPersonalOneDrive = "personal_onedrive"
	statusDriveKindBusinessOneDrive = "business_onedrive"
	statusDriveKindSharePoint       = "sharepoint_library"
	statusDriveKindSharedFolder     = "shared_folder"
	statusDriveKindGeneric          = "drive"
	statusDriveNameSharedFolder     = "Shared folder"
)

// statusAccount is one account's row: its configured drives, under its
// address. A personal and a work or school account at one address are two
// rows.
type statusAccount struct {
	// AccountKey names the account the row is for (accountViewKey). JSON
	// must not show it (R-3.1.6: it is the canonical ID); the live overlay
	// finds the row's answer by it.
	AccountKey     string                `json:"-"`
	Email          string                `json:"email"`
	DisplayName    string                `json:"display_name,omitempty"`
	OrgName        string                `json:"org_name,omitempty"`
	SignInRequired *statusSignInRequired `json:"sign_in_required,omitempty"`
	Drives         []statusDrive         `json:"drives"`

	DriveType      string `json:"-"`
	UserID         string `json:"-"`
	AuthState      string `json:"-"`
	AuthReason     string `json:"-"`
	AuthAction     string `json:"-"`
	DegradedReason string `json:"-"`
	DegradedAction string `json:"-"`
}

type statusSignInRequired struct {
	Reason string `json:"reason"`
	Action string `json:"action"`
}

type statusStorage struct {
	UsedBytes  int64  `json:"used_bytes"`
	TotalBytes int64  `json:"total_bytes,omitempty"`
	Used       string `json:"used"`
	Total      string `json:"total,omitempty"`
}

// statusDrive holds status information for one configured drive or shared
// folder shortcut. Every field holds one fact; the builder fills it, the
// overlays update it, and the printers only read it.
type statusDrive struct {
	// InternalID is the drive's mount ID (a configured drive's canonical ID,
	// or a shortcut child's mount ID). Status JSON must not show it
	// (R-3.1.6); the live, runtime and perf overlays read it to find the
	// drive's storage, engine and perf snapshot.
	InternalID string `json:"-"`
	// NamespaceID is the parent drive's canonical ID for a shortcut child,
	// empty for a configured drive. JSON must not show it (R-3.1.6); the
	// text printer reads it to say the folder is managed through its parent.
	NamespaceID string `json:"-"`
	// MountRef is the only identity published in status JSON. R-3.1.6 keeps
	// canonical, mount, namespace and remote drive IDs out of the public
	// surface because they carry the account email and, for shortcut children,
	// the remote drive and item IDs. The ref is an opaque digest: stable across
	// runs so a consumer can follow one mount, and revealing none of that.
	MountRef string         `json:"mount_ref"`
	Kind     string         `json:"kind"`
	Name     string         `json:"name"`
	Folder   string         `json:"folder"`
	State    string         `json:"state"`
	Storage  *statusStorage `json:"storage,omitempty"`
	// StateReason, IssueClass and RecoveryClass are stable machine tokens.
	// StateDetail and RecoveryAction are the plain sentences a person reads.
	// StateDebugDetail is the raw diagnostic behind the state (an error
	// chain, for example); it is filled only under --verbose or --debug.
	StateReason            string         `json:"state_reason,omitempty"`
	IssueClass             string         `json:"issue_class,omitempty"`
	StateDetail            string         `json:"state_detail,omitempty"`
	StateDebugDetail       string         `json:"state_debug_detail,omitempty"`
	ProtectedCurrentPath   string         `json:"protected_current_path,omitempty"`
	ProtectedReservedPaths []string       `json:"protected_reserved_paths,omitempty"`
	RecoveryClass          string         `json:"recovery_class,omitempty"`
	RecoveryAction         string         `json:"recovery_action,omitempty"`
	AutoRetry              *bool          `json:"auto_retry,omitempty"`
	WaitingReplacement     string         `json:"waiting_replacement,omitempty"`
	RuntimeOwner           string         `json:"-"`
	RuntimeState           string         `json:"-"`
	SyncState              *syncStateInfo `json:"sync_state,omitempty"`
	SharedFolders          []statusDrive  `json:"shared_folders,omitempty"`
	// StateLabel is the plain status label for a State that is a lifecycle
	// token (a shared folder's state) rather than one of the drive states.
	StateLabel string `json:"-"`
}

// syncStateInfo holds the per-drive sync status payload rendered by `status`.
type syncStateInfo struct {
	// ReadError is set when the drive's state database could not be checked
	// or read; the counts below are then unknown, not zero.
	ReadError string `json:"read_error,omitempty"`
	// StoreVersion is storeVersionOlder or storeVersionNewer when another
	// onedrive-go version wrote the state database; the counts below are then
	// unknown, not zero.
	StoreVersion   string                `json:"store_version,omitempty"`
	FileCount      int                   `json:"file_count"`
	ConditionCount int                   `json:"issue_count,omitempty"`
	RemoteDrift    int                   `json:"remote_changes,omitempty"`
	LocalDrift     int                   `json:"local_changes,omitempty"`
	Retrying       int                   `json:"retrying"`
	RetryingPaths  []string              `json:"retrying_paths,omitempty"`
	Conditions     []statusConditionJSON `json:"issues,omitempty"`
	ExamplesLimit  int                   `json:"examples_limit,omitempty"`
	Verbose        bool                  `json:"verbose,omitempty"`
	// NeverSynced is a state database that has not completed a sync yet
	// (no delta cursor, empty baseline): its zero counts mean "unknown".
	NeverSynced           bool           `json:"never_synced,omitempty"`
	Perf                  *perf.Snapshot `json:"perf,omitempty"`
	PerfUnavailableReason string         `json:"perf_unavailable_reason,omitempty"`
}

// statusSummary aggregates health info across displayed drives and shared folders.
type statusSummary struct {
	TotalDrives           int    `json:"total_drives"`
	TotalSharedFolders    int    `json:"total_shared_folders,omitempty"`
	Ready                 int    `json:"up_to_date,omitempty"`
	Syncing               int    `json:"syncing,omitempty"`
	Pending               int    `json:"pending,omitempty"`
	Paused                int    `json:"paused,omitempty"`
	Issues                int    `json:"with_issues,omitempty"`
	Unavailable           int    `json:"unavailable,omitempty"`
	AccountsRequiringAuth int    `json:"accounts_requiring_sign_in,omitempty"`
	TotalConditions       int    `json:"total_issues,omitempty"`
	TotalRemoteDrift      int    `json:"total_remote_changes,omitempty"`
	TotalLocalDrift       int    `json:"total_local_changes,omitempty"`
	TotalRetrying         int    `json:"total_retrying,omitempty"`
	RuntimeOwner          string `json:"runtime_owner,omitempty"`
	RuntimeActiveDrives   int    `json:"runtime_active_drives,omitempty"`
}

// statusOutput wraps the full status response for JSON output.
type statusOutput struct {
	Accounts []statusAccount `json:"accounts"`
	Summary  statusSummary   `json:"summary"`
}

func runStatusCommand(ctx context.Context, cc *CLIContext, showPerf bool) error {
	logger := cc.Logger
	snapshot, err := loadAccountViewSnapshot(ctx, cc)
	if err != nil {
		return err
	}

	if len(snapshot.Accounts) == 0 && len(snapshot.Config.Drives) == 0 {
		return writeStatusEmpty(cc, "No accounts configured. Run 'onedrive-go login' to get started.")
	}

	target, selected, err := cc.selectedAccount(snapshot.Stored, "show")
	if err != nil {
		return err
	}
	account := target.orNone(selected)
	filteredSnapshot, err := filterStatusSnapshot(snapshot, account, cc.Flags.Drive, logger)
	if err != nil {
		return err
	}
	if len(filteredSnapshot.Accounts) == 0 && len(filteredSnapshot.Config.Drives) == 0 {
		if cc.Flags.Account != "" {
			return writeStatusEmpty(cc, "No matching accounts selected.")
		}
		if len(cc.Flags.Drive) > 0 {
			return writeStatusEmpty(cc, "No matching drives selected.")
		}
		return writeStatusEmpty(cc, "No accounts configured. Run 'onedrive-go login' to get started.")
	}

	accounts := statusAccounts(ctx, cc, filteredSnapshot)
	liveOverlayLoader := cc.seams.statusLiveOverlay
	if liveOverlayLoader == nil {
		liveOverlayLoader = loadStatusLiveOverlay
	}
	liveOverlays := liveOverlayLoader(ctx, cc, filteredSnapshot)
	applyStatusLiveOverlay(accounts, liveOverlays)
	printStatusLiveNotes(cc, accounts, liveOverlays)
	// One probe of the control socket feeds both overlays: a watch too busy
	// to answer costs one probe timeout, not one per overlay.
	probe, probeErr := probeControlOwner(ctx, cc.Logger)
	runtimeOverlay := loadStatusRuntimeOverlay(ctx, probe, probeErr)
	applyStatusRuntimeOverlay(accounts, runtimeOverlay)
	if runtimeOverlay.unavailableNote != "" {
		// stderr, so --json output stays one document.
		cc.Statusf("%s", runtimeOverlay.unavailableNote)
	}
	applyStatusPerfOverlay(accounts, loadStatusPerfOverlay(ctx, showPerf, probe, probeErr))
	logStatusAnswer(accounts, logger)
	if !cc.Flags.Verbose && !cc.Flags.Debug {
		dropStatusDebugDetail(accounts)
	}
	if cc.Flags.JSON {
		return printStatusJSON(cc.Output(), accounts)
	}

	return printStatusText(cc.Output(), accounts)
}

// logStatusAnswer records the state status shows for each drive.
func logStatusAnswer(accounts []statusAccount, logger *slog.Logger) {
	for i := range accounts {
		account := &accounts[i]
		logger.Debug("status: account",
			"account", account.Email, "auth_state", account.AuthState, "auth_reason", account.AuthReason,
			"degraded_reason", account.DegradedReason, "drives", len(account.Drives))
		for j := range account.Drives {
			drive := &account.Drives[j]
			logger.Debug("status: drive",
				"drive", drive.InternalID, "state", drive.State, "state_reason", drive.StateReason,
				"runtime_owner", drive.RuntimeOwner, "runtime_state", drive.RuntimeState,
				"shared_folders", len(drive.SharedFolders))
		}
	}
}

// dropStatusDebugDetail removes the raw diagnostics behind each state, which
// status shows only under --verbose or --debug: the plain reason and action
// are the default output (docs/reference/cli-output-guidelines.md 5).
func dropStatusDebugDetail(accounts []statusAccount) {
	for i := range accounts {
		dropStatusDriveDebugDetail(accounts[i].Drives)
	}
}

func dropStatusDriveDebugDetail(drives []statusDrive) {
	for i := range drives {
		drives[i].StateDebugDetail = ""
		dropStatusDriveDebugDetail(drives[i].SharedFolders)
	}
}

// writeStatusEmpty reports that status has nothing to show: the sentence for
// people, or an empty status document under --json so stdout stays JSON.
func writeStatusEmpty(cc *CLIContext, message string) error {
	if cc.Flags.JSON {
		return printStatusJSON(cc.Output(), []statusAccount{})
	}

	return writeln(cc.Output(), message)
}

// filterStatusSnapshot narrows the snapshot to the account --account names
// (nil for none) and the drives --drive names; given both, they intersect.
func filterStatusSnapshot(
	snapshot accountViewSnapshot,
	account *accountTarget,
	selectors []string,
	logger *slog.Logger,
) (accountViewSnapshot, error) {
	if account == nil && len(selectors) == 0 {
		return snapshot, nil
	}

	filtered := *snapshot.Config
	filtered.Drives = make(map[driveid.CanonicalID]config.Drive)

	includeDrive := func(cid driveid.CanonicalID) bool {
		return account == nil || account.includesDrive(cid, snapshot.Stored)
	}
	// Without --account, the accounts shown are the addresses of the drives
	// selected.
	selectedEmails := make(map[string]struct{})
	if len(selectors) > 0 {
		selectedDrives, err := config.ResolveDrives(snapshot.Config, selectors, true, logger)
		if err != nil {
			return accountViewSnapshot{}, fmt.Errorf("resolving status drive selectors: %w", err)
		}
		for i := range selectedDrives {
			cid := selectedDrives[i].CanonicalID
			if includeDrive(cid) {
				filtered.Drives[cid] = snapshot.Config.Drives[cid]
				selectedEmails[cid.Email()] = struct{}{}
			}
		}
	} else {
		for cid := range snapshot.Config.Drives {
			if includeDrive(cid) {
				filtered.Drives[cid] = snapshot.Config.Drives[cid]
			}
		}
	}

	return accountViewSnapshot{
		Config:        &filtered,
		Stored:        snapshot.Stored,
		ShortcutRoots: filterShortcutRootSnapshots(snapshot.ShortcutRoots, filtered.Drives),
		Accounts:      filterSnapshotAccounts(snapshot.Accounts, account, selectedEmails),
	}, nil
}

// filterSnapshotAccounts keeps the views of the named account, or, without
// one, those at the selected drives' addresses.
func filterSnapshotAccounts(
	accounts []accountView,
	account *accountTarget,
	selectedEmails map[string]struct{},
) []accountView {
	filteredAccounts := make([]accountView, 0, len(accounts))
	for i := range accounts {
		var keep bool
		if account != nil {
			keep = account.includesView(&accounts[i])
		} else {
			_, keep = selectedEmails[accounts[i].Email]
		}
		if keep {
			filteredAccounts = append(filteredAccounts, accounts[i])
		}
	}

	return filteredAccounts
}

func filterShortcutRootSnapshots(
	roots map[driveid.CanonicalID][]syncshortcut.ShortcutRootStatusView,
	drives map[driveid.CanonicalID]config.Drive,
) map[driveid.CanonicalID][]syncshortcut.ShortcutRootStatusView {
	filtered := make(map[driveid.CanonicalID][]syncshortcut.ShortcutRootStatusView)
	for cid := range drives {
		if records, ok := roots[cid]; ok {
			filtered[cid] = append([]syncshortcut.ShortcutRootStatusView(nil), records...)
		}
	}
	return filtered
}

// syncStateQuerier abstracts querying per-mount sync state from state DBs.
// Enables testing without real SQLite databases on disk.
type syncStateQuerier interface {
	// QuerySyncState reads the sync state of the store at statePath, whose
	// root is root; filter is the drive's sync scope, so remote changes
	// outside it are not counted (R-2.10.48).
	QuerySyncState(
		ctx context.Context, statePath string, root statusStoreRoot, filter syncdomain.ContentFilterConfig,
	) *syncStateInfo
}

// liveSyncStateQuerier queries per-mount sync state from real state DBs.
type liveSyncStateQuerier struct {
	logger        *slog.Logger
	verbose       bool
	examplesLimit int
}

func (q *liveSyncStateQuerier) QuerySyncState(
	ctx context.Context, statePath string, root statusStoreRoot, filter syncdomain.ContentFilterConfig,
) *syncStateInfo {
	return querySyncStateWithOptions(ctx, statePath, q.logger, root, filter, q.verbose, q.examplesLimit)
}

type childMountStatusInput struct {
	ParentID driveid.CanonicalID
	Root     syncshortcut.ShortcutRootStatusView
}

func buildStatusAccountsFromViews(
	ctx context.Context,
	cfg *config.Config,
	shortcutRoots map[driveid.CanonicalID][]syncshortcut.ShortcutRootStatusView,
	views []accountView,
	syncQ syncStateQuerier,
) []statusAccount {
	childrenByParent := groupChildMountsByParent(shortcutRoots)
	accounts := make([]statusAccount, 0, len(views))

	for i := range views {
		view := views[i]
		driveIDs := append([]driveid.CanonicalID(nil), view.ConfiguredDriveIDs...)
		sort.Slice(driveIDs, func(i, j int) bool { return driveIDs[i].String() < driveIDs[j].String() })
		acct := statusAccount{
			AccountKey:  accountViewKey(&view),
			Email:       view.Email,
			DriveType:   view.DriveType,
			AuthState:   view.AuthHealth.State,
			AuthReason:  string(view.AuthHealth.Reason),
			AuthAction:  view.AuthHealth.Action,
			DisplayName: view.DisplayName,
			OrgName:     view.OrgName,
			Drives:      make([]statusDrive, 0, len(driveIDs)),
		}
		setAccountSignInRequired(&acct)

		for _, cid := range driveIDs {
			d := cfg.Drives[cid]
			drive := buildConfiguredStatusDrive(ctx, cfg, cid, &d, &acct, syncQ)
			children := childrenByParent[cid]
			for childIndex := range children {
				childDrive := buildChildStatusDrive(
					ctx,
					&d,
					&children[childIndex],
					syncQ,
				)
				drive.SharedFolders = append(drive.SharedFolders, childDrive)
			}
			acct.Drives = append(acct.Drives, drive)
		}

		accounts = append(accounts, acct)
	}

	return accounts
}

// readAccountMeta reads display name and org name from catalog account fields.
func readAccountMeta(account string, driveIDs []driveid.CanonicalID, logger *slog.Logger) (displayName, orgName string) {
	tokenID := canonicalIDForToken(account, driveIDs)
	if tokenID.IsZero() {
		fallbackID, err := findTokenFallback(account, logger)
		if err != nil {
			// Names are decoration: the account's auth row reports the
			// unreadable token (inspectSavedLogin), so this only falls
			// back to the catalog's default naming.
			logger.Debug("account names: cannot check for a token file", "account", account, "error", err)
		}
		tokenID = fallbackID
	}

	orgName, displayName = config.ResolveAccountNames(tokenID, logger)
	return displayName, orgName
}

func readAccountDisplayName(account string, driveIDs []driveid.CanonicalID, logger *slog.Logger) string {
	displayName, _ := readAccountMeta(account, driveIDs, logger)
	return displayName
}

// driveState returns the human-readable state for a drive based on its
// paused flag only. Auth health is shown at the account level.
func driveState(d *config.Drive) string {
	if d.IsPaused(time.Now()) {
		return driveStatePaused
	}

	return driveStateReady
}

func setAccountSignInRequired(acct *statusAccount) {
	if acct == nil || acct.AuthState != authStateAuthenticationNeeded {
		return
	}

	acct.SignInRequired = &statusSignInRequired{
		Reason: authReasonText(authstate.Reason(acct.AuthReason)),
		Action: acct.AuthAction,
	}
}

func statusDriveKind(cid driveid.CanonicalID) string {
	switch {
	case cid.IsPersonal():
		return statusDriveKindPersonalOneDrive
	case cid.IsBusiness():
		return statusDriveKindBusinessOneDrive
	case cid.IsSharePoint():
		return statusDriveKindSharePoint
	case cid.IsShared():
		return statusDriveKindSharedFolder
	default:
		return statusDriveKindGeneric
	}
}

func statusConfiguredDriveName(cid driveid.CanonicalID, drive *config.Drive, acct *statusAccount) string {
	switch {
	case cid.IsPersonal():
		return possessive(accountDisplayNameForDrive(acct, cid.Email())) + " personal OneDrive"
	case cid.IsBusiness():
		if acct != nil && acct.OrgName != "" {
			return "OneDrive - " + acct.OrgName
		}
		return accountDisplayNameForDrive(acct, cid.Email()) + "'s work OneDrive"
	case cid.IsSharePoint():
		if drive != nil && drive.DisplayName != "" {
			return drive.DisplayName
		}
		return config.DefaultDisplayName(cid)
	case cid.IsShared():
		if drive != nil && drive.Owner != "" {
			return drive.Owner
		}
		if drive != nil && drive.DisplayName != "" {
			return drive.DisplayName
		}
		return statusDriveNameSharedFolder
	default:
		if drive != nil && drive.DisplayName != "" {
			return drive.DisplayName
		}
		return config.DefaultDisplayName(cid)
	}
}

func accountDisplayNameForDrive(acct *statusAccount, fallback string) string {
	if acct != nil && acct.DisplayName != "" {
		return acct.DisplayName
	}
	if fallback != "" {
		return fallback
	}
	return "This account"
}

func possessive(name string) string {
	if name == "" {
		return "This account's"
	}
	if strings.HasSuffix(name, "s") || strings.HasSuffix(name, "S") {
		return name + "'"
	}
	return name + "'s"
}

func finalizeStatusDriveState(drive *statusDrive) {
	if drive == nil || drive.State == driveStatePaused || drive.State == driveStateUnavailable {
		return
	}
	if drive.SyncState == nil {
		return
	}
	if markStatusDriveSyncStateProblem(drive, "") {
		return
	}
	if drive.SyncState.NeverSynced {
		// A store with no committed observation and an empty baseline (right
		// after a reset) knows nothing yet: zero drift is not "up to date".
		// A running watch is bootstrapping it; otherwise a sync is due.
		if drive.RuntimeState == statusRuntimeStateActive {
			drive.State = driveStateSyncing
		} else {
			drive.State = driveStateNotSynced
		}
		return
	}
	if drive.SyncState.ConditionCount > 0 {
		drive.State = driveStateIssues
		return
	}
	// Local drift is work the engine still owes (a plan, an upload, a local
	// delete): a drive is not up to date while local_state and baseline
	// disagree (R-2.10.50).
	converging := drive.SyncState.RemoteDrift > 0 || drive.SyncState.LocalDrift > 0 || drive.SyncState.Retrying > 0
	if drive.RuntimeState == statusRuntimeStateActive && converging {
		drive.State = driveStateSyncing
		return
	}
	if converging {
		drive.State = driveStatePending
	}
}

// markStatusDriveSyncStateProblem renders a drive whose sync state could not
// be used and reports whether it did. A state DB another version wrote is
// named for that version: an older one is not synced yet (the next sync
// rebuilds it), a newer one is unavailable, and resetCommand, when set, is
// offered after the newer version. Any other read failure is unavailable,
// with the plain reason and the raw error as the debug detail, so an
// unreadable data directory never reads as "up to date".
func markStatusDriveSyncStateProblem(drive *statusDrive, resetCommand string) bool {
	syncState := drive.SyncState
	if syncState == nil {
		return false
	}

	switch {
	case syncState.StoreVersion == storeVersionOlder:
		drive.State = driveStateNotSynced
		drive.StateReason = syncStateFromOlderVersionReason
		drive.StateDetail = syncStateFromOlderVersionDetail
		drive.RecoveryAction = syncStateFromOlderVersionAction
	case syncState.StoreVersion == storeVersionNewer:
		drive.State = driveStateUnavailable
		drive.StateReason = syncStateFromNewerVersionReason
		drive.StateDetail = syncStateFromNewerVersionDetail
		drive.RecoveryAction = syncStateFromNewerVersionAction
		if resetCommand != "" {
			drive.RecoveryAction += " To start this drive's sync state over with this version instead, run '" +
				resetCommand + "'."
		}
	case syncState.ReadError != "":
		drive.State = driveStateUnavailable
		drive.StateReason = syncStateUnreadableReason
		drive.StateDetail = syncStateUnreadableDetail
		drive.StateDebugDetail = syncState.ReadError
		drive.RecoveryAction = syncStateUnreadableAction
	default:
		return false
	}

	return true
}

func groupChildMountsByParent(
	shortcutRoots map[driveid.CanonicalID][]syncshortcut.ShortcutRootStatusView,
) map[driveid.CanonicalID][]childMountStatusInput {
	grouped := make(map[driveid.CanonicalID][]childMountStatusInput)
	if shortcutRoots == nil {
		return grouped
	}

	for parentID, roots := range shortcutRoots {
		for i := range roots {
			grouped[parentID] = append(grouped[parentID], childMountStatusInput{
				ParentID: parentID,
				Root:     roots[i],
			})
		}
	}

	for parentID := range grouped {
		sort.Slice(grouped[parentID], func(i, j int) bool {
			if grouped[parentID][i].Root.SortPath == grouped[parentID][j].Root.SortPath {
				return grouped[parentID][i].Root.MountID < grouped[parentID][j].Root.MountID
			}

			return grouped[parentID][i].Root.SortPath < grouped[parentID][j].Root.SortPath
		})
	}

	return grouped
}

func buildConfiguredStatusDrive(
	ctx context.Context,
	cfg *config.Config,
	cid driveid.CanonicalID,
	drive *config.Drive,
	acct *statusAccount,
	syncQ syncStateQuerier,
) statusDrive {
	if drive == nil {
		return statusDrive{}
	}

	state, syncState := configuredDriveState(ctx, cid, drive, syncQ)
	status := statusDrive{
		InternalID: cid.String(),
		Kind:       statusDriveKind(cid),
		Name:       statusConfiguredDriveName(cid, drive, acct),
		Folder:     config.EffectiveSyncDir(cfg, cid, drive.SyncDir, slog.New(slog.DiscardHandler)),
		State:      state,
		SyncState:  syncState,
		MountRef:   config.MountRef(cid.String()),
	}
	markStatusDriveSyncStateProblem(&status, syncStateResetCommand(cid))

	return status
}

// configuredDriveState is the one derivation of a configured drive's state,
// shared by status and drive list so they never disagree: paused, else not
// synced when there is no state database (it has never synced here, so "up to
// date" would be false), then refined by what the state database records
// (issues, pending) through finalizeStatusDriveState. It also returns the
// sync state it read, for status to render.
func configuredDriveState(
	ctx context.Context,
	cid driveid.CanonicalID,
	drive *config.Drive,
	syncQ syncStateQuerier,
) (string, *syncStateInfo) {
	state, checkErr := configuredDriveListState(cid, drive.IsPaused(time.Now()))
	if checkErr != nil {
		// The state database cannot be checked: the drive is unavailable
		// (finalizeStatusDriveState, from the sync state's ReadError), and
		// the querier reports the same failure once at Warn.
		state = driveStateNotSynced
	}
	probe := statusDrive{State: state}
	if syncQ != nil {
		probe.SyncState = syncQ.QuerySyncState(
			ctx, config.DriveStatePath(cid), statusStoreRootDrive, contentFilterConfigFor(&drive.DriveFilterConfig),
		)
	}
	if checkErr != nil {
		if probe.SyncState == nil {
			probe.SyncState = &syncStateInfo{}
		}
		if probe.SyncState.ReadError == "" {
			probe.SyncState.ReadError = checkErr.Error()
		}
	}
	finalizeStatusDriveState(&probe)

	return probe.State, probe.SyncState
}

func buildChildStatusDrive(
	ctx context.Context,
	parentDrive *config.Drive,
	child *childMountStatusInput,
	syncQ syncStateQuerier,
) statusDrive {
	if child == nil {
		return statusDrive{}
	}
	root := child.Root
	metadata := root.Metadata
	state := driveState(parentDrive)
	if metadata.DisplayState != "" {
		state = metadata.DisplayState
	}

	name := root.DisplayName
	if name == "" {
		name = statusDriveNameSharedFolder
	}
	status := statusDrive{
		InternalID:       root.MountID,
		NamespaceID:      child.ParentID.String(),
		Kind:             statusDriveKindSharedFolder,
		Name:             name,
		Folder:           root.DisplayLocalRoot,
		State:            state,
		StateLabel:       metadata.StatusLabel,
		StateReason:      metadata.StateReason,
		IssueClass:       string(metadata.IssueClass),
		StateDetail:      root.Reason,
		StateDebugDetail: root.Detail,
		RecoveryClass:    string(metadata.RecoveryClass),
		RecoveryAction:   metadata.RecoveryAction,
		MountRef:         config.MountRef(root.MountID),
	}
	status.WaitingReplacement = root.WaitingReplacementPath
	if metadata.ProtectsPath {
		status.ProtectedCurrentPath = root.ProtectedCurrentLocalRoot
		status.ProtectedReservedPaths = root.ProtectedReservedLocalRoots
	}
	if metadata.DisplayState != "" {
		autoRetry := metadata.AutoRetry
		status.AutoRetry = &autoRetry
	}
	if syncQ != nil {
		// A shortcut root's store holds only its own subtree, so its whole
		// store is in scope, and its root is the shared folder's.
		status.SyncState = syncQ.QuerySyncState(
			ctx, config.MountStatePath(root.MountID), statusStoreRootSharedFolder, syncdomain.ContentFilterConfig{},
		)
	}
	finalizeStatusDriveState(&status)

	return status
}

func querySyncStateWithOptions(
	ctx context.Context,
	statePath string,
	logger *slog.Logger,
	root statusStoreRoot,
	filter syncdomain.ContentFilterConfig,
	verbose bool,
	examplesLimit int,
) *syncStateInfo {
	snapshot, err := readDriveStatusSnapshot(ctx, statePath, logger, filter)
	info := buildSyncStateInfo(&snapshot, root, verbose, examplesLimit)
	if storeVersion := storeVersionOf(err); storeVersion != "" {
		info.StoreVersion = storeVersion
	} else if err != nil {
		info.ReadError = err.Error()
	}
	return &info
}
