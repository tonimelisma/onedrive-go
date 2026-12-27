package cli

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"
	_ "modernc.org/sqlite"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
	"github.com/tonimelisma/onedrive-go/internal/tokenfile"
)

// statusAccountView is what buildAccountViews makes of an account that has
// one configured drive, its own, and a usable saved login: the input status
// projects into its account row.
func statusAccountView(displayName string, cid driveid.CanonicalID) accountView {
	return accountView{
		AccountCanonicalID: cid,
		Email:              emailForTest(cid),
		DriveType:          cid.DriveType(),
		DisplayName:        displayName,
		ConfiguredDriveIDs: []driveid.CanonicalID{cid},
	}
}

// statusAccountsThroughViews builds status accounts the way status does:
// account views from the config and the catalog on disk, then the status
// projection of each view, with no sync state behind the drives.
func statusAccountsThroughViews(t *testing.T, cfg *config.Config) []statusAccount {
	t.Helper()

	stored, err := config.LoadCatalog()
	require.NoError(t, err)
	views, err := buildAccountViews(cfg, stored, slog.New(slog.DiscardHandler))
	require.NoError(t, err)

	return buildStatusAccountsFromViews(t.Context(), cfg, stored, nil, views, &mockSyncStateQuerier{})
}

// seedConfiguredStatusDrives records every configured drive and the account
// that owns it in the catalog, as login and drive add do. A SharePoint
// library's owner is the work or school account it names, a shared folder's the
// personal one.
func seedConfiguredStatusDrives(t *testing.T, cfg *config.Config) {
	t.Helper()

	for cid := range cfg.Drives {
		owner := cid
		switch {
		case cid.IsSharePoint():
			owner = driveid.MustCanonicalID(driveid.DriveTypeBusiness + ":" + cid.AccountID())
		case cid.IsShared():
			owner = driveid.MustCanonicalID(driveid.DriveTypePersonal + ":" + cid.AccountID())
		}
		seedCatalogAccount(t, owner, nil)
		seedCatalogDrive(t, cid, nil)
	}
}

// queryLiveSyncState reads a state database through the querier status uses
// for a configured drive, with no content filter and default verbosity.
func queryLiveSyncState(ctx context.Context, statePath string, logger *slog.Logger) *syncStateInfo {
	querier := &liveSyncStateQuerier{logger: logger}

	return querier.QuerySyncState(ctx, statePath, statusStoreRootDrive, syncdomain.ContentFilterConfig{})
}

// mockSyncStateQuerier returns a fixed sync state for all drives.
type mockSyncStateQuerier struct {
	state *syncStateInfo
}

func (m *mockSyncStateQuerier) QuerySyncState(
	_ context.Context, _ string, _ statusStoreRoot, _ syncdomain.ContentFilterConfig,
) *syncStateInfo {
	return m.state
}

// seedObservationIssueForStatusTest stores one issue. A batch replaces every
// stored issue of the types it manages, so call it once per type on a store
// that holds none of that type yet, as every caller does.
func seedObservationIssueForStatusTest(
	t *testing.T,
	store *syncstore.SyncStore,
	issue *syncdomain.ObservationIssue,
) {
	t.Helper()

	require.NoError(t, store.ReconcileObservationFindings(
		t.Context(),
		&syncdomain.ObservationFindingsBatch{
			Issues:            []syncdomain.ObservationIssue{*issue},
			ManagedIssueTypes: []syncdomain.IssueType{issue.IssueType},
		},
	))
}

func testShortcutStatusChild(
	parentCID driveid.CanonicalID,
	state syncshortcut.ShortcutRootState,
) syncshortcut.ShortcutRootStatusView {
	record := testShortcutStatusRecord(parentCID, state)
	return testShortcutStatusChildFromRecord(parentCID, &record)
}

func testShortcutStatusRecord(
	parentCID driveid.CanonicalID,
	state syncshortcut.ShortcutRootState,
) syncshortcut.ShortcutRootRecord {
	return syncshortcut.ShortcutRootRecord{
		NamespaceID:       parentCID.String(),
		BindingItemID:     "binding-docs",
		RemoteDriveID:     driveid.New("remote-drive"),
		RemoteItemID:      "remote-root",
		RemoteIsFolder:    true,
		Online:            syncshortcut.Place{ParentItemID: "item-shortcuts", Name: "Docs"},
		LocalRootIdentity: &synctree.RootIdentity{Device: 1, Inode: 2},
		LocalPath:         "Shortcuts/Docs",
		State:             state,
	}
}

func testShortcutStatusChildFromRecord(
	parentCID driveid.CanonicalID,
	record *syncshortcut.ShortcutRootRecord,
) syncshortcut.ShortcutRootStatusView {
	return syncshortcut.ShortcutRootStatusViewsFromRecords(
		[]syncshortcut.ShortcutRootRecord{*record}, parentCID.String(), "/tmp/sync-root")[0]
}

// A shared folder's row names its folder also when the drive that holds it
// leaves sync_dir to the default.
//
// Validates: R-2.10.1
func TestLoadShortcutRootStatusSnapshots_NamesTheFolderUnderTheDefaultSyncDir(t *testing.T) {
	setTestDriveHome(t)
	cid := driveid.MustCanonicalID("personal:user-example-com")
	store, err := syncstore.NewSyncStore(t.Context(), config.DriveStatePath(cid), testDriveLogger(t))
	require.NoError(t, err)
	record := testShortcutStatusRecord(cid, syncshortcut.ShortcutRootStateActive)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{record}))
	require.NoError(t, store.Close(t.Context()))

	cfg := config.DefaultConfig()
	cfg.Drives[cid] = config.Drive{}
	views := loadShortcutRootStatusSnapshots(cfg, testDriveLogger(t))[cid]

	require.Len(t, views, 1)
	assert.Equal(t, "~/OneDrive/Shortcuts/Docs",
		views[0].DisplayLocalRoot)
}

func TestDriveState_Ready(t *testing.T) {
	d := &config.Drive{}
	assert.Equal(t, driveStateReady, driveState(d))
}

func TestDriveState_Paused(t *testing.T) {
	paused := true
	d := &config.Drive{Paused: &paused}
	assert.Equal(t, "paused", driveState(d))
}

// Validates: R-2.10.1
func TestBuildChildStatusDrive_InheritsParentPause(t *testing.T) {
	parentCID := driveid.MustCanonicalID("personal:alice-example-com")
	child := testShortcutStatusChild(parentCID, syncshortcut.ShortcutRootStateActive)
	paused := true
	mount := buildChildStatusDrive(
		t.Context(),
		parentCID,
		&config.Drive{SyncDir: "/tmp/sync-root", Paused: &paused},
		&child,
		&mockSyncStateQuerier{},
	)

	assert.Equal(t, driveStatePaused, mount.State)
}

// A shared folder that has no sync state yet has not synced, as a drive
// without one; one that cannot be reached keeps saying so.
//
// Validates: R-6.6.25
func TestBuildChildStatusDrive_WithoutSyncStateIsNotSyncedYet(t *testing.T) {
	setTestDriveHome(t)

	parentCID := driveid.MustCanonicalID("personal:alice-example-com")
	state := func(root syncshortcut.ShortcutRootState) string {
		child := testShortcutStatusChild(parentCID, root)
		drive := buildChildStatusDrive(t.Context(), parentCID, &config.Drive{SyncDir: "/tmp/sync-root"}, &child,
			&liveSyncStateQuerier{logger: slog.New(slog.DiscardHandler)})

		return drive.State
	}

	assert.Equal(t, driveStateNotSynced, state(syncshortcut.ShortcutRootStateActive))
	assert.Equal(t, string(syncshortcut.ShortcutRootStateTargetUnavailable),
		state(syncshortcut.ShortcutRootStateTargetUnavailable))
}

type shortcutStatusLifecycleCase struct {
	name         string
	state        syncshortcut.ShortcutRootState
	displayState string
	reason       string
	detail       string
	action       string
	autoRetry    *bool
}

func shortcutStatusLifecycleCases() []shortcutStatusLifecycleCase {
	cases := []shortcutStatusLifecycleCase{
		{
			name:         "active",
			state:        syncshortcut.ShortcutRootStateActive,
			displayState: driveStateReady,
		},
		{
			name:         "target_unavailable",
			state:        syncshortcut.ShortcutRootStateTargetUnavailable,
			displayState: string(syncshortcut.ShortcutRootStateTargetUnavailable),
			reason:       string(syncshortcut.ShortcutRootStateTargetUnavailable),
			detail:       "OneDrive can't open this shared folder; it may have been unshared, moved or deleted.",
			action:       "Ask the owner to share it with you again, or remove the shortcut from your OneDrive.",
			autoRetry:    boolPtr(true),
		},
		{
			name:         "waiting",
			state:        syncshortcut.ShortcutRootStateWaiting,
			displayState: string(syncshortcut.ShortcutRootStateWaiting),
			reason:       string(syncshortcut.ShortcutRootStateWaiting),
			detail:       "This shared folder waits for its place.",
			action:       "If this lasts, move or rename what is in the way.",
			autoRetry:    boolPtr(true),
		},
	}
	return append(cases, shortcutStatusRemovalLifecycleCases()...)
}

func shortcutStatusRemovalLifecycleCases() []shortcutStatusLifecycleCase {
	return []shortcutStatusLifecycleCase{
		{
			name:         "removed_final_drain",
			state:        syncshortcut.ShortcutRootStateRemovedFinalDrain,
			displayState: string(syncshortcut.ShortcutRootStateRemovedFinalDrain),
			reason:       string(syncshortcut.ShortcutRootStateRemovedFinalDrain),
			detail:       "This shared folder was removed from your OneDrive. Its last local changes are syncing before the local copy is removed.",
			action:       "Restore access to the shared folder, or delete its local folder to discard changes that have not synced.",
			autoRetry:    boolPtr(true),
		},
		{
			name:         "removed_release_pending",
			state:        syncshortcut.ShortcutRootStateRemovedReleasePending,
			displayState: string(syncshortcut.ShortcutRootStateRemovedReleasePending),
			reason:       string(syncshortcut.ShortcutRootStateRemovedReleasePending),
			detail:       "This shared folder was removed. Its last changes have synced; its local copy is being removed.",
			autoRetry:    boolPtr(true),
		},
		{
			name:         "removed_child_cleanup_pending",
			state:        syncshortcut.ShortcutRootStateRemovedChildCleanupPending,
			displayState: string(syncshortcut.ShortcutRootStateRemovedChildCleanupPending),
			reason:       string(syncshortcut.ShortcutRootStateRemovedChildCleanupPending),
			detail:       "This shared folder was removed. Its local sync data is being cleaned up.",
			autoRetry:    boolPtr(true),
		},
	}
}

// Validates: R-2.10.1
func TestBuildChildStatusDrive_RendersLifecycleState(t *testing.T) {
	parentCID := driveid.MustCanonicalID("personal:alice-example-com")
	tests := shortcutStatusLifecycleCases()
	for i := range tests {
		t.Run(tests[i].name, func(t *testing.T) {
			tc := tests[i]
			mount := buildStatusLifecycleMount(t, parentCID, &tc)
			assertStatusLifecycleMount(t, &mount, &tc)
			assertStatusLifecycleText(t, &mount, &tc)
			assertStatusLifecycleJSON(t, &mount, &tc)
		})
	}
}

func buildStatusLifecycleMount(
	t *testing.T,
	parentCID driveid.CanonicalID,
	tc *shortcutStatusLifecycleCase,
) statusDrive {
	t.Helper()

	record := testShortcutStatusRecord(parentCID, tc.state)
	child := testShortcutStatusChildFromRecord(parentCID, &record)
	return buildChildStatusDrive(t.Context(), parentCID, &config.Drive{SyncDir: "/tmp/sync-root"}, &child, &mockSyncStateQuerier{})
}

func assertStatusLifecycleMount(t *testing.T, mount *statusDrive, tc *shortcutStatusLifecycleCase) {
	t.Helper()

	assert.Equal(t, tc.displayState, mount.State)
	assert.Equal(t, tc.reason, mount.StateReason)
	assert.Equal(t, tc.detail, mount.StateDetail)
	assert.Equal(t, tc.action, mount.RecoveryAction)
	if tc.autoRetry == nil {
		assert.Nil(t, mount.AutoRetry)
		return
	}
	require.NotNil(t, mount.AutoRetry)
	assert.Equal(t, *tc.autoRetry, *mount.AutoRetry)
}

func assertStatusLifecycleText(t *testing.T, mount *statusDrive, tc *shortcutStatusLifecycleCase) {
	t.Helper()

	var text bytes.Buffer
	require.NoError(t, printDriveStatus(&text, mount, 0))
	rendered := text.String()
	assert.NotContains(t, rendered, "onedrive-go ")
	assert.NotContains(t, rendered, "Run ")
	if tc.reason != "" {
		assert.Contains(t, rendered, "Reason: "+tc.detail)
		assert.NotContains(t, rendered, tc.reason, "the machine state token is for --json only")
		assert.Contains(t, rendered, "Auto retry: yes")
	}
	if tc.action != "" {
		assert.Contains(t, rendered, "Action: "+tc.action)
	}
}

func assertStatusLifecycleJSON(t *testing.T, mount *statusDrive, tc *shortcutStatusLifecycleCase) {
	t.Helper()

	encoded, err := json.Marshal(mount)
	require.NoError(t, err)
	jsonText := string(encoded)
	if tc.reason == "" {
		assert.NotContains(t, jsonText, "state_reason")
		assert.NotContains(t, jsonText, "auto_retry")
		return
	}
	assert.Contains(t, jsonText, `"state_reason":"`+tc.reason+`"`)
	assert.Contains(t, jsonText, `"state_detail":`)
	assert.Contains(t, jsonText, `"auto_retry":true`)
}

func boolPtr(value bool) *bool {
	return &value
}

// Validates: R-2.10.1
func TestBuildStatusAccountsFromViews_NestsChildMountsUnderParent(t *testing.T) {
	setTestDriveHome(t)

	parentCID := driveid.MustCanonicalID("personal:alice-example-com")
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{
			parentCID: {SyncDir: "/tmp/sync-root"},
		},
	}
	child := testShortcutStatusChild(parentCID, syncshortcut.ShortcutRootStateActive)
	shortcutRoots := map[driveid.CanonicalID][]syncshortcut.ShortcutRootStatusView{
		parentCID: {child},
	}

	accounts := buildStatusAccountsFromViews(t.Context(), cfg, config.DefaultCatalog(), shortcutRoots,
		[]accountView{statusAccountView("", parentCID)}, &mockSyncStateQuerier{})

	require.Len(t, accounts, 1)
	account := accounts[0]
	require.Len(t, account.Drives, 1)
	parent := account.Drives[0]
	assert.Equal(t, parentCID.String(), parent.InternalID)
	assert.Empty(t, parent.NamespaceID)
	require.Len(t, parent.SharedFolders, 1)
	assert.Equal(t, config.ChildMountID(parentCID.String(), "binding-docs>0000remote-drive>remote-root"), parent.SharedFolders[0].InternalID)
	assert.Equal(t, parentCID.String(), parent.SharedFolders[0].NamespaceID)
}

// Validates: R-2.10.1
func TestPrintMountStatus_RendersChildLifecycleReasonAndNextAction(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	err := printDriveStatus(&buf, asBuiltStatusDrive(&statusDrive{
		InternalID:  "child-docs",
		NamespaceID: "personal:alice-example-com",
		Kind:        statusDriveKindSharedFolder,
		Name:        "Docs",
		Folder:      "/tmp/sync-root/Shortcuts/Docs",
		State:       string(syncshortcut.ShortcutRootStateTargetUnavailable),
		StateLabel:  "Shared folder unavailable",
		StateReason: string(syncshortcut.ShortcutRootStateTargetUnavailable),
		StateDetail: "OneDrive can't open this shared folder; it may have been unshared, moved or deleted.",
	}), 0)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Status: Shared folder unavailable")
	assert.Contains(t, output, "Reason: OneDrive can't open this shared folder")
	assert.NotContains(t, output, string(syncshortcut.ShortcutRootStateTargetUnavailable))
	assert.Contains(t, output, "Shared folder: Managed through the parent drive")
}

// Validates: R-2.3.3, R-2.4.8, R-2.10.4
func TestPrintMountStatus_RendersGuidedShortcutRecovery(t *testing.T) {
	t.Parallel()

	autoRetry := true
	var buf bytes.Buffer
	err := printDriveStatus(&buf, asBuiltStatusDrive(&statusDrive{
		InternalID:  "child-docs",
		NamespaceID: "personal:alice-example-com",
		Kind:        statusDriveKindSharedFolder,
		Name:        "Docs",
		Folder:      "/tmp/sync-root/Shortcuts/Docs",
		State:       string(syncshortcut.ShortcutRootStateRemovedFinalDrain),
		StateReason: string(syncshortcut.ShortcutRootStateRemovedFinalDrain),
		StateDetail: "This shared folder was removed from your OneDrive. Its last local changes are syncing before the local copy is removed.",
		AutoRetry:   &autoRetry,
	}), 0)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Reason: This shared folder was removed")
	assert.Contains(t, output, "Auto retry: yes")
}

// Validates: R-2.10.1
func TestBuildChildStatusDrive_UsesMountIDWithoutSyntheticSharedCanonical(t *testing.T) {
	parentCID := driveid.MustCanonicalID("personal:alice-example-com")
	record := testShortcutStatusRecord(parentCID, syncshortcut.ShortcutRootStateWaiting)
	record.StateDetail = "Another file or folder is at its place."
	child := testShortcutStatusChildFromRecord(parentCID, &record)
	mount := buildChildStatusDrive(
		t.Context(),
		parentCID,
		&config.Drive{SyncDir: "/tmp/sync-root"},
		&child,
		&mockSyncStateQuerier{},
	)

	assert.Equal(t, config.ChildMountID(parentCID.String(), "binding-docs>0000remote-drive>remote-root"), mount.InternalID)
	assert.Equal(t, parentCID.String(), mount.NamespaceID)
	assert.Equal(t, statusDriveKindSharedFolder, mount.Kind)
	assert.Equal(t, "Docs", mount.Name)
	assert.Equal(t, string(syncshortcut.ShortcutRootStateWaiting), mount.StateReason)
	assert.Equal(t, "This shared folder waits for its place. Another file or folder is at its place.", mount.StateDetail)
	assert.Empty(t, mount.StateDebugDetail, "what it waits for is written for the user")
	assert.Contains(t, mount.RecoveryAction, "move or rename what is in the way")
	require.NotNil(t, mount.AutoRetry)
	assert.True(t, *mount.AutoRetry)
	assert.NotContains(t, mount.StateDetail, "pause")

	encoded, err := json.Marshal(mount)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), "mount_id")
	assert.NotContains(t, string(encoded), "namespace_id")
	assert.Contains(t, string(encoded), `"state_reason":"waiting"`)
	assert.Contains(t, string(encoded), `"state_detail":`)
	assert.Contains(t, string(encoded), `"recovery_action":`)
	assert.Contains(t, string(encoded), `"auto_retry":true`)
	assert.NotContains(t, string(encoded), "canonical_id")
	assert.NotContains(t, string(encoded), "shared:")
}

// Validates: R-2.10.1, R-2.4.8
func TestBuildChildStatusDrive_FinalDrainGuidesAccessRestore(t *testing.T) {
	t.Parallel()

	parentCID := driveid.MustCanonicalID("personal:alice-example-com")
	child := testShortcutStatusChild(parentCID, syncshortcut.ShortcutRootStateRemovedFinalDrain)

	mount := buildChildStatusDrive(
		t.Context(),
		parentCID,
		&config.Drive{SyncDir: "/tmp/sync-root"},
		&child,
		&mockSyncStateQuerier{},
	)

	assert.Equal(t, string(syncshortcut.ShortcutRootStateRemovedFinalDrain), mount.State)
	assert.Equal(t, string(syncshortcut.ShortcutRootStateRemovedFinalDrain), mount.StateReason)
	assert.Contains(t, mount.StateDetail, "last local changes are syncing")
	assert.Contains(t, mount.RecoveryAction, "Restore access to the shared folder")
	assert.Contains(t, mount.RecoveryAction, "delete its local folder")
	require.NotNil(t, mount.AutoRetry)
	assert.True(t, *mount.AutoRetry)
}

// Validates: R-6.6.25
func TestBuildStatusAccountsFromViews_NeverSyncedDriveIsNotUpToDate(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	cfg := &config.Config{Drives: map[driveid.CanonicalID]config.Drive{cid: {SyncDir: "~/OneDrive"}}}
	views := []accountView{statusAccountView(authTestDisplayNameAlice, cid)}
	build := func() string {
		accounts := buildStatusAccountsFromViews(t.Context(), cfg, config.DefaultCatalog(), nil, views, &mockSyncStateQuerier{})
		require.Len(t, accounts, 1)
		require.Len(t, accounts[0].Drives, 1)
		return accounts[0].Drives[0].State
	}

	assert.Equal(t, driveStateNotSynced, build(), "status and drive list must agree on a drive that never synced")

	require.NoError(t, touchStateDBForAccount(t, cid))
	assert.Equal(t, driveStateReady, build())
}

// Validates: R-6.3.2
func TestNewStatusCmd_Structure(t *testing.T) {
	cmd := newStatusCmd()
	assert.Equal(t, "status", cmd.Name())
	assert.NotEmpty(t, cmd.Short)
	assert.NotNil(t, cmd.RunE)
	assert.Contains(t, cmd.Short, "drive")
	assert.Contains(t, cmd.Short, "shared folder")
	assert.Contains(t, cmd.Long, "configured accounts, drives, and shared folders")
	assert.Contains(t, cmd.Long, "--drive to filter")
	assert.Contains(t, cmd.Long, "--verbose")
}

// --- status accounts from the account views ---

// The account's names come from the catalog and its sign-in health from the
// saved login, through the account views.
func TestBuildStatusAccountsFromViews_SingleAccount(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{cid: {SyncDir: "~/OneDrive"}},
	}
	seedCatalogAccount(t, cid, func(account *config.CatalogAccount) {
		account.DisplayName = authTestDisplayNameAlice
	})
	seedConfiguredStatusDrives(t, cfg)
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_alice-example-com.json")

	accounts := statusAccountsThroughViews(t, cfg)

	require.Len(t, accounts, 1)
	acct := accounts[0]
	assert.Equal(t, "alice@example.com", acct.Email)
	assert.Equal(t, "personal", acct.DriveType)
	assert.Nil(t, acct.SignInRequired)
	assert.Equal(t, "Alice", acct.DisplayName)

	require.Len(t, acct.Drives, 1)
	assert.Equal(t, "~/OneDrive", acct.Drives[0].Folder)
	assert.Equal(t, driveStateNotSynced, acct.Drives[0].State)
}

// Drives are grouped under their account, and accounts are listed by email,
// through the account views.
//
// Validates: R-3.5.2
func TestBuildStatusAccountsFromViews_MultiAccountGrouping(t *testing.T) {
	setTestDriveHome(t)

	paused := true
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{
			driveid.MustCanonicalID("personal:alice-example-com"):      {SyncDir: "~/OneDrive"},
			driveid.MustCanonicalID("business:work-alice-example-com"): {SyncDir: "~/Work"},
			driveid.MustCanonicalID("personal:bob-example-com"):        {SyncDir: "~/Bob", Paused: &paused},
			driveid.MustCanonicalID("business:charlie-example-com"):    {SyncDir: "~/Charlie"},
		},
	}
	seedConfiguredStatusDrives(t, cfg)

	accounts := statusAccountsThroughViews(t, cfg)

	require.Len(t, accounts, 4, "the two accounts at alice's address are two rows")

	// Sorted by email; the two accounts at one address each have a row of
	// their own, with their own drive.
	assert.Equal(t, "alice@example.com", accounts[0].Email)
	assert.Equal(t, "alice@example.com", accounts[1].Email)
	assert.ElementsMatch(t, []string{"business", "personal"}, []string{accounts[0].DriveType, accounts[1].DriveType})
	assert.Len(t, accounts[0].Drives, 1)
	assert.Len(t, accounts[1].Drives, 1)

	assert.Equal(t, "bob@example.com", accounts[2].Email)
	assert.Len(t, accounts[2].Drives, 1)
	assert.Equal(t, driveStatePaused, accounts[2].Drives[0].State)

	assert.Equal(t, "charlie@example.com", accounts[3].Email)
}

// An account whose saved login is missing or unreadable needs sign-in, read
// from the token file through the account views.
//
// Validates: R-2.10.47
func TestBuildStatusAccountsFromViews_AuthenticationRequiredStates(t *testing.T) {
	tests := []struct {
		name       string
		tokenFile  []byte // nil: no token file at all
		wantReason string
	}{
		{
			name:       "missing token",
			wantReason: string(authstate.ReasonMissingLogin),
		},
		{
			name:       "invalid saved login",
			tokenFile:  []byte("{invalid-json"),
			wantReason: string(authstate.ReasonInvalidSavedLogin),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			setTestDriveHome(t)

			cid := driveid.MustCanonicalID("personal:alice-example-com")
			cfg := &config.Config{
				Drives: map[driveid.CanonicalID]config.Drive{cid: {SyncDir: "~/OneDrive"}},
			}
			seedConfiguredStatusDrives(t, cfg)
			if tc.tokenFile != nil {
				tokenPath := config.DriveTokenPath(cid)
				require.NoError(t, os.MkdirAll(filepath.Dir(tokenPath), 0o700))
				require.NoError(t, os.WriteFile(tokenPath, tc.tokenFile, 0o600))
			}

			accounts := statusAccountsThroughViews(t, cfg)

			require.Len(t, accounts, 1)
			require.NotNil(t, accounts[0].SignInRequired)
			assert.Equal(t, tc.wantReason, string(accounts[0].SignInRequired.cause))
			assert.Equal(t, driveStateNotSynced, accounts[0].Drives[0].State)
		})
	}
}

func TestBuildStatusAccountsFromViews_EmptySyncDir(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{cid: {SyncDir: ""}},
	}

	accounts := buildStatusAccountsFromViews(t.Context(), cfg, config.DefaultCatalog(), nil,
		[]accountView{statusAccountView("", cid)}, &mockSyncStateQuerier{})

	require.Len(t, accounts, 1)
	// An empty sync_dir does not change the drive's state: it has not synced.
	assert.Equal(t, driveStateNotSynced, accounts[0].Drives[0].State)
}

// A business account with SharePoint libraries is listed once, as the
// business account it signed in with, with its organization's name.
func TestBuildStatusAccountsFromViews_SharePointGrouping(t *testing.T) {
	setTestDriveHome(t)

	accountCID := driveid.MustCanonicalID("business:alice-contoso-com")
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{
			accountCID: {SyncDir: "~/Work"},
			driveid.MustCanonicalID("sharepoint:alice-contoso-com:marketing:Docs"):   {SyncDir: "~/Marketing"},
			driveid.MustCanonicalID("sharepoint:alice-contoso-com:engineering:Wiki"): {SyncDir: "~/Eng"},
		},
	}
	seedCatalogAccount(t, accountCID, func(account *config.CatalogAccount) {
		account.DisplayName = authTestDisplayNameAlice
		account.OrgName = workflowTestOrgContoso
	})
	seedConfiguredStatusDrives(t, cfg)

	accounts := statusAccountsThroughViews(t, cfg)

	require.Len(t, accounts, 1)
	acct := accounts[0]
	assert.Equal(t, "alice@contoso.com", acct.Email)
	assert.Equal(t, "business", acct.DriveType) // business, not sharepoint
	assert.Equal(t, workflowTestOrgContoso, acct.OrgName)
	assert.Len(t, acct.Drives, 3)
}

func TestInspectSavedLogin_NoTokenFileIsAMissingLogin(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	state := inspectSavedLogin(driveid.MustCanonicalID("personal:missing-example-com"), slog.New(slog.DiscardHandler))
	assert.Equal(t, authstate.ReasonMissingLogin, state)
}

func TestInspectSavedLogin_ValidToken(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	tokenPath := config.DriveTokenPath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(tokenPath), 0o700))
	require.NoError(t, tokenfile.Save(tokenPath, &oauth2.Token{
		AccessToken:  "access",
		RefreshToken: "refresh",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}))

	state := inspectSavedLogin(cid, slog.New(slog.DiscardHandler))
	assert.Empty(t, state)
}

func TestInspectSavedLogin_InvalidTokenFileReturnsInvalidSavedLogin(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	tokenPath := config.DriveTokenPath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(tokenPath), 0o700))
	require.NoError(t, os.WriteFile(tokenPath, []byte("{invalid-json"), 0o600))

	state := inspectSavedLogin(cid, slog.New(slog.DiscardHandler))
	assert.Equal(t, authstate.ReasonInvalidSavedLogin, state)
}

// status names a drive as every other command does: by its display_name, and
// by what its account and its ID give when the config has none.
//
// Validates: R-2.3.3
func TestBuildStatusAccountsFromViews_DisplayNameNamesTheDrive(t *testing.T) {
	for _, tc := range []struct {
		name, cid, displayName, want string
	}{
		{"personal named", "personal:alice-example-com", "My Home Drive", "My Home Drive"},
		{"personal unnamed", "personal:alice-example-com", "", "alice@example.com"},
		{"business named", "business:alice-example-com", "Work Files", "Work Files"},
		{"business unnamed", "business:alice-example-com", "", "alice@example.com"},
		{"library unnamed", "sharepoint:alice-example-com:marketing:Docs", "", "marketing / Docs"},
		{"shared folder unnamed", "shared:alice-example-com:drv1:item1", "", "Shared from alice@example.com"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestDriveHome(t)
			cid := driveid.MustCanonicalID(tc.cid)
			cfg := &config.Config{
				Drives: map[driveid.CanonicalID]config.Drive{
					cid: {SyncDir: "~/OneDrive", DisplayName: tc.displayName},
				},
			}

			seedConfiguredStatusDrives(t, cfg)

			accounts := statusAccountsThroughViews(t, cfg)
			listed := buildConfiguredDriveEntries(t.Context(), cfg, loadStoredCatalogForTest(t), &mockSyncStateQuerier{}, testDriveLogger(t))

			require.Len(t, accounts, 1)
			require.Len(t, accounts[0].Drives, 1)
			assert.Equal(t, tc.want, accounts[0].Drives[0].Name)
			require.Len(t, listed, 1)
			assert.Equal(t, tc.want, listed[0].DisplayName, "drive list")
		})
	}
}

// A paused drive stays paused when its account has no saved login, read
// through the account views.
func TestBuildStatusAccountsFromViews_PausedOverridesNoToken(t *testing.T) {
	setTestDriveHome(t)

	paused := true
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{
			driveid.MustCanonicalID("personal:alice-example-com"): {SyncDir: "~/OneDrive", Paused: &paused},
		},
	}
	seedConfiguredStatusDrives(t, cfg)

	accounts := statusAccountsThroughViews(t, cfg)

	require.Len(t, accounts, 1)
	assert.Equal(t, driveStatePaused, accounts[0].Drives[0].State)
	require.NotNil(t, accounts[0].SignInRequired)
	assert.Equal(t, authstate.ReasonMissingLogin, accounts[0].SignInRequired.cause)
}

func TestBuildStatusAccountsFromViews_EmptyConfig(t *testing.T) {
	setTestDriveHome(t)

	accounts := statusAccountsThroughViews(t, &config.Config{Drives: map[driveid.CanonicalID]config.Drive{}})

	assert.Empty(t, accounts)
}

// --- sync state on the drive rows ---

func TestBuildStatusAccountsFromViews_SyncStatePopulated(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{cid: {SyncDir: "~/OneDrive"}},
	}

	syncState := &syncStateInfo{
		FileCount:      45,
		ConditionCount: 2,
	}

	accounts := buildStatusAccountsFromViews(t.Context(), cfg, config.DefaultCatalog(), nil,
		[]accountView{statusAccountView("", cid)},
		&mockSyncStateQuerier{state: syncState})

	require.Len(t, accounts, 1)
	require.Len(t, accounts[0].Drives, 1)
	require.NotNil(t, accounts[0].Drives[0].SyncState)

	ss := accounts[0].Drives[0].SyncState
	assert.Equal(t, 45, ss.FileCount)
	assert.Equal(t, 2, ss.ConditionCount)
}

func TestBuildStatusAccountsFromViews_NilSyncState(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{cid: {SyncDir: "~/OneDrive"}},
	}

	accounts := buildStatusAccountsFromViews(t.Context(), cfg, config.DefaultCatalog(), nil,
		[]accountView{statusAccountView("", cid)},
		&mockSyncStateQuerier{state: nil})

	require.Len(t, accounts, 1)
	assert.Nil(t, accounts[0].Drives[0].SyncState)
}

func TestQuerySyncState_NoDB(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)

	info := queryLiveSyncState(t.Context(), "/nonexistent/path/state.db", logger)
	require.NotNil(t, info)
	assert.Zero(t, info.FileCount)
}

func TestQuerySyncState_EmptyDB(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")

	// Create a minimal DB with the required tables.
	createTestStateDB(t, dbPath)

	info := queryLiveSyncState(t.Context(), dbPath, logger)
	require.NotNil(t, info)
	assert.Equal(t, 0, info.FileCount)
	assert.Equal(t, 0, info.ConditionCount)
}

func TestQuerySyncState_WithSyncedEntries(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")

	createTestStateDB(t, dbPath)

	store, err := syncstore.NewSyncStore(t.Context(), dbPath, logger)
	require.NoError(t, err)
	require.NoError(t, store.SeedFileForTest(t.Context(), "test.txt", "item1"))
	require.NoError(t, store.Close(t.Context()))

	info := queryLiveSyncState(t.Context(), dbPath, logger)
	require.NotNil(t, info)
	assert.Equal(t, 1, info.FileCount)
	assert.Zero(t, info.ConditionCount)
}

func TestQuerySyncState_RemoteDriftAndConditions(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")

	createTestStateDB(t, dbPath)

	ctx := t.Context()
	testDriveID := driveid.New("test-drive-id")

	store, err := syncstore.NewSyncStore(ctx, dbPath, logger)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, store.Close(ctx))
	}()

	// OneDrive holds a synced file and three new ones; another synced file
	// is gone there.
	require.NoError(t, store.SeedFileForTest(t.Context(), "a.txt", "i1"))
	require.NoError(t, store.SeedFileForTest(t.Context(), "d.txt", "i4"))
	var seen []syncdomain.ObservedItem
	for itemID, name := range map[string]string{"i1": "a.txt", "i2": "b.txt", "i3": "c.txt", "i5": "e.txt"} {
		seen = append(seen, syncdomain.ObservedItem{
			ItemID: itemID, Name: name, ItemType: syncdomain.ItemTypeFile,
		})
	}
	require.NoError(t, store.CommitObservation(ctx, seen, "", testDriveID))

	_, err = store.RecordRetryWorkFailure(ctx, &syncstore.RetryWorkFailure{
		Work: syncstore.RetryWorkForTest(1, "make on OneDrive", "/x.txt", ""),
	}, func(int) time.Duration { return 0 })
	require.NoError(t, err)
	_, err = store.RecordRetryWorkFailure(ctx, &syncstore.RetryWorkFailure{
		Work: syncstore.RetryWorkForTest(1, "make on OneDrive", "/x.txt", ""),
	}, func(int) time.Duration { return 0 })
	require.NoError(t, err)
	_, err = store.RecordRetryWorkFailure(ctx, &syncstore.RetryWorkFailure{
		Work: syncstore.RetryWorkForTest(1, "make on OneDrive", "/x.txt", ""),
	}, func(int) time.Duration { return 0 })
	require.NoError(t, err)
	_, err = store.RecordRetryWorkFailure(ctx, &syncstore.RetryWorkFailure{
		Work: syncstore.RetryWorkForTest(2, "make on OneDrive", "/y.txt", ""),
	}, func(int) time.Duration { return 0 })
	require.NoError(t, err)
	_, err = store.RecordRetryWorkFailure(ctx, &syncstore.RetryWorkFailure{
		Work: syncstore.RetryWorkForTest(2, "make on OneDrive", "/y.txt", ""),
	}, func(int) time.Duration { return 0 })
	require.NoError(t, err)
	_, err = store.RecordRetryWorkFailure(ctx, &syncstore.RetryWorkFailure{
		Work: syncstore.RetryWorkForTest(2, "make on OneDrive", "/y.txt", ""),
	}, func(int) time.Duration { return 0 })
	require.NoError(t, err)
	_, err = store.RecordRetryWorkFailure(ctx, &syncstore.RetryWorkFailure{
		Work: syncstore.RetryWorkForTest(2, "make on OneDrive", "/y.txt", ""),
	}, func(int) time.Duration { return 0 })
	require.NoError(t, err)
	seedObservationIssueForStatusTest(t, store, &syncdomain.ObservationIssue{
		Path:      "/z.txt",
		DriveID:   testDriveID,
		IssueType: syncdomain.IssueInvalidFilename,
	})

	info := queryLiveSyncState(t.Context(), dbPath, logger)
	require.NotNil(t, info)
	assert.Equal(t, 4, info.RemoteDrift)    // three remote-only creates plus one synced row missing on remote
	assert.Equal(t, 1, info.ConditionCount) // 1 durable observation condition
	assert.Equal(t, 2, info.Retrying)       // 2 retry_work rows with attempt_count >= 3
}

// Validates: R-2.10.47, R-2.14.3
func TestQuerySyncState_CountsAuthAndRemoteBlockedScopesAsConditions(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")

	createTestStateDB(t, dbPath)

	db, err := sql.Open("sqlite", synctest.SQLiteFileURI(dbPath, nil))
	require.NoError(t, err)
	defer db.Close()

	ctx := t.Context()
	store, err := syncstore.NewSyncStore(ctx, dbPath, logger)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, store.Close(ctx))
	}()

	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Docs")
	require.NoError(t, store.UpsertBlockScopeForTest(ctx, &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   time.Unix(0, 0).UTC().Add(time.Minute),
	}))
	err = store.SaveWaitingWorkForTest(ctx, syncstore.RetryWorkForTest(3, "make on OneDrive", "/blocked/a.txt", ""), scopeKey)
	require.NoError(t, err)
	err = store.SaveWaitingWorkForTest(ctx, syncstore.RetryWorkForTest(4, "make on OneDrive", "/blocked/b.txt", ""), scopeKey)
	require.NoError(t, err)
	seedObservationIssueForStatusTest(t, store, &syncdomain.ObservationIssue{
		Path:      "/actionable.txt",
		DriveID:   driveid.New("test-drive-id"),
		IssueType: syncdomain.IssueInvalidFilename,
	})

	info := queryLiveSyncState(t.Context(), dbPath, logger)
	require.NotNil(t, info)
	assert.Equal(t, 3, info.ConditionCount)
}

// Validates: R-6.10.5
func TestQuerySyncState_UsesReadOnlyStatusSnapshotHelper(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")
	store, err := syncstore.NewSyncStore(t.Context(), dbPath, logger)
	require.NoError(t, err)

	require.NoError(t, store.SeedFileForTest(t.Context(), "tracked.txt", "item-1"))

	walPath := dbPath + "-wal"
	shmPath := dbPath + "-shm"
	require.Eventually(t, func() bool {
		_, walErr := os.Stat(walPath)
		_, shmErr := os.Stat(shmPath)
		return walErr == nil && shmErr == nil
	}, synctest.EventWait, 10*time.Millisecond, "WAL sidecars were not created")

	require.NoError(t, os.Chmod(dbPath, 0o400))
	// #nosec G302 -- test intentionally makes the directory read-only to prove status stays on the read-only path.
	require.NoError(t, os.Chmod(dir, 0o500))
	t.Cleanup(func() {
		// #nosec G302 -- cleanup restores the tempdir so the writable store can close.
		assert.NoError(t, os.Chmod(dir, 0o700))
		assert.NoError(t, os.Chmod(dbPath, 0o600))
		assert.NoError(t, store.Close(context.Background()))
	})

	info := queryLiveSyncState(t.Context(), dbPath, logger)
	require.NotNil(t, info)
	assert.Zero(t, info.ConditionCount)
}

// Validates: R-2.10.4, R-2.10.32
func TestQuerySyncState_PreservesConditionScopeContext(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "state.db")

	createTestStateDB(t, dbPath)

	db, err := sql.Open("sqlite", synctest.SQLiteFileURI(dbPath, nil))
	require.NoError(t, err)
	defer db.Close()

	ctx := t.Context()
	store, err := syncstore.NewSyncStore(ctx, dbPath, logger)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, store.Close(ctx))
	}()

	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Team Docs")
	seedObservationIssueForStatusTest(t, store, &syncdomain.ObservationIssue{
		Path:      "/invalid:name.txt",
		DriveID:   driveid.New("test-drive-id"),
		IssueType: syncdomain.IssueInvalidFilename,
	})
	require.NoError(t, store.UpsertBlockScopeForTest(ctx, &syncdomain.BlockScope{
		Key:           scopeKey,
		TrialInterval: time.Minute,
		NextTrialAt:   time.Unix(0, 0).UTC().Add(time.Minute),
	}))
	err = store.SaveWaitingWorkForTest(ctx, syncstore.RetryWorkForTest(3, "make on OneDrive", "/blocked/a.txt", ""), scopeKey)
	require.NoError(t, err)
	err = store.SaveWaitingWorkForTest(ctx, syncstore.RetryWorkForTest(4, "make on OneDrive", "/blocked/b.txt", ""), scopeKey)
	require.NoError(t, err)

	info := queryLiveSyncState(t.Context(), dbPath, logger)
	require.NotNil(t, info)
	invalidDescriptor := describeStatusCondition(syncdomain.ConditionInvalidFilename)
	sharedDescriptor := describeStatusCondition(syncdomain.ConditionRemoteWriteDenied)
	assert.ElementsMatch(t, []statusConditionJSON{
		{
			ConditionKey:  string(syncdomain.ConditionInvalidFilename),
			ConditionType: string(syncdomain.IssueInvalidFilename),
			Title:         invalidDescriptor.Title,
			Reason:        invalidDescriptor.Reason,
			Action:        invalidDescriptor.Action,
			Count:         1,
			Paths:         []string{"/invalid:name.txt"},
		},
		{
			ConditionKey:  string(syncdomain.ConditionRemoteWriteDenied),
			ConditionType: string(syncdomain.IssueRemoteWriteDenied),
			Title:         sharedDescriptor.Title,
			Reason:        sharedDescriptor.Reason,
			Action:        sharedDescriptor.Action,
			Count:         2,
			ScopeKind:     "directory",
			Scope:         "Shared/Team Docs",
			Paths:         []string{"/blocked/a.txt", "/blocked/b.txt"},
		},
	}, info.Conditions)
}

// Validates: R-2.10.32
func TestPrintStatusJSON_KeepsSameSummaryGroupsSeparatedByScope(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Email:     "alice@example.com",
			DriveType: "business",
			Drives: []statusDrive{
				{
					InternalID: "business:alice-example-com",
					Folder:     "~/Work",
					State:      driveStateReady,
					SyncState: &syncStateInfo{
						FileCount:      10,
						ConditionCount: 2,
						Conditions: []statusConditionJSON{
							{
								ConditionKey: string(syncdomain.ConditionQuotaExceeded),
								Title:        "Storage full",
								Count:        1,
								ScopeKind:    "drive",
								Scope:        "Shared/Docs",
							},
							{
								ConditionKey: string(syncdomain.ConditionQuotaExceeded),
								Title:        "Storage full",
								Count:        1,
								ScopeKind:    "drive",
								Scope:        "Shared/Design",
							},
						},
					},
				},
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printStatusJSON(&buf, asBuiltStatusAccounts(accounts)))

	var result statusOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &result))
	require.Len(t, result.Accounts, 1)
	require.Len(t, result.Accounts[0].Drives, 1)
	require.Len(t, result.Accounts[0].Drives[0].SyncState.Conditions, 2)
	assert.Equal(t, "Shared/Docs", result.Accounts[0].Drives[0].SyncState.Conditions[0].Scope)
	assert.Equal(t, "Shared/Design", result.Accounts[0].Drives[0].SyncState.Conditions[1].Scope)
}

// Validates: R-2.10.32
func TestPrintSyncStateText_KeepsSameSummaryGroupsSeparatedByScope(t *testing.T) {
	t.Parallel()

	quotaDescriptor := describeStatusCondition(syncdomain.ConditionQuotaExceeded)
	ss := &syncStateInfo{
		ConditionCount: 2,
		Conditions: []statusConditionJSON{
			{
				ConditionKey:  string(syncdomain.ConditionQuotaExceeded),
				ConditionType: string(syncdomain.IssueQuotaExceeded),
				Title:         quotaDescriptor.Title,
				Reason:        quotaDescriptor.Reason,
				Action:        quotaDescriptor.Action,
				Count:         1,
				ScopeKind:     "drive",
				Scope:         "Shared/Docs",
			},
			{
				ConditionKey:  string(syncdomain.ConditionQuotaExceeded),
				ConditionType: string(syncdomain.IssueQuotaExceeded),
				Title:         quotaDescriptor.Title,
				Reason:        quotaDescriptor.Reason,
				Action:        quotaDescriptor.Action,
				Count:         1,
				ScopeKind:     "drive",
				Scope:         "Shared/Design",
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printSyncStateText(&buf, "    ", ss))
	output := buf.String()
	assert.Equal(t, 2, strings.Count(output, "Storage full: 1 item"))
	assert.Contains(t, output, "Scope: Shared/Docs")
	assert.Contains(t, output, "Scope: Shared/Design")
}

func TestComputeSummary_Mixed(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Drives: []statusDrive{
				{State: driveStateReady, SyncState: &syncStateInfo{ConditionCount: 3}},
				{State: driveStatePaused},
			},
		},
		{
			SignInRequired: signInRequired(authstate.ReasonMissingLogin),
			Drives: []statusDrive{
				{State: driveStateReady},
				{State: driveStateReady, SyncState: &syncStateInfo{ConditionCount: 1}},
			},
		},
	}

	s := newStatusOutput(asBuiltStatusAccounts(accounts)).Summary
	assert.Equal(t, 4, s.TotalDrives+s.TotalSharedFolders)
	assert.Equal(t, 1, s.Ready)
	assert.Equal(t, 2, s.Issues)
	assert.Equal(t, 1, s.Paused)
	assert.Equal(t, 1, s.AccountsRequiringAuth)
	assert.Equal(t, 4, s.TotalConditions)
}

func TestComputeSummary_IncludesNestedChildMounts(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Drives: []statusDrive{{
				State: driveStateReady,
				SharedFolders: []statusDrive{
					{State: driveStatePaused, SyncState: &syncStateInfo{ConditionCount: 2}},
				},
			}},
		},
	}

	s := newStatusOutput(asBuiltStatusAccounts(accounts)).Summary
	assert.Equal(t, 2, s.TotalDrives+s.TotalSharedFolders)
	assert.Equal(t, 1, s.Ready)
	assert.Equal(t, 1, s.Paused)
	assert.Equal(t, 2, s.TotalConditions)
}

// Every state a drive can have is counted: a drive that never synced was in
// the total and in no state.
//
// Validates: R-6.6.25
func TestComputeSummary_CountsADriveThatNeverSynced(t *testing.T) {
	t.Parallel()

	summary := newStatusOutput(asBuiltStatusAccounts([]statusAccount{{
		Drives: []statusDrive{{State: driveStateReady}, {State: driveStateNotSynced}},
	}})).Summary
	var out bytes.Buffer
	require.NoError(t, printSummaryText(&out, &summary))

	assert.Equal(t, "Status: 2 drives: 1 up to date, 1 not synced yet\n", out.String())
}

func TestComputeSummary_Empty(t *testing.T) {
	t.Parallel()

	s := newStatusOutput(nil).Summary
	assert.Equal(t, 0, s.TotalDrives+s.TotalSharedFolders)
	assert.Equal(t, 0, s.TotalConditions)
}

// --- printStatusJSON ---

func TestPrintStatusJSON_Empty(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	err := printStatusJSON(&buf, nil)
	require.NoError(t, err)

	var result statusOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &result))
	assert.Empty(t, result.Accounts)
}

func TestPrintStatusJSON_WithAccounts(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Email:     "alice@example.com",
			DriveType: "personal",
			Drives: []statusDrive{
				{
					InternalID: "personal:alice-example-com",
					Folder:     "~/OneDrive",
					State:      driveStateReady,
					SyncState:  &syncStateInfo{FileCount: 10, ConditionCount: 1},
				},
			},
		},
	}

	var buf bytes.Buffer
	err := printStatusJSON(&buf, asBuiltStatusAccounts(accounts))
	require.NoError(t, err)

	var result statusOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &result))
	require.Len(t, result.Accounts, 1)
	assert.Equal(t, "alice@example.com", result.Accounts[0].Email)
	assert.Equal(t, 1, result.Summary.Issues)
	assert.Equal(t, 1, result.Summary.TotalDrives)
	require.Len(t, result.Accounts[0].Drives, 1)
	assert.Equal(t, "~/OneDrive", result.Accounts[0].Drives[0].Folder)
}

// Validates: R-2.10.4
func TestPrintStatusJSON_WithConditions(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Email:     "alice@example.com",
			DriveType: "personal",
			Drives: []statusDrive{
				{
					InternalID: "personal:alice-example-com",
					Folder:     "~/OneDrive",
					State:      driveStateReady,
					SyncState: &syncStateInfo{
						FileCount:      10,
						ConditionCount: 3,
						Conditions: []statusConditionJSON{
							{
								ConditionKey: string(syncdomain.ConditionQuotaExceeded),
								Title:        "Storage full",
								Count:        1,
								ScopeKind:    "drive",
								Scope:        "Shared/Team Docs",
							},
							{
								ConditionKey: string(syncdomain.ConditionInvalidFilename),
								Title:        "Invalid filename",
								Count:        2,
								ScopeKind:    "file",
							},
						},
					},
				},
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printStatusJSON(&buf, asBuiltStatusAccounts(accounts)))

	var result statusOutput
	require.NoError(t, json.Unmarshal(buf.Bytes(), &result))
	require.Len(t, result.Accounts, 1)
	require.Len(t, result.Accounts[0].Drives, 1)
	require.NotNil(t, result.Accounts[0].Drives[0].SyncState)
	require.Len(t, result.Accounts[0].Drives[0].SyncState.Conditions, 2)
	assert.Equal(t, "drive", result.Accounts[0].Drives[0].SyncState.Conditions[0].ScopeKind)
	assert.Equal(t, "Shared/Team Docs", result.Accounts[0].Drives[0].SyncState.Conditions[0].Scope)
}

// --- printStatusText ---

func TestPrintStatusText_NoMounts(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printStatusText(&buf, nil))

	output := buf.String()
	assert.Empty(t, output)
}

func TestPrintStatusText_WithDisplayNameAndOrg(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Email:       "alice@contoso.com",
			DisplayName: "Alice Smith",
			DriveType:   "business",
			OrgName:     "Contoso",
			Drives: []statusDrive{
				{
					InternalID: "business:alice-contoso-com",
					Folder:     "~/Work",
					State:      driveStateReady,
				},
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printStatusText(&buf, asBuiltStatusAccounts(accounts)))

	output := buf.String()
	assert.True(t, strings.HasPrefix(output, "Account: Alice Smith <alice@contoso.com>\n"))
	assert.Contains(t, output, "Organization: Contoso")
	assert.NotContains(t, output, "Auth:")
	assert.Contains(t, output, "~/Work")
}

func TestPrintStatusText_HealthySingleDriveIsUserFacing(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Email:       "user@example.com",
			DisplayName: "Test User",
			Drives: []statusDrive{
				{
					Kind:   statusDriveKindPersonalOneDrive,
					Name:   "user@example.com",
					Folder: "~/OneDrive",
					State:  driveStateReady,
					Storage: &statusStorage{
						UsedBytes:  135 * 1024,
						TotalBytes: 5 * 1024 * 1024 * 1024,
						Used:       "135.0 KB",
						Total:      "5.0 GB",
					},
					SyncState: &syncStateInfo{FileCount: 7},
				},
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printStatusText(&buf, asBuiltStatusAccounts(accounts)))

	assert.Equal(t, ""+
		"Account: Test User <user@example.com>\n"+
		"  user@example.com\n"+
		"    Folder: ~/OneDrive\n"+
		"    Storage: 135.0 KB of 5.0 GB used\n"+
		"    Status: Up to date\n"+
		"    Files: 7\n",
		buf.String(),
	)
}

func TestPrintStatusText_WithAuthRequiredReasonAndAction(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Email:          "alice@example.com",
			DriveType:      "personal",
			SignInRequired: signInRequired(authstate.ReasonSyncAuthRejected),
			Drives: []statusDrive{
				{
					InternalID: "personal:alice-example-com",
					Folder:     "~/OneDrive",
					State:      driveStateReady,
				},
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printStatusText(&buf, asBuiltStatusAccounts(accounts)))

	output := buf.String()
	assert.Contains(t, output, "Sign-in required:")
	assert.Contains(t, output, "OneDrive rejected the saved login for this account.")
	assert.Contains(t, output, "status")
}

func TestPrintStatusText_SyncStateNever(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Email:     "bob@example.com",
			DriveType: "personal",
			Drives: []statusDrive{
				{
					InternalID: "personal:bob-example-com",
					Folder:     "~/OneDrive",
					State:      driveStateReady,
					SyncState:  &syncStateInfo{},
				},
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printStatusText(&buf, asBuiltStatusAccounts(accounts)))

	output := buf.String()
	assert.NotContains(t, output, "No active conditions.")
	assert.NotContains(t, output, "Issues:")
}

func TestPrintStatusText_EmptySyncDir(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Email:     "bob@example.com",
			DriveType: "personal",
			Drives: []statusDrive{
				{
					InternalID: "personal:bob-example-com",
					Folder:     "",
					State:      driveStateReady,
				},
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printStatusText(&buf, asBuiltStatusAccounts(accounts)))

	output := buf.String()
	assert.Contains(t, output, syncDirNotSet)
}

func TestPrintSummaryText_AllStates(t *testing.T) {
	t.Parallel()

	s := statusSummary{
		TotalDrives:           4,
		Ready:                 3,
		Paused:                1,
		AccountsRequiringAuth: 1,
		TotalConditions:       3,
	}

	var buf bytes.Buffer
	require.NoError(t, printSummaryText(&buf, &s))

	output := buf.String()
	assert.Contains(t, output, "4 drives")
	assert.Contains(t, output, "3 up to date")
	assert.Contains(t, output, "1 paused")
	assert.Contains(t, output, "1 account needs sign-in")
	assert.NotContains(t, output, "conditions")
}

// Every count of the summary line agrees with its number, the verb of the
// sign-in count included.
//
// Validates: R-2.10.4
func TestPrintSummaryText_CountsAgreeWithTheirNumbers(t *testing.T) {
	t.Parallel()

	var one bytes.Buffer
	require.NoError(t, printSummaryText(&one, &statusSummary{
		TotalDrives: 1, TotalSharedFolders: 1, Ready: 1, AccountsRequiringAuth: 1,
	}))
	assert.Equal(t, "Status: 1 drive, 1 shared folder: 1 up to date, 1 account needs sign-in\n", one.String())

	var two bytes.Buffer
	require.NoError(t, printSummaryText(&two, &statusSummary{
		TotalDrives: 2, TotalSharedFolders: 2, Syncing: 2, Pending: 2, Issues: 2, Unavailable: 2, AccountsRequiringAuth: 2,
	}))
	assert.Equal(t, "Status: 2 drives, 2 shared folders: 2 syncing, 2 pending, 2 with issues, 2 unavailable, "+
		"2 accounts need sign-in\n", two.String())
}

func TestPrintSummaryText_WithPendingAndRetrying(t *testing.T) {
	t.Parallel()

	s := statusSummary{
		TotalDrives:      2,
		Ready:            2,
		TotalConditions:  1,
		TotalRemoteDrift: 5,
		TotalRetrying:    3,
	}

	var buf bytes.Buffer
	require.NoError(t, printSummaryText(&buf, &s))

	output := buf.String()
	assert.Contains(t, output, "2 drives")
	assert.NotContains(t, output, "remote drift")
	assert.NotContains(t, output, "retrying")
}

// Validates: R-2.10.4
func TestPrintSyncStateText_WithPendingAndConditions(t *testing.T) {
	t.Parallel()

	ss := &syncStateInfo{
		FileCount:      45,
		ConditionCount: 0,
		RemoteDrift:    3,
		Retrying:       2,
	}

	var buf bytes.Buffer
	require.NoError(t, printSyncStateText(&buf, "    ", ss))

	output := buf.String()
	assert.Contains(t, output, "Remote changes: 3 items")
	assert.Contains(t, output, "Retrying: 2 items")
}

// Validates: R-2.10.4
func TestPrintSyncStateText_WithConditions(t *testing.T) {
	t.Parallel()

	quotaDescriptor := describeStatusCondition(syncdomain.ConditionQuotaExceeded)
	invalidDescriptor := describeStatusCondition(syncdomain.ConditionInvalidFilename)
	authDescriptor := describeStatusCondition(syncdomain.ConditionAuthenticationRequired)
	ss := &syncStateInfo{
		ConditionCount: 3,
		Retrying:       2,
		Conditions: []statusConditionJSON{
			{
				ConditionKey:  string(syncdomain.ConditionQuotaExceeded),
				ConditionType: string(syncdomain.IssueQuotaExceeded),
				Title:         quotaDescriptor.Title,
				Reason:        quotaDescriptor.Reason,
				Action:        quotaDescriptor.Action,
				Count:         1,
				ScopeKind:     "drive",
				Scope:         "Shared/Team Docs",
				Paths:         []string{"/quota/a.txt"},
			},
			{
				ConditionKey:  string(syncdomain.ConditionInvalidFilename),
				ConditionType: string(syncdomain.IssueInvalidFilename),
				Title:         invalidDescriptor.Title,
				Reason:        invalidDescriptor.Reason,
				Action:        invalidDescriptor.Action,
				Count:         2,
				Paths:         []string{"/bad:name.txt", "/worse:name.txt"},
			},
			{
				ConditionKey:  string(syncdomain.ConditionAuthenticationRequired),
				ConditionType: string(syncdomain.IssueUnauthorized),
				Title:         authDescriptor.Title,
				Reason:        authDescriptor.Reason,
				Action:        authDescriptor.Action,
				Count:         1,
				ScopeKind:     "account",
				Scope:         "your OneDrive account authorization",
			},
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printSyncStateText(&buf, "    ", ss))
	requireGoldenText(t, "status_sync_state_with_conditions.golden", buf.String())
}

func requireSingleStatusDriveJSON(
	t *testing.T,
	decoded *statusOutput,
	canonicalID string,
) (statusDrive, *syncStateInfo) {
	t.Helper()

	drive, syncState := findStatusDriveJSON(t, decoded, canonicalID)
	require.Equal(t, 1, decoded.Summary.TotalDrives, "expected filtered status output")
	return drive, syncState
}

func findStatusDriveJSON(
	t *testing.T,
	decoded *statusOutput,
	canonicalID string,
) (statusDrive, *syncStateInfo) {
	t.Helper()
	require.NotNil(t, decoded)

	var (
		foundDrive statusDrive
		firstDrive statusDrive
		found      bool
		count      int
	)
	for i := range decoded.Accounts {
		for j := range decoded.Accounts[i].Drives {
			count++
			if count == 1 {
				firstDrive = decoded.Accounts[i].Drives[j]
			}
			drive, ok := findStatusMountRecursive(&decoded.Accounts[i].Drives[j], canonicalID)
			if ok {
				require.False(t, found, "expected exactly one drive in filtered status output")
				foundDrive = drive
				found = true
			}
		}
	}
	if !found && count == 1 {
		return firstDrive, firstDrive.SyncState
	}
	require.True(t, found, "expected drive %s in status output", canonicalID)
	return foundDrive, foundDrive.SyncState
}

func findStatusMountRecursive(mount *statusDrive, identity string) (statusDrive, bool) {
	if mount == nil {
		return statusDrive{}, false
	}
	if mount.InternalID == identity {
		return *mount, true
	}
	if identity == "" {
		return *mount, true
	}
	for i := range mount.SharedFolders {
		if found, ok := findStatusMountRecursive(&mount.SharedFolders[i], identity); ok {
			return found, true
		}
	}

	return statusDrive{}, false
}

// seedDamagedStatusDrive configures one drive whose state database the test
// then damages; it returns the drive's canonical ID and the config path.
func seedDamagedStatusDrive(t *testing.T) (driveid.CanonicalID, string) {
	t.Helper()

	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:damaged-example-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	seedCatalogAccount(t, cid, func(account *config.CatalogAccount) {
		account.DisplayName = "Damaged User"
	})
	seedCatalogDrive(t, cid, func(drive *config.CatalogDrive) {
		drive.RemoteDriveID = "drive-damaged"
	})
	require.NoError(t, os.MkdirAll(filepath.Dir(config.DriveStatePath(cid)), 0o700))

	return cid, cfgPath
}

// runStatusJSONForDrive runs `status --json --drive <cid>` and returns the
// one drive it rendered.
func runStatusJSONForDrive(t *testing.T, cfgPath string, cid driveid.CanonicalID) (statusDrive, *syncStateInfo, string) {
	t.Helper()

	var out bytes.Buffer
	var logBuf bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	cc.Logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cc.Flags.Drive = []string{cid.String()}
	cc.Flags.JSON = true

	require.NoError(t, runStatusCommand(t.Context(), cc, false))

	var decoded statusOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &decoded))
	drive, syncState := requireSingleStatusDriveJSON(t, &decoded, cid.String())

	return drive, syncState, logBuf.String()
}

// The cause of a failed cleanup of a removed shared folder can hold the ID of the drive
// that holds it. status --json has the sentence for it, and no cause.
//
// Validates: R-2.4.8, R-3.1.6
func TestStatusCommand_JSONLeavesOutWhyACleanupFails(t *testing.T) {
	cid, cfgPath := seedDamagedStatusDrive(t)
	store, err := syncstore.NewSyncStore(t.Context(), config.DriveStatePath(cid), testDriveLogger(t))
	require.NoError(t, err)
	record := testShortcutStatusRecord(cid, syncshortcut.ShortcutRootStateRemovedChildCleanupPending)
	record.StateDetail = "clean up its unfinished uploads: drive " + record.RemoteDriveID.String() + " did not answer"
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{record}))
	require.NoError(t, store.Close(t.Context()))

	drive, _, _ := runStatusJSONForDrive(t, cfgPath, cid)

	require.Len(t, drive.SharedFolders, 1)
	assert.Contains(t, drive.SharedFolders[0].StateDetail, "could not be cleaned up yet")
	encoded, err := json.Marshal(drive)
	require.NoError(t, err)
	assert.NotContains(t, string(encoded), record.RemoteDriveID.String())
}

func assertStatusDriveSyncStateUnreadable(t *testing.T, drive *statusDrive, syncState *syncStateInfo, logs string) {
	t.Helper()

	assert.Equal(t, driveStateUnavailable, drive.State, "an unreadable state database is not 'up to date'")
	assert.Equal(t, syncStateUnreadableReason, drive.StateReason)
	assert.Equal(t, syncStateUnreadableDetail, drive.StateDetail)
	assert.Equal(t, syncStateUnreadableAction, drive.RecoveryAction)
	require.NotNil(t, syncState)
	assert.NotEmpty(t, syncState.ReadError, "the sync state says why it could not be read")
	assert.Zero(t, syncState.FileCount)
	assert.Equal(t, 1, strings.Count(logs, "cannot read the sync state for this drive"), "one Warn per drive")
	assert.Contains(t, logs, "level=WARN")
}

// Validates: R-6.6.25, R-6.6.28
//
// A state database that exists but is not SQLite is unavailable, never an empty
// sync snapshot: "Up to date", zero files, no issues.
func TestStatusCommand_UnreadableStateStoreIsReportedAsUnavailable(t *testing.T) {
	cid, cfgPath := seedDamagedStatusDrive(t)
	require.NoError(t, os.WriteFile(config.DriveStatePath(cid), []byte("not a sqlite database"), 0o600))

	drive, syncState, logs := runStatusJSONForDrive(t, cfgPath, cid)
	assertStatusDriveSyncStateUnreadable(t, &drive, syncState, logs)
}

// Validates: R-6.6.25, R-6.6.28
//
// The existence check itself failing (here a symlink loop; a permission
// problem on the data directory behaves the same) must not read as "no state
// database", which would show a drive that had synced for months as "Not
// synced yet".
func TestStatusCommand_UncheckableStateDatabaseIsReportedAsUnavailable(t *testing.T) {
	cid, cfgPath := seedDamagedStatusDrive(t)
	statePath := config.DriveStatePath(cid)
	require.NoError(t, os.Symlink(filepath.Base(statePath), statePath))

	drive, syncState, logs := runStatusJSONForDrive(t, cfgPath, cid)
	assertStatusDriveSyncStateUnreadable(t, &drive, syncState, logs)
	assert.NotEqual(t, driveStateNotSynced, drive.State)
}

// Validates: R-6.6.25, R-6.6.28
//
// A state database this user may not read (fs.ErrPermission) is unavailable,
// not a drive with nothing to report.
func TestStatusCommand_PermissionDeniedStateDatabaseIsReportedAsUnavailable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files regardless of their mode")
	}

	cid, cfgPath := seedDamagedStatusDrive(t)
	statePath := config.DriveStatePath(cid)
	createTestStateDB(t, statePath)
	require.NoError(t, os.Chmod(statePath, 0o000))
	t.Cleanup(func() { assert.NoError(t, os.Chmod(statePath, 0o600)) })

	drive, syncState, logs := runStatusJSONForDrive(t, cfgPath, cid)
	assertStatusDriveSyncStateUnreadable(t, &drive, syncState, logs)
	assert.Contains(t, syncState.ReadError, statePath)
}

// Validates: R-6.6.28
//
// A data directory this user may not read is reported as that, naming the
// directory: status fails instead of printing "No accounts configured" or a
// drive that is "Not synced yet". Every managed read opens the directory
// through fsroot, so the catalog load is what reports it first; discovery's
// own read error (TestDiscoverAccountStateDBs_ReadDirError) is the backstop behind
// it.
func TestStatusCommand_UnreadableDataDirIsReported(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads directories regardless of their mode")
	}

	cid, cfgPath := seedDamagedStatusDrive(t)
	dataDir := config.DefaultDataDir()
	require.NoError(t, os.Chmod(dataDir, 0o311))                      //nolint:gosec // execute-only on purpose: the test needs an unlistable directory
	t.Cleanup(func() { assert.NoError(t, os.Chmod(dataDir, 0o700)) }) //nolint:gosec // restores the private test directory

	var out bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	cc.Flags.Drive = []string{cid.String()}

	err := runStatusCommand(t.Context(), cc, false)
	require.ErrorIs(t, err, fs.ErrPermission)
	assert.Contains(t, err.Error(), dataDir)
	assert.NotContains(t, out.String(), "No accounts configured")
	assert.NotContains(t, out.String(), "Not synced yet")
}

// Validates: R-6.6.28
//
// A token file that cannot be checked is not a missing login: signing in again
// would write to the same unreadable place, so the reason tells the user to
// look at the data directory instead.
func TestInspectSavedLogin_UnreadableTokenIsNotMissingLogin(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	tokenPath := config.DriveTokenPath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(tokenPath), 0o700))
	require.NoError(t, os.Symlink(filepath.Base(tokenPath), tokenPath))

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	state := inspectSavedLogin(cid, logger)
	assert.Equal(t, authstate.ReasonSavedLoginUnreadable, state)
	assert.Contains(t, logBuf.String(), "level=WARN")

	required := signInRequired(state)
	require.NotNil(t, required)
	assert.NotEqual(t, authReasonTextFor(authstate.ReasonMissingLogin).Action, required.Action)
	assert.Contains(t, required.Action, "data directory")
}

// A saved login that is there but cannot be read is unreadable too, whether
// the check fails on the folder or on the file.
//
// Validates: R-6.6.28
func TestInspectSavedLogin_AFileThatCannotBeReadIsUnreadable(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	require.NoError(t, os.MkdirAll(config.DriveTokenPath(cid), 0o700))

	assert.Equal(t, authstate.ReasonSavedLoginUnreadable, inspectSavedLogin(cid, slog.New(slog.DiscardHandler)))
}

// Every command says of a damaged saved login what status says, and exits as
// one that needs a sign-in.
//
// Validates: R-6.6.31, R-6.6.22
func TestDamagedSavedLogin_IsSignInRequiredForEveryCommand(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cid := driveid.MustCanonicalID("personal:alice-example-com")
	tokenPath := config.DriveTokenPath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(tokenPath), 0o700))
	for name, content := range map[string]string{
		"not JSON": "{invalid-json", "empty document": "{}", "empty login": `{"token":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			require.NoError(t, os.WriteFile(tokenPath, []byte(content), 0o600))

			err := fmt.Errorf("create drive session: %w", graph.CheckSavedLogin(tokenPath))
			assert.Equal(t, exitSignInRequired, commandExitCode(err, false))
			said := authReasonTextFor(inspectSavedLogin(cid, slog.New(slog.DiscardHandler)))
			assert.Equal(t, said.Title+": "+said.Reason+" "+said.Action, commandErrorText(err, false))
		})
	}
}

// drive add without a saved login exits as every command that needs one.
//
// Validates: R-6.6.31
func TestRequireSavedLogin_FailsAsSignInRequired(t *testing.T) {
	t.Parallel()

	err := requireSavedLogin(filepath.Join(t.TempDir(), "token.json"), "alice@example.com")
	require.ErrorContains(t, err, "alice@example.com")
	assert.Equal(t, exitSignInRequired, commandExitCode(err, false))
}

// Without any signed-in account a share link names none, which is a sign-in
// to make like any other.
//
// Validates: R-6.6.31
func TestSharedLinkAccount_WithoutASavedLoginIsSignInRequired(t *testing.T) {
	setTestDriveHome(t)

	_, err := sharedLinkAccount("", testDriveLogger(t))
	assert.Equal(t, exitSignInRequired, commandExitCode(err, false))
}

// A drive that cannot start says to sign in whatever ended its login.
//
// Validates: R-6.6.22, R-6.6.23
func TestFormatStartupResultMessage_SaysToSignInForEveryReason(t *testing.T) {
	t.Parallel()

	for _, err := range []error{
		graph.ErrNotLoggedIn,
		graph.ErrUnauthorized,
		fmt.Errorf("refreshing access token: %w: %w", graph.ErrLoginExpired, graph.ErrUnauthorized),
	} {
		assert.Contains(t, formatStartupResultMessage(&multisync.MountStartupResult{
			Status: multisync.MountStartupFatal, Err: err,
		}), ". Run 'onedrive-go login' first.", err.Error())
	}
}

func TestComputeSummary_AggregatesPendingAndRetrying(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{
		{
			Drives: []statusDrive{
				{State: driveStateReady, SyncState: &syncStateInfo{RemoteDrift: 3, Retrying: 1}},
				{State: driveStateReady, SyncState: &syncStateInfo{RemoteDrift: 2, Retrying: 4}},
			},
		},
	}

	s := newStatusOutput(asBuiltStatusAccounts(accounts)).Summary
	assert.Equal(t, 5, s.TotalRemoteDrift)
	assert.Equal(t, 5, s.TotalRetrying)
}

// createTestStateDB creates a minimal SQLite DB with tables matching the sync schema.
func createTestStateDB(t *testing.T, dbPath string) {
	t.Helper()

	store, err := syncstore.NewSyncStore(t.Context(), dbPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))
}

// Validates: R-3.5.1, R-4.1
//
// A drive that relies on the default sync_dir has an empty sync_dir in config.
// Reporting that raw value would tell the user their files sync nowhere; the
// live TestE2E_FileOps_RoundTrip/status_json checks the same on an account.
func TestBuildConfiguredStatusDrive_ReportsDefaultSyncDirWhenUnset(t *testing.T) {
	t.Parallel()

	cid := driveid.MustCanonicalID("personal:user-example-com")
	cfg := config.DefaultConfig()
	cfg.Drives = map[driveid.CanonicalID]config.Drive{cid: {}}

	drive := cfg.Drives[cid]
	got := buildConfiguredStatusDrive(t.Context(), cfg, config.DefaultCatalog(), cid, &drive, &mockSyncStateQuerier{})

	assert.Equal(t, "~/OneDrive", got.Folder, "the default is shown in the form login writes to the config")
}

// Validates: R-3.5.1, R-4.1
func TestBuildConfiguredStatusDrive_PrefersConfiguredSyncDir(t *testing.T) {
	t.Parallel()

	cid := driveid.MustCanonicalID("personal:user-example-com")
	cfg := config.DefaultConfig()
	cfg.Drives = map[driveid.CanonicalID]config.Drive{cid: {SyncDir: "/explicit/path"}}

	drive := cfg.Drives[cid]
	got := buildConfiguredStatusDrive(t.Context(), cfg, config.DefaultCatalog(), cid, &drive, &mockSyncStateQuerier{})

	assert.Equal(t, "/explicit/path", got.Folder)
}

// Validates: R-4.8.3, R-4.8.4
//
// A drive whose sync folder holds the data folder is refused by sync, and
// status says so before sync runs: one warning on the console naming the
// config file, the drive and both folders, whether the sync folder is the
// drive's default (~/OneDrive here) or configured.
func TestStatusCommand_WarnsOnceAboutASyncDirHoldingTheDataFolder(t *testing.T) {
	for _, tc := range []struct {
		name    string
		section string // the drive's keys in config.toml
	}{
		{name: "default sync_dir"},
		{name: "configured sync_dir", section: "sync_dir = \"~/OneDrive\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setTestDriveHome(t)
			home, err := os.UserHomeDir()
			require.NoError(t, err)
			t.Setenv("XDG_DATA_HOME", filepath.Join(home, "OneDrive", "data"))
			cid := driveid.MustCanonicalID("personal:status-warning-example-com")
			seedCatalogAccount(t, cid, nil)
			seedCatalogDrive(t, cid, nil)
			cfgPath := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, os.WriteFile(cfgPath, []byte("[\""+cid.String()+"\"]\n"+tc.section), 0o600))
			resolvedHome, err := filepath.EvalSymlinks(home)
			require.NoError(t, err)
			dataDir, err := filepath.EvalSymlinks(config.DefaultDataDir())
			require.NoError(t, err)

			var out, console bytes.Buffer
			cc := newCommandContext(&out, cfgPath)
			cc.Logger = slog.New(newConsoleLogHandler(&console, slog.LevelWarn, consoleLogHuman))
			require.NoError(t, runStatusCommand(t.Context(), cc, false))

			warning := "Warning: " + cfgPath + `: drive "` + cid.String() + `" sync_dir ` +
				filepath.Join(resolvedHome, "OneDrive") + " contains " + dataDir + ", "
			assert.Equal(t, 1, strings.Count(console.String(), warning), console.String())
		})
	}
}

// Validates: R-3.1.6
//
// mount_ref is the only identity status JSON publishes. It must identify a
// mount stably while revealing none of the things R-3.1.6 keeps private: the
// account email, the canonical/mount ID, and for shortcut children the remote
// drive and item IDs.
func TestStatusJSON_MountRefIsOpaqueAndDoesNotLeakIdentifiers(t *testing.T) {
	t.Parallel()

	const (
		email        = "alice@example.com"
		parentMount  = "personal:4x4liijxfons"
		remoteItemID = "F1DA660E69BDEC82!s7407aa71fc804d818f125b99de2ab146"
	)

	childMount := config.ChildMountID(parentMount, remoteItemID)

	var buf bytes.Buffer
	require.NoError(t, printStatusJSON(&buf, []statusAccount{{
		Email: email,
		Drives: []statusDrive{{
			InternalID: parentMount,
			MountRef:   config.MountRef(parentMount),
			Kind:       statusDriveKindPersonalOneDrive,
			Name:       "personal",
			State:      driveStateReady,
			SharedFolders: []statusDrive{{
				InternalID: childMount,
				MountRef:   config.MountRef(childMount),
				Kind:       statusDriveKindSharedFolder,
				Name:       "shared",
				State:      driveStateReady,
			}},
		}},
	}}))

	out := buf.String()

	assert.Contains(t, out, config.MountRef(parentMount))
	assert.Contains(t, out, config.MountRef(childMount))

	// The email is legitimately published at the account level, so only the
	// identifier forms R-3.1.6 names are checked here.
	assert.NotContains(t, out, parentMount, "canonical/mount ID must not appear")
	assert.NotContains(t, out, childMount, "child mount ID must not appear")
	assert.NotContains(t, out, remoteItemID, "remote item ID must not appear")
	assert.NotContains(t, out, "binding:", "mount binding must not appear")
}

// Validates: R-3.1.6
func TestStatusJSON_MountRefDistinguishesSiblingChildren(t *testing.T) {
	t.Parallel()

	parent := "personal:alice-example-com"
	first := config.ChildMountID(parent, "DRIVE!s1")
	second := config.ChildMountID(parent, "DRIVE!s2")

	assert.NotEqual(t, config.MountRef(first), config.MountRef(second),
		"two shortcut children under one parent must be distinguishable")
}

// Validates: R-2.10.1
// Without --verbose or --debug, status drops the raw diagnostic behind every
// shared folder row, however deeply it is nested, and keeps the plain reason.
func TestDropStatusDebugDetail_ClearsNestedRawDetailOnly(t *testing.T) {
	t.Parallel()

	child := statusDrive{StateDetail: "plain reason", StateDebugDetail: "raw: chain"}
	accounts := []statusAccount{{
		Drives: []statusDrive{{
			StateDebugDetail: "raw: drive",
			SharedFolders:    []statusDrive{child, child},
		}},
	}}

	dropStatusDebugDetail(accounts)

	drive := accounts[0].Drives[0]
	assert.Empty(t, drive.StateDebugDetail)
	assert.Empty(t, drive.SharedFolders[0].StateDebugDetail)
	assert.Equal(t, "plain reason", drive.SharedFolders[0].StateDetail)
	assert.Empty(t, drive.SharedFolders[1].StateDebugDetail)
}
