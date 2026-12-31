package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

const (
	workflowTestOrgContoso = "Contoso"
	workflowTestDriveID    = "d1"
)

func newCommandContext(output *bytes.Buffer, cfgPath string) *CLIContext {
	return &CLIContext{
		Logger:       slog.New(slog.DiscardHandler),
		OutputWriter: output,
		StatusWriter: output,
		CfgPath:      cfgPath,
		seams:        cliSeams{statusLiveOverlay: noStatusLiveOverlay},
	}
}

type mockRecycleBinSession struct {
	items              []graph.Item
	listErr            error
	restoreItem        *graph.Item
	restoreErr         error
	permanentDeleteErr error
	deleteErr          error
	deletedIDs         []string
}

func (m *mockRecycleBinSession) ListRecycleBinItems(context.Context) ([]graph.Item, error) {
	return m.items, m.listErr
}

func (m *mockRecycleBinSession) RestoreItem(context.Context, string) (*graph.Item, error) {
	return m.restoreItem, m.restoreErr
}

func (m *mockRecycleBinSession) PermanentDeleteItem(_ context.Context, itemID string) error {
	if m.permanentDeleteErr == nil {
		m.deletedIDs = append(m.deletedIDs, itemID)
	}

	return m.permanentDeleteErr
}

func (m *mockRecycleBinSession) DeleteItem(_ context.Context, itemID string) error {
	if m.deleteErr == nil {
		m.deletedIDs = append(m.deletedIDs, itemID)
	}

	return m.deleteErr
}

// Validates: R-4.8.4
func TestStatusCommand_NoAccountsWritesGuidance(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cc := newCommandContext(&out, t.TempDir()+"/missing-config.toml")

	require.NoError(t, runStatusCommand(t.Context(), cc, false))
	assert.Contains(t, out.String(), "No accounts configured")
	assert.Contains(t, out.String(), "onedrive-go login", "the message says how to begin")
}

// Validates: R-3.3.5
func TestDriveAdd_NoSelectorWritesGuidance(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cc := newCommandContext(&out, t.TempDir()+"/config.toml")

	require.NoError(t, runDriveAddWithContext(t.Context(), cc, nil))
	assert.Contains(t, out.String(), "drive add <canonical-id>")
	assert.Contains(t, out.String(), "drive list")
}

// Validates: R-3.6.2
func TestDriveSearch_NoBusinessAccounts(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cc := newCommandContext(&out, t.TempDir()+"/config.toml")

	err := runDriveSearchWithContext(t.Context(), cc, "marketing")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no business accounts found")
}

// Validates: R-3.3.9, R-3.7
func TestDriveSearch_RefreshesIdentityOnceBeforeSharePointSearch(t *testing.T) {
	setTestDriveHome(t)

	cid := synctest.CanonicalID("business:alice-contoso-com")
	seedCatalogAccount(t, cid, func(account *config.CatalogAccount) {
		account.UserID = snapshotTestUserID123
		account.DisplayName = snapshotTestDisplayNameAliceSmith
	})
	writeAccessTokenFile(t, cid, "token-business-search")

	var meCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case testGraphMePath:
			meCalls.Add(1)
			writeTestResponse(t, w, `{
				"id":"user-123",
				"displayName":"Alice Smith",
				"mail":"alice@contoso.com"
			}`)
		case testGraphSitesPath:
			assert.Contains(t, r.URL.RawQuery, "search=marketing")
			writeTestResponse(t, w, `{"value":[]}`)
		default:
			assert.Failf(t, "unexpected graph path", "path=%s", r.URL.Path)
			http.Error(w, "unexpected graph path", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := newCommandContext(&out, filepath.Join(t.TempDir(), "missing-config.toml"))
	cc.GraphBaseURL = srv.URL

	require.NoError(t, runDriveSearchWithContext(t.Context(), cc, "marketing"))
	assert.Equal(t, int32(1), meCalls.Load())
	assert.Contains(t, out.String(), `No SharePoint sites found matching "marketing".`)
}

const testGraphSitesPath = "/sites"

// Validates: R-6.6.28
func TestDriveSearch_FailedSearchFailsInsteadOfReportingNoSites(t *testing.T) {
	setTestDriveHome(t)

	cid := synctest.CanonicalID("business:alice-contoso-com")
	seedCatalogAccount(t, cid, func(account *config.CatalogAccount) {
		account.UserID = snapshotTestUserID123
		account.DisplayName = snapshotTestDisplayNameAliceSmith
	})
	writeAccessTokenFile(t, cid, "token-business-search")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case testGraphMePath:
			writeTestResponse(t, w, `{"id":"user-123","displayName":"Alice Smith","mail":"alice@contoso.com"}`)
		case testGraphSitesPath:
			w.WriteHeader(http.StatusForbidden)
			writeTestResponse(t, w, `{"error":{"code":"accessDenied","message":"Access denied"}}`)
		default:
			http.Error(w, "unexpected graph path", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := newCommandContext(&out, filepath.Join(t.TempDir(), "missing-config.toml"))
	cc.GraphBaseURL = srv.URL

	err := runDriveSearchWithContext(t.Context(), cc, "marketing")
	require.Error(t, err)
	require.ErrorIs(t, err, graph.ErrForbidden)
	assert.NotContains(t, out.String(), "No SharePoint sites found", "a failed search is not an empty result")
}

// Validates: R-3.1.4
func TestLogoutCommand_NoAccountsConfigured(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cc := newCommandContext(&out, t.TempDir()+"/config.toml")
	err := runLogoutWithContext(t.Context(), cc, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no accounts configured")
}

// Validates: R-3.1.3
func TestLogoutCommand_AutoSelectsSingleKnownAccountWithoutConfiguredDrives(t *testing.T) {
	setTestDriveHome(t)

	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_alice-example-com.json")

	var out bytes.Buffer
	cc := newCommandContext(&out, t.TempDir()+"/config.toml")

	require.NoError(t, runLogoutWithContext(t.Context(), cc, false))

	_, tokenErr := os.Stat(filepath.Join(config.DefaultDataDir(), "token_personal_alice-example-com.json"))
	assert.True(t, os.IsNotExist(tokenErr), "plain logout should remove the lone saved login even without configured drives")
	assert.Contains(t, out.String(), "Token removed for alice@example.com.")
}

// Validates: R-3.1.4
func TestLogoutCommand_PurgeRemovesCatalogAccountAndDrive(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("business:alice-contoso-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive - Contoso"))
	seedCatalogAccount(t, cid, func(account *config.CatalogAccount) {
		account.DisplayName = snapshotTestDisplayNameAliceSmith
		account.OrgName = workflowTestOrgContoso
	})
	writeTestTokenFile(t, config.DefaultDataDir(), "token_business_alice-contoso-com.json")
	require.NoError(t, os.WriteFile(config.DriveStatePath(cid), []byte("fake-db"), 0o600))
	seedCatalogDrive(t, cid, func(drive *config.CatalogDrive) {
		drive.RemoteDriveID = workflowTestDriveID
	})

	syncDir := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.MkdirAll(syncDir, 0o700))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "sync_dir", syncDir))

	var out bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	cc.Flags.Account = "alice@contoso.com"

	require.NoError(t, runLogoutWithContext(t.Context(), cc, true))

	_, tokenErr := os.Stat(config.DriveTokenPath(cid))
	assert.True(t, os.IsNotExist(tokenErr), "logout --purge should remove token file")

	_, stateErr := os.Stat(config.DriveStatePath(cid))
	assert.True(t, os.IsNotExist(stateErr), "logout --purge should remove state DB")

	identity, found := loadCatalogDrive(t, cid)
	assert.False(t, found, "logout --purge should remove drive catalog metadata")
	assert.Empty(t, identity)

	profile, found := loadCatalogAccount(t, cid)
	assert.False(t, found, "logout --purge should remove the catalog account")
	assert.Empty(t, profile)

	_, syncDirErr := os.Stat(syncDir)
	require.NoError(t, syncDirErr, "logout --purge must leave sync directories untouched")
	assert.Contains(t, out.String(), "Sync directories untouched")
}

// Validates: R-3.1.3
func TestLogoutCommand_ListsEachDriveWithTheFolderItHas(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	withFolder := synctest.CanonicalID("business:folder-example-com")
	without := synctest.CanonicalID("sharepoint:folder-example-com:site:Documents")
	require.NoError(t, os.WriteFile(cfgPath, []byte(
		"[\""+withFolder.String()+"\"]\nsync_dir = \"~/Work\"\n\n[\""+without.String()+"\"]\n"), 0o600))
	writeTestTokenFile(t, config.DefaultDataDir(), "token_business_folder-example-com.json")
	seedCatalogDrive(t, withFolder, nil)
	seedCatalogDrive(t, without, nil)

	var out bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	require.NoError(t, runLogoutWithContext(t.Context(), cc, false))

	assert.Contains(t, out.String(), "  "+withFolder.String()+" (~/Work)\n")
	assert.Contains(t, out.String(), "  "+without.String()+"\n", "a section without sync_dir has no folder to name")
}

func TestLogoutCommand_PurgeFallsBackWhenValidatedStateIsBroken(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("business:alice-contoso-com")
	syncDir := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.MkdirAll(syncDir, 0o700))
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "sync_dir", syncDir))
	writeTestTokenFile(t, config.DefaultDataDir(), "token_business_alice-contoso-com.json")
	require.NoError(t, os.WriteFile(config.DriveStatePath(cid), []byte("fake-db"), 0o600))

	var out bytes.Buffer
	var logs bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	cc.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cc.Flags.Account = emailForTest(cid)

	require.NoError(t, runLogoutWithContext(t.Context(), cc, true))

	_, tokenErr := os.Stat(config.DriveTokenPath(cid))
	assert.True(t, os.IsNotExist(tokenErr), "purge fallback should remove token file")

	_, stateErr := os.Stat(config.DriveStatePath(cid))
	assert.True(t, os.IsNotExist(stateErr), "purge fallback should remove state DB")

	cfg, err := config.LoadOrDefault(cfgPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.Empty(t, cfg.Drives, "purge fallback should remove broken config drive section")

	_, found := loadCatalogAccount(t, cid)
	assert.False(t, found, "purge fallback should remove recoverable catalog account state")

	assert.Contains(t, logs.String(), "validated logout state unavailable")
	assert.Contains(t, out.String(), "Sync directories untouched")
}

// Validates: R-3.3.8, R-3.1.5
func TestDriveRemove_PurgePreservesCatalogAccount(t *testing.T) {
	account := synctest.CanonicalID("business:alice-contoso-com")
	for _, cid := range []driveid.CanonicalID{account, synctest.CanonicalID("sharepoint:alice-contoso-com:marketing:Docs")} {
		t.Run(cid.DriveType(), func(t *testing.T) {
			setTestDriveHome(t)

			cfgPath := filepath.Join(t.TempDir(), "config.toml")
			require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive - Contoso"))
			seedCatalogAccount(t, account, func(record *config.CatalogAccount) {
				record.DisplayName = snapshotTestDisplayNameAliceSmith
				record.OrgName = workflowTestOrgContoso
			})
			writeTestTokenFile(t, config.DefaultDataDir(), "token_business_alice-contoso-com.json")
			require.NoError(t, os.WriteFile(config.DriveStatePath(cid), []byte("fake-db"), 0o600))
			seedCatalogDrive(t, cid, func(drive *config.CatalogDrive) {
				drive.RemoteDriveID = workflowTestDriveID
			})

			var out bytes.Buffer
			cc := newCommandContext(&out, cfgPath)
			cc.Flags.Drive = []string{cid.String()}

			require.NoError(t, runDriveRemoveWithContext(t.Context(), cc, true))

			cfg, err := config.LoadOrDefault(cfgPath, slog.New(slog.DiscardHandler))
			require.NoError(t, err)
			assert.Empty(t, cfg.Drives, "drive remove --purge should delete only the drive config section")

			_, stateErr := os.Stat(config.DriveStatePath(cid))
			assert.True(t, os.IsNotExist(stateErr), "drive remove --purge should remove the drive state DB")

			_, found := loadCatalogDrive(t, cid)
			assert.Equal(t, cid == account, found,
				"only an account's own drive keeps its record: a sign-in alone learns its ID on OneDrive, and drive add needs it")

			_, tokenErr := os.Stat(config.DriveTokenPath(account))
			require.NoError(t, tokenErr, "drive remove --purge must preserve the account token")

			profile, found := loadCatalogAccount(t, account)
			require.True(t, found, "drive remove --purge must preserve the catalog account")
			assert.Equal(t, "Alice Smith", profile.DisplayName)

			stored, err := config.LoadCatalog()
			require.NoError(t, err)
			views, err := buildAccountViews(config.DefaultConfig(), stored, testDriveLogger(t))
			require.NoError(t, err)
			entry := requireAccountViewByEmail(t, views, "alice@contoso.com")
			assert.Empty(t, entry.ConfiguredDriveIDs)
			assert.Equal(t, "Alice Smith", entry.DisplayName)
			assert.Empty(t, entry.SignIn)
			assert.Contains(t, out.String(), "Sync directory untouched")
		})
	}
}

// Validates: R-2.6
func TestPauseCommand_PersistsTimedPause(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("personal:pause-example-com")
	seedCatalogAccount(t, cid, nil)
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))

	cc := newCommandContext(&out, cfgPath)
	cc.Flags.Drive = []string{cid.String()}

	now := time.Date(2026, 4, 2, 12, 0, 0, 0, time.UTC)

	require.NoError(t, runPauseCommand(t.Context(), cc, func() time.Time { return now }, []string{"2h"}))

	cfg, err := config.LoadOrDefault(cfgPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	drive := cfg.Drives[cid]
	require.NotNil(t, drive.Paused)
	assert.True(t, *drive.Paused)
	require.NotNil(t, drive.PausedUntil)
	assert.Equal(t, now.Add(2*time.Hour).Format(time.RFC3339), *drive.PausedUntil)
	assert.Contains(t, out.String(), "Paused personal:pause-example-com until ")
}

// Validates: R-2.6.5
func TestPauseCommand_BadDurationLeavesDriveUnpaused(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("personal:pause-example-com")
	seedCatalogAccount(t, cid, nil)
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))

	cc := newCommandContext(&out, cfgPath)
	err := runPauseCommand(t.Context(), cc, time.Now, []string{"2 hours"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid duration")

	cfg, err := config.LoadOrDefault(cfgPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	drive := cfg.Drives[cid]
	assert.False(t, drive.Paused != nil && *drive.Paused, "a rejected duration must not pause the drive indefinitely")
}

// Validates: R-2.6.5
func TestPauseCommand_SelectsTheOnlyDriveAndAcceptsDisplayNames(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("personal:pause-example-com")
	seedCatalogAccount(t, cid, nil)
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))

	cc := newCommandContext(&out, cfgPath)
	require.NoError(t, runPauseCommand(t.Context(), cc, time.Now, nil), "a single configured drive needs no --drive")

	cc.Flags.Drive = []string{"pause@"}
	require.NoError(t, runResumeCommand(t.Context(), cc, time.Now), "a partial selector works as it does for sync")

	cfg, err := config.LoadOrDefault(cfgPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	drive := cfg.Drives[cid]
	assert.False(t, drive.Paused != nil && *drive.Paused)
}

// Validates: R-2.6
func TestResumeCommand_ClearsPausedKeys(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("personal:resume-example-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "paused", "true"))

	cc := newCommandContext(&out, cfgPath)
	cc.Flags.Drive = []string{cid.String()}

	require.NoError(t, runResumeCommand(t.Context(), cc, time.Now))

	cfg, err := config.LoadOrDefault(cfgPath, slog.New(slog.DiscardHandler))
	require.NoError(t, err)
	assert.Nil(t, cfg.Drives[cid].Paused)
	assert.Nil(t, cfg.Drives[cid].PausedUntil)
	assert.Contains(t, out.String(), "resumed")
}

// Resume names a drive by its display name, as pause does.
//
// Validates: R-2.6.5
func TestResumeCommand_NamesDriveByDisplayName(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := synctest.CanonicalID("personal:resume-example-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "display_name", "Home"))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, cid, "paused", "true"))

	cc := newCommandContext(&out, cfgPath)
	cc.Flags.Drive = []string{cid.String()}

	require.NoError(t, runResumeCommand(t.Context(), cc, time.Now))
	assert.Contains(t, out.String(), "Drive Home resumed")
	assert.NotContains(t, out.String(), cid.String())
}

// Validates: R-1.9
func TestRecycleBinList_PersonalAccountMessage(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cc := newCommandContext(&out, filepath.Join(t.TempDir(), "config.toml"))
	sessionFactory := func(context.Context) (recycleBinSession, error) {
		return &mockRecycleBinSession{listErr: graph.ErrBadRequest}, nil
	}

	err := runRecycleBinListWithFactory(t.Context(), cc, sessionFactory)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Personal OneDrive accounts")
}

// Validates: R-1.9
func TestRecycleBinEmpty_FallsBackToDelete(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	mockSession := &mockRecycleBinSession{
		items:              []graph.Item{{ID: "item-1", Name: "old.txt"}},
		permanentDeleteErr: graph.ErrMethodNotAllowed,
	}

	cc := newCommandContext(&out, filepath.Join(t.TempDir(), "config.toml"))
	sessionFactory := func(context.Context) (recycleBinSession, error) {
		return mockSession, nil
	}

	require.NoError(t, runRecycleBinEmptyWithFactory(t.Context(), cc, true, sessionFactory))
	assert.Equal(t, []string{"item-1"}, mockSession.deletedIDs)
	assert.Equal(t, "Permanently deleting 1 item...\n  Deleted \"old.txt\"\nRecycle bin emptied\n", out.String())
}

// Validates: R-1.9
func TestRecycleBinEmpty_CountsOneFailedItemInTheSingular(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	mockSession := &mockRecycleBinSession{
		items:              []graph.Item{{ID: "item-1", Name: "old.txt"}},
		permanentDeleteErr: errors.New("gone wrong"),
	}

	cc := newCommandContext(&out, filepath.Join(t.TempDir(), "config.toml"))
	sessionFactory := func(context.Context) (recycleBinSession, error) {
		return mockSession, nil
	}

	err := runRecycleBinEmptyWithFactory(t.Context(), cc, true, sessionFactory)
	require.EqualError(t, err, "1 of 1 item failed to delete")
	assert.Equal(t, "Permanently deleting 1 item...\n  Failed to delete \"old.txt\": gone wrong\n", out.String())
}

// --quiet leaves out the progress lines and keeps the items that failed.
//
// Validates: R-1.9.3
func TestRecycleBinEmpty_QuietStillNamesTheItemsThatFailed(t *testing.T) {
	setTestDriveHome(t)

	var out bytes.Buffer
	cc := newCommandContext(&out, filepath.Join(t.TempDir(), "config.toml"))
	cc.Flags.Quiet = true
	err := runRecycleBinEmptyWithFactory(t.Context(), cc, true, func(context.Context) (recycleBinSession, error) {
		return &mockRecycleBinSession{
			items:              []graph.Item{{ID: "item-1", Name: "old.txt"}},
			permanentDeleteErr: errors.New("gone wrong"),
		}, nil
	})

	require.Error(t, err)
	assert.Equal(t, "  Failed to delete \"old.txt\": gone wrong\n", out.String())
}

// twinAddressAccounts seeds a personal and a work or school account at one
// address, each with a saved login and one configured drive of its own, and
// returns the config path and the two accounts.
func twinAddressAccounts(t *testing.T) (cfgPath string, personal, business driveid.CanonicalID) {
	t.Helper()

	personal = synctest.CanonicalID("personal:twin-select-example-com")
	business = synctest.CanonicalID("business:work-twin-select-example-com")
	cfgPath = filepath.Join(t.TempDir(), "config.toml")
	for _, account := range []driveid.CanonicalID{personal, business} {
		require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, account, "~/"+account.DriveType()))
		seedCatalogAccount(t, account, func(record *config.CatalogAccount) {
			record.UserID = "user-" + account.DriveType()
			record.DisplayName = account.DriveType() + " user"
		})
		seedCatalogDrive(t, account, func(drive *config.CatalogDrive) {
			drive.RemoteDriveID = "drive-" + account.DriveType()
		})
		writeAccessTokenFile(t, account, "token-"+account.DriveType())
	}

	return cfgPath, personal, business
}

// --account takes an account ID, so status can show one of two accounts at
// one address; the bare address, which names both, is refused with the two
// IDs to use instead.
//
// Validates: R-3.5.2
func TestStatus_AccountSelectorPicksOneOfTwoAccountsAtOneAddress(t *testing.T) {
	setTestDriveHome(t)
	cfgPath, personal, business := twinAddressAccounts(t)

	var out bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	cc.Flags.JSON = true
	cc.Flags.Account = business.String()
	require.NoError(t, runStatusCommand(t.Context(), cc, false))

	var document statusOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &document))
	require.Len(t, document.Accounts, 1, "the account ID names one account")
	assert.Equal(t, "business user", document.Accounts[0].DisplayName)
	require.Len(t, document.Accounts[0].Drives, 1, "the personal account's drive is not the work account's")
	assert.Contains(t, document.Accounts[0].Drives[0].Folder, driveid.DriveTypeBusiness)

	out.Reset()
	cc = newCommandContext(&out, cfgPath)
	cc.Flags.Account = emailForTest(business)
	err := runStatusCommand(t.Context(), cc, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "more than one account")
	assert.Contains(t, err.Error(), "--account "+business.String())
	assert.Contains(t, err.Error(), "--account "+personal.String())
	assert.Empty(t, out.String(), "a refused selector shows no account")
}

// drive search --account takes an account ID too, and refuses an address two
// accounts share with the IDs to use instead, before it searches anything.
//
// Validates: R-3.5.2, R-3.6.2
func TestDriveSearch_AccountSelectorPicksOneOfTwoAccountsAtOneAddress(t *testing.T) {
	setTestDriveHome(t)
	cfgPath, personal, business := twinAddressAccounts(t)

	var siteSearches atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case testGraphMePath:
			kind := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer token-")
			writeTestResponse(t, w, `{"id":"user-`+kind+`","displayName":"`+kind+` user","mail":"`+emailForTest(business)+`"}`)
		case testGraphSitesPath:
			siteSearches.Add(1)
			assert.Equal(t, "Bearer token-business", r.Header.Get("Authorization"), "only the work account searches")
			writeTestResponse(t, w, `{"value":[]}`)
		default:
			assert.Failf(t, "unexpected graph path", "path=%s", r.URL.Path)
			http.Error(w, "unexpected graph path", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	run := func(selector string) (string, error) {
		var out bytes.Buffer
		cc := newCommandContext(&out, cfgPath)
		cc.GraphBaseURL = srv.URL
		cc.Flags.Account = selector
		err := runDriveSearchWithContext(t.Context(), cc, "marketing")

		return out.String(), err
	}

	_, err := run(emailForTest(business))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "more than one account")
	assert.Contains(t, err.Error(), "--account "+business.String())
	assert.Contains(t, err.Error(), "--account "+personal.String())
	assert.Zero(t, siteSearches.Load(), "a refused selector searches nothing")

	out, err := run(business.String())
	require.NoError(t, err)
	assert.Contains(t, out, `No SharePoint sites found matching "marketing".`)
	assert.Equal(t, int32(1), siteSearches.Load())

	_, err = run(personal.String())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no business account found for "+personal.String())
	assert.Equal(t, int32(1), siteSearches.Load(), "a personal account does not search SharePoint")
}

// shared --account takes an account ID too, and refuses an address two
// accounts share with the IDs to use instead, before it asks OneDrive for
// anything shared.
//
// Validates: R-3.5.2, R-3.6.6
func TestSharedList_AccountSelectorPicksOneOfTwoAccountsAtOneAddress(t *testing.T) {
	setTestDriveHome(t)
	cfgPath, personal, business := twinAddressAccounts(t)

	var searches sync.Map
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		kind := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer token-")
		switch r.URL.Path {
		case testGraphMePath:
			writeTestResponse(t, w, `{"id":"user-`+kind+`","displayName":"`+kind+` user","mail":"`+emailForTest(business)+`"}`)
		case testDriveSearchAllPath:
			searches.Store(kind, true)
			writeTestResponse(t, w, `{"value":[]}`)
		default:
			assert.Failf(t, "unexpected graph path", "path=%s", r.URL.Path)
			http.Error(w, "unexpected graph path", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	run := func(selector string) error {
		var out bytes.Buffer
		cc := newCommandContext(&out, cfgPath)
		cc.GraphBaseURL = srv.URL
		cc.Flags.Account = selector

		return runSharedList(t.Context(), cc)
	}
	searched := func(kind string) bool {
		_, found := searches.Load(kind)
		return found
	}

	err := run(emailForTest(business))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "more than one account")
	assert.Contains(t, err.Error(), "--account "+business.String())
	assert.Contains(t, err.Error(), "--account "+personal.String())
	assert.False(t, searched(driveid.DriveTypeBusiness), "a refused selector searches nothing")
	assert.False(t, searched(driveid.DriveTypePersonal), "a refused selector searches nothing")

	require.NoError(t, run(personal.String()))
	assert.True(t, searched(driveid.DriveTypePersonal))
	assert.False(t, searched(driveid.DriveTypeBusiness), "the account ID names the personal account alone")
}
