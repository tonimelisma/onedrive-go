package multisync

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
	"github.com/tonimelisma/onedrive-go/internal/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

const (
	testChildRemoteDriveID = "remote-child-drive"
	testChildRemoteRootID  = "remote-child-root"
)

// --- helpers ---

// setupXDGIsolation sets XDG_DATA_HOME to a temp dir and creates catalog drive
// records for each CID. Reload tests use those records to compile non-zero
// remote drive IDs without routing through runtime mount construction.
func setupXDGIsolation(t *testing.T, cids ...driveid.CanonicalID) {
	t.Helper()

	xdgDir := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgDir)

	for _, cid := range cids {
		require.NoError(t, config.UpdateCatalog(t.Context(), func(catalog *config.Catalog) error {
			catalog.UpsertDrive(&config.CatalogDrive{
				CanonicalID:           cid.String(),
				OwnerAccountCanonical: cid.String(),
				DriveType:             cid.DriveType(),
				RemoteDriveID:         "test-drive-id",
			})
			return nil
		}))
	}
}

func testOrchestratorConfig(t *testing.T, mounts ...StandaloneMountConfig) *OrchestratorConfig {
	t.Helper()

	return testOrchestratorConfigWithPath(t, "/tmp/test-config.toml", mounts...)
}

// testOrchestratorConfigWithPath creates an OrchestratorConfig with a real
// config path. Use this when the test needs a writable config file (e.g.,
// control-socket reload tests that modify config on disk).
func testOrchestratorConfigWithPath(t *testing.T, cfgPath string, mounts ...StandaloneMountConfig) *OrchestratorConfig {
	t.Helper()

	if _, err := os.Stat(cfgPath); err == nil {
		cfg, loadErr := config.LoadOrDefault(cfgPath, slog.Default())
		require.NoError(t, loadErr)
		configuredSelection, compileErr := testStandaloneMountsFromConfig(cfg)
		require.NoError(t, compileErr)

		configuredByID := make(map[driveid.CanonicalID]*StandaloneMountConfig, len(configuredSelection.Mounts))
		for i := range configuredSelection.Mounts {
			configuredByID[configuredSelection.Mounts[i].CanonicalID] = &configuredSelection.Mounts[i]
		}

		for i := range mounts {
			configured, ok := configuredByID[mounts[i].CanonicalID]
			if !ok {
				continue
			}
			overlayConfiguredTestMount(&mounts[i], configured)
		}
	}

	holder := config.NewHolder(config.DefaultConfig(), cfgPath)
	provider := driveops.NewSessionRuntime("test/1.0", slog.Default())

	return &OrchestratorConfig{
		Holder:                 holder,
		StandaloneMounts:       mounts,
		ReloadStandaloneMounts: testStandaloneMountsFromConfig,
		Runtime:                provider,
		DataDir:                t.TempDir(),
		Logger:                 slog.Default(),
	}
}

func overlayConfiguredTestMount(mount *StandaloneMountConfig, configured *StandaloneMountConfig) {
	if mount == nil || configured == nil {
		return
	}

	original := *mount
	mount.SyncRoot = configured.SyncRoot
	mount.StatePath = configured.StatePath
	mount.TokenOwnerCanonical = configured.TokenOwnerCanonical
	mount.AccountEmail = configured.AccountEmail
	mount.Paused = configured.Paused
	mount.EnableWebsocket = configured.EnableWebsocket
	mount.RemoteRootDeltaCapable = configured.RemoteRootDeltaCapable
	mount.TransferWorkers = configured.TransferWorkers
	mount.CheckWorkers = configured.CheckWorkers
	mount.MinFreeSpaceBytes = configured.MinFreeSpaceBytes
	if !configured.RemoteDriveID.IsZero() {
		mount.RemoteDriveID = configured.RemoteDriveID
	}
	if configured.RemoteRootItemID != "" {
		mount.RemoteRootItemID = configured.RemoteRootItemID
	}

	if original.DisplayName != "" {
		mount.DisplayName = original.DisplayName
	}
	if original.Paused {
		mount.Paused = true
	}
	if original.EnableWebsocket {
		mount.EnableWebsocket = true
	}
	if original.RemoteRootDeltaCapable {
		mount.RemoteRootDeltaCapable = true
	}
	if original.TransferWorkers != 0 {
		mount.TransferWorkers = original.TransferWorkers
	}
	if original.CheckWorkers != 0 {
		mount.CheckWorkers = original.CheckWorkers
	}
	if original.MinFreeSpaceBytes != 0 {
		mount.MinFreeSpaceBytes = original.MinFreeSpaceBytes
	}
	if !original.RemoteDriveID.IsZero() {
		mount.RemoteDriveID = original.RemoteDriveID
	}
	if original.RemoteRootItemID != "" {
		mount.RemoteRootItemID = original.RemoteRootItemID
	}
}

func testStandaloneMountsFromConfig(cfg *config.Config) (StandaloneMountSelection, error) {
	if cfg == nil || len(cfg.Drives) == 0 {
		return StandaloneMountSelection{}, nil
	}

	catalog, err := config.LoadCatalog()
	if err != nil {
		return StandaloneMountSelection{}, fmt.Errorf("loading catalog: %w", err)
	}

	cids := make([]driveid.CanonicalID, 0, len(cfg.Drives))
	for cid := range cfg.Drives {
		cids = append(cids, cid)
	}
	sort.Slice(cids, func(i, j int) bool {
		return cids[i].String() < cids[j].String()
	})

	mounts := make([]StandaloneMountConfig, 0, len(cids))
	for i, cid := range cids {
		drive := cfg.Drives[cid]
		tokenOwner, err := config.TokenAccountCanonicalID(cid)
		if err != nil {
			return StandaloneMountSelection{}, fmt.Errorf("token owner for %s: %w", cid, err)
		}

		remoteDriveID := driveid.ID{}
		if catalogDrive, found := catalog.DriveByCanonicalID(cid); found && catalogDrive.RemoteDriveID != "" {
			remoteDriveID = driveid.New(catalogDrive.RemoteDriveID)
		} else if cid.IsShared() {
			remoteDriveID = driveid.New(cid.SourceDriveID())
		}

		displayName := drive.DisplayName
		if displayName == "" {
			displayName = config.DefaultDisplayName(cid)
		}

		accountEmail := tokenOwner.Email()
		if accountEmail == "" {
			accountEmail = cid.Email()
		}
		minFreeSpace, err := config.ParseSize(cfg.MinFreeSpace)
		if err != nil {
			return StandaloneMountSelection{}, fmt.Errorf("parse min_free_space for %s: %w", cid, err)
		}

		mounts = append(mounts, StandaloneMountConfig{
			SelectionIndex:         i,
			CanonicalID:            cid,
			DisplayName:            displayName,
			SyncRoot:               drive.SyncDir,
			StatePath:              config.DriveStatePath(cid),
			RemoteDriveID:          remoteDriveID,
			RemoteRootItemID:       cid.SourceItemID(),
			TokenOwnerCanonical:    tokenOwner,
			AccountEmail:           accountEmail,
			Paused:                 drive.IsPaused(time.Now()),
			EnableWebsocket:        cfg.Websocket,
			RemoteRootDeltaCapable: config.RemoteRootDeltaCapableForTokenOwner(tokenOwner),
			TransferWorkers:        cfg.TransferWorkers,
			CheckWorkers:           cfg.CheckWorkers,
			MinFreeSpaceBytes:      minFreeSpace,
			ContentFilter: syncdomain.ContentFilterConfig{
				IgnoredDirs:     append([]string(nil), drive.IgnoredDirs...),
				IncludedDirs:    append([]string(nil), drive.IncludedDirs...),
				IgnoredPaths:    append([]string(nil), drive.IgnoredPaths...),
				IgnoreDotfiles:  drive.IgnoreDotfiles,
				IgnoreJunkFiles: drive.JunkFilesIgnored(),
				FollowSymlinks:  drive.FollowSymlinks,
			},
		})
	}

	return StandaloneMountSelection{Mounts: mounts}, nil
}

func postControlReload(t *testing.T, socketPath string) {
	t.Helper()

	_ = postControlJSON(t, socketPath, synccontrol.PathReload, nil)
}

func getControlStatus(t *testing.T, socketPath string) synccontrol.StatusResponse {
	t.Helper()

	client := controlTestClient(socketPath)
	var decoded synccontrol.StatusResponse
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, synccontrol.HTTPBaseURL+synccontrol.PathStatus, http.NoBody)
		// The condition runs on its own goroutine, where require cannot end the test.
		if !assert.NoError(t, err) {
			return false
		}

		// #nosec G704 -- fixed Unix-domain test socket client.
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return false
		}
		if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
			return false
		}

		return true
	}, eventWait, 10*time.Millisecond, "control socket status did not succeed")

	return decoded
}

func postControlJSON(t *testing.T, socketPath string, path string, body []byte) synccontrol.MutationResponse {
	t.Helper()

	client := controlTestClient(socketPath)
	var decoded synccontrol.MutationResponse
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, synccontrol.HTTPBaseURL+path, bytes.NewReader(body))
		// The condition runs on its own goroutine, where require cannot end the test.
		if !assert.NoError(t, err) {
			return false
		}
		req.Header.Set("Content-Type", "application/json")

		// #nosec G704 -- fixed Unix-domain test socket client.
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		if err := json.NewDecoder(resp.Body).Decode(&decoded); err != nil {
			return false
		}

		return resp.StatusCode == http.StatusOK
	}, eventWait, 10*time.Millisecond, "control socket request did not succeed")

	return decoded
}

// postControlReloadAnyStatus sends one reload request, retrying only until
// the socket accepts it, and returns whatever status the owner answered with.
func postControlReloadAnyStatus(t *testing.T, socketPath string) (int, synccontrol.MutationResponse) {
	t.Helper()

	client := controlTestClient(socketPath)
	var decoded synccontrol.MutationResponse
	statusCode := 0
	require.Eventually(t, func() bool {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, synccontrol.HTTPBaseURL+synccontrol.PathReload, http.NoBody)
		// The condition runs on its own goroutine, where require cannot end the test.
		if !assert.NoError(t, err) {
			return false
		}
		req.Header.Set("Content-Type", "application/json")

		// #nosec G704 -- fixed Unix-domain test socket client.
		resp, err := client.Do(req)
		if err != nil {
			return false
		}
		defer resp.Body.Close()
		statusCode = resp.StatusCode
		return json.NewDecoder(resp.Body).Decode(&decoded) == nil
	}, eventWait, 10*time.Millisecond, "control socket request was not answered")

	return statusCode, decoded
}

func controlTestClient(socketPath string) *http.Client {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}

	return &http.Client{Transport: transport}
}

func shortControlSocketPath(t *testing.T) string {
	t.Helper()

	path := filepath.Join(os.TempDir(), fmt.Sprintf("onedrive-go-%d.sock", time.Now().UnixNano()))
	t.Cleanup(func() {
		if err := localpath.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Logf("remove test control socket: %v", err)
		}
	})

	return path
}

// Validates: R-2.9.1
func TestControlSocketServer_PermissionsStaleCleanupAndRuntimeDirRemoval(t *testing.T) {
	t.Parallel()

	runtimeDir := filepath.Join(os.TempDir(), fmt.Sprintf("odgo-test-%d", time.Now().UnixNano()))
	socketPath := filepath.Join(runtimeDir, "control.sock")
	require.NoError(t, os.MkdirAll(runtimeDir, 0o700))
	require.NoError(t, os.WriteFile(socketPath, []byte("stale"), 0o600))
	t.Cleanup(func() {
		assert.NoError(t, os.RemoveAll(runtimeDir))
	})

	server, err := startControlSocketServer(
		t.Context(),
		testControlServerConfig(t, socketPath, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, synccontrol.StatusResponse{OwnerMode: synccontrol.OwnerModeWatch})
		})),
	)
	require.NoError(t, err)

	info, err := os.Stat(socketPath)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())

	require.NoError(t, server.Close(t.Context()))
	assert.NoFileExists(t, socketPath)
	assert.NoDirExists(t, runtimeDir)
}

// testUnnamedMount is a drive whose config sets no display_name, so a reload
// finds it under the name it already has.
func testUnnamedMount(t *testing.T, cidStr string) StandaloneMountConfig {
	t.Helper()

	return testStandaloneMount(t, cidStr, config.DefaultDisplayName(driveid.MustCanonicalID(cidStr)))
}

func testStandaloneMount(t *testing.T, cidStr, displayName string) StandaloneMountConfig {
	t.Helper()

	cid := testCanonicalID(t, cidStr)
	tokenOwner, err := config.TokenAccountCanonicalID(cid)
	require.NoError(t, err)

	accountEmail := cid.Email()
	if accountEmail == "" {
		accountEmail = tokenOwner.Email()
	}

	return StandaloneMountConfig{
		CanonicalID:            cid,
		DisplayName:            displayName,
		SyncRoot:               t.TempDir(),
		StatePath:              config.DriveStatePath(cid),
		RemoteDriveID:          driveid.New("test-drive-id"),
		TokenOwnerCanonical:    tokenOwner,
		AccountEmail:           accountEmail,
		RemoteRootDeltaCapable: config.RemoteRootDeltaCapableForTokenOwner(tokenOwner),
		// Matches the config default (ignore_junk_files on), so a reload of
		// an unchanged config does not read as a filter change.
		ContentFilter: syncdomain.ContentFilterConfig{IgnoreJunkFiles: true},
	}
}

func shortcutChildMountIDForTest(parent *StandaloneMountConfig, child *syncshortcut.ShortcutChildRunCommand) string {
	if parent == nil || child == nil {
		return ""
	}
	return child.ChildMountID
}

func seedShortcutChildStateArtifactsForTest(
	t *testing.T,
	dataDir string,
	parent *StandaloneMountConfig,
	child *syncshortcut.ShortcutChildRunCommand,
	includeSidecars bool,
) {
	t.Helper()
	childMountID := shortcutChildMountIDForTest(parent, child)
	require.NotEmpty(t, childMountID)
	require.NotNil(t, child)

	statePath := config.MountStatePathForDataDir(dataDir, childMountID)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	require.NoError(t, os.WriteFile(statePath, []byte("state"), 0o600))
	if includeSidecars {
		require.NoError(t, os.WriteFile(statePath+"-wal", []byte("wal"), 0o600))
		require.NoError(t, os.WriteFile(statePath+"-shm", []byte("shm"), 0o600))
		require.NoError(t, os.WriteFile(statePath+"-journal", []byte("journal"), 0o600))
	}
	childRoot := child.Engine.LocalRoot
	sessionStore := driveops.NewSessionStore(dataDir, slog.New(slog.DiscardHandler))
	require.NoError(t, sessionStore.Save(child.Engine.RemoteDriveID, "/queued-upload.bin", &driveops.SessionRecord{
		MountID:    childMountID,
		LocalRoot:  childRoot,
		SessionURL: "https://example.com/upload",
		FileHash:   "queued",
		FileSize:   42,
	}))
	require.NoError(t, sessionStore.Save(child.Engine.RemoteDriveID, "/root-only-upload.bin", &driveops.SessionRecord{
		MountID:    "legacy-missing-child-mount-tag",
		LocalRoot:  filepath.Join(childRoot, "nested"),
		SessionURL: "https://example.com/upload-root-only",
		FileHash:   "queued-root-only",
		FileSize:   43,
	}))
}

func assertShortcutChildArtifactsPurgedForTest(
	t *testing.T,
	dataDir string,
	parent *StandaloneMountConfig,
	child *syncshortcut.ShortcutChildRunCommand,
	includeSidecars bool,
) {
	t.Helper()
	childMountID := shortcutChildMountIDForTest(parent, child)
	require.NotEmpty(t, childMountID)
	require.NotNil(t, child)

	statePath := config.MountStatePathForDataDir(dataDir, childMountID)
	assert.NoFileExists(t, statePath)
	if includeSidecars {
		assert.NoFileExists(t, statePath+"-wal")
		assert.NoFileExists(t, statePath+"-shm")
		assert.NoFileExists(t, statePath+"-journal")
	}
	sessionStore := driveops.NewSessionStore(dataDir, slog.New(slog.DiscardHandler))
	_, found, err := sessionStore.Load(child.Engine.RemoteDriveID, "/queued-upload.bin")
	require.NoError(t, err)
	assert.False(t, found)
	_, found, err = sessionStore.Load(child.Engine.RemoteDriveID, "/root-only-upload.bin")
	require.NoError(t, err)
	assert.False(t, found)
}

// stubTokenSource implements graph.TokenSource for tests.
type stubTokenSource struct{}

func (s *stubTokenSource) Token(context.Context) (string, error) { return "test-token", nil }

// stubTokenSourceFn returns a TokenSourceFn that always succeeds.
func stubTokenSourceFn(_ string, _ *slog.Logger) (graph.TokenSource, error) {
	return &stubTokenSource{}, nil
}

// --- NewOrchestrator ---

// Validates: R-2.4
func TestNewOrchestrator_ReturnsNonNil(t *testing.T) {
	cfg := testOrchestratorConfig(t)
	orch := NewOrchestrator(cfg)

	require.NotNil(t, orch)
	assert.Equal(t, cfg, orch.cfg)
	assert.NotNil(t, orch.logger)
}

// Validates: R-2.4
func TestNewOrchestrator_DefaultFactories(t *testing.T) {
	cfg := testOrchestratorConfig(t)
	orch := NewOrchestrator(cfg)

	// engineFactory is set to default (non-nil).
	assert.NotNil(t, orch.engineFactory)
}

// Validates: R-2.4.8
func TestBuildRuntimeMountSet_DoesNotInspectParentShortcutAliasRoot(t *testing.T) {
	xdgHome := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgHome)

	parent := testStandaloneMount(t, "personal:owner@example.com", "Parent")
	parent.RemoteDriveID = driveid.ID{}
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-a", "Shortcuts/A")
	childID := child.ChildMountID
	childRoot := filepath.Join(parent.SyncRoot, "Shortcuts", "A")
	require.NoError(t, os.MkdirAll(filepath.Dir(childRoot), 0o700))
	require.NoError(t, os.WriteFile(childRoot, []byte("not a directory"), 0o600))

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	childWork := newParentChildWorkSnapshots()
	seedShortcutChildRunCommand(childWork, &parent, &child)

	decisions, err := orch.buildRuntimeWorkSet(t.Context(), cfg.StandaloneMounts, nil, childWork)

	require.NoError(t, err)
	require.Len(t, decisions.Mounts, 2)
	assert.Equal(t, mountID(parent.CanonicalID.String()), decisions.Mounts[0].id())
	assert.Equal(t, mountID(childID), decisions.Mounts[1].id())
	assert.Empty(t, decisions.Skipped)
}

// --- RunOnce ---

// Validates: R-2.4
func TestRunOnce_ZeroMounts(t *testing.T) {
	cfg := testOrchestratorConfig(t)
	orch := NewOrchestrator(cfg)

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	assert.Empty(t, result.Reports)
	assert.Empty(t, result.Startup.Results)
}

// Validates: R-2.4
func TestRunOnce_OneMount_Success(t *testing.T) {
	rd := testStandaloneMount(t, "personal:test@example.com", "Test")
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	expectedReport := &syncengine.Report{
		Mode:      syncdomain.SyncBidirectional,
		Downloads: 5,
	}

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{report: expectedReport}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Startup.Results, 1)
	assert.Equal(t, MountStartupRunnable, result.Startup.Results[0].Status)
	require.Len(t, result.Reports, 1)
	assert.Equal(t, testStandaloneMountIdentity(rd.CanonicalID), result.Reports[0].Identity)
	assert.Equal(t, "Test", result.Reports[0].DisplayName)
	require.NoError(t, result.Reports[0].Err)
	require.NotNil(t, result.Reports[0].Report)
	assert.Equal(t, 5, result.Reports[0].Report.Downloads)
}

// occupyControlSocket listens on path as another sync that owns the control
// socket does, accepting and dropping every connection. The returned release
// closes the listener and requires the accept loop to end within eventWait
// without an error of its own; a cleanup closes it for a test that fails
// first.
func occupyControlSocket(t *testing.T, path string) (release func()) {
	t.Helper()

	var listenConfig net.ListenConfig
	listener, err := listenConfig.Listen(t.Context(), "unix", path)
	require.NoError(t, err)

	_, accepting := runInBackground(t, t.Context(), func(context.Context) error {
		for {
			conn, acceptErr := listener.Accept()
			if errors.Is(acceptErr, net.ErrClosed) {
				return nil
			}
			if acceptErr != nil {
				return fmt.Errorf("accept a connection: %w", acceptErr)
			}
			if closeErr := conn.Close(); closeErr != nil {
				return fmt.Errorf("close an accepted connection: %w", closeErr)
			}
		}
	})
	// Registered after runInBackground's cleanup, so it runs first and ends
	// the accept loop that cleanup waits for.
	closeListener := sync.OnceValue(listener.Close)
	t.Cleanup(func() { assert.NoError(t, closeListener()) })

	return func() {
		require.NoError(t, closeListener())
		require.NoError(t, receiveWithin(t, accepting, "the accept loop to end once its listener closed"))
	}
}

// Validates: R-2.1.5
func TestRunOnce_DryRunBindsControlSocketBeforeEngineStartup(t *testing.T) {
	rd := testStandaloneMount(t, "personal:dry-run-socket@example.com", "Dry Run")
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.ControlSocketPath = shortControlSocketPath(t)

	releaseSocket := occupyControlSocket(t, cfg.ControlSocketPath)

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		require.Fail(t, "engine factory should not run when control socket is already owned")
		return nil, assert.AnError
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{DryRun: true})

	require.Len(t, result.Startup.Results, 1)
	var inUse *ControlSocketInUseError
	require.ErrorAs(t, result.Startup.Results[0].Err, &inUse)
	assert.Equal(t, MountStartupFatal, result.Startup.Results[0].Status)
	assert.Empty(t, result.Reports)

	releaseSocket()
}

// Validates: R-2.4
func TestRunOnce_TwoMounts_OneFailsOneSucceeds(t *testing.T) {
	rd1 := testStandaloneMount(t, "personal:fail@example.com", "Failing")
	rd2 := testStandaloneMount(t, "personal:ok@example.com", "Working")
	cfg := testOrchestratorConfig(t, rd1, rd2)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	errDelta := errors.New("delta gone")
	okReport := &syncengine.Report{Mode: syncdomain.SyncBidirectional, Uploads: 2}

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if req.Mount.syncRoot() == rd1.SyncRoot {
			return &mockEngine{err: errDelta}, nil
		}

		return &mockEngine{report: okReport}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Startup.Results, 2)
	require.Len(t, result.Reports, 2)

	// Find each mount's report by canonical ID.
	var failReport, okMountReport *MountReport
	for i := range result.Reports {
		if result.Reports[i].Identity.CanonicalID == rd1.CanonicalID {
			failReport = result.Reports[i]
		} else {
			okMountReport = result.Reports[i]
		}
	}

	require.NotNil(t, failReport)
	require.ErrorIs(t, failReport.Err, errDelta)
	assert.Nil(t, failReport.Report)

	require.NotNil(t, okMountReport)
	require.NoError(t, okMountReport.Err)
	assert.Equal(t, 2, okMountReport.Report.Uploads)
}

// Validates: R-2.4.8
//
//nolint:funlen // Final-drain regression keeps parent and child lifecycle setup in one scenario.
func TestRunOnce_FinalDrainChildRunsBidirectionalFullReconcileAndReleasesAfterSuccess(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:final-drain@example.com", "Parent")
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-drain", "Shortcuts/Docs")
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	childID := child.ChildMountID
	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	childRoot := filepath.Join(parent.SyncRoot, "Shortcuts", "Docs")
	child.Engine.LocalRoot = childRoot
	require.NoError(t, os.MkdirAll(childRoot, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(childRoot, "local-change.txt"), []byte("pending upload"), 0o600))
	seedShortcutChildStateArtifactsForTest(t, cfg.DataDir, &parent, &child, true)

	orch := NewOrchestrator(cfg)

	type runCall struct {
		mountID string
		mode    syncdomain.SyncMode
		opts    syncengine.RunOptions
	}
	var callsMu sync.Mutex
	calls := make([]runCall, 0, 2)
	cleanupAckRef := testShortcutChildAckRef(t, "binding-drain")
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		ackDrainFn := func(context.Context, syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
			return syncshortcut.ShortcutChildWorkSnapshot{}, nil
		}
		ackCleanupFn := func(context.Context, syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
			return syncshortcut.ShortcutChildWorkSnapshot{}, nil
		}
		if req.Mount.projectionKind() == MountProjectionStandalone {
			ackDrainFn = func(_ context.Context, ack syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
				assert.False(t, ack.Ref.IsZero())
				//nolint:testifylint // the ack runs on the pass's goroutine, where require cannot end the test
				if !assert.NoError(t, os.RemoveAll(childRoot)) {
					return syncshortcut.ShortcutChildWorkSnapshot{}, assert.AnError
				}
				snapshot := cleanupRequestSnapshot(
					parent.CanonicalID.String(),
					syncshortcut.ShortcutChildCleanupCommand{
						ChildMountID: childID,
						LocalRoot:    childRoot,
						Reason:       syncshortcut.ShortcutChildArtifactCleanupParentRemoved,
						AckRef:       cleanupAckRef,
					},
				)
				return snapshot, nil
			}
			ackCleanupFn = func(_ context.Context, ack syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
				assert.False(t, ack.Ref.IsZero())
				snapshot := syncshortcut.ShortcutChildWorkSnapshot{NamespaceID: parent.CanonicalID.String()}
				return snapshot, nil
			}
		}
		return &mockEngine{
			ackDrainFn:   ackDrainFn,
			ackCleanupFn: ackCleanupFn,
			runOnceFn: func(ctx context.Context, mode syncdomain.SyncMode, opts syncengine.RunOptions) (*syncengine.Report, error) {
				if req.Mount.projectionKind() == MountProjectionStandalone {
					if !assert.NotNil(t, req.Mount.shortcutChildWorkSink()) {
						return nil, assert.AnError
					}
					if err := req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(parent.CanonicalID.String(), child)); err != nil {
						return nil, err
					}
				}
				callsMu.Lock()
				calls = append(calls, runCall{
					mountID: req.Mount.id().String(),
					mode:    mode,
					opts:    opts,
				})
				callsMu.Unlock()
				return &syncengine.Report{Mode: mode, Succeeded: 1}, nil
			},
		}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncDownloadOnly, syncengine.RunOptions{})

	require.Len(t, result.Reports, 2)
	callsMu.Lock()
	callsSnapshot := append([]runCall(nil), calls...)
	callsMu.Unlock()
	require.Len(t, callsSnapshot, 2)
	var parentCall, childCall *runCall
	for i := range callsSnapshot {
		if callsSnapshot[i].mountID == parent.CanonicalID.String() {
			parentCall = &callsSnapshot[i]
		}
		if callsSnapshot[i].mountID == childID {
			childCall = &callsSnapshot[i]
		}
	}
	require.NotNil(t, parentCall)
	assert.Equal(t, syncdomain.SyncDownloadOnly, parentCall.mode)
	assert.False(t, parentCall.opts.FullReconcile)
	assert.False(t, parentCall.opts.ReleaseLocalTree, "a drive is never released")
	require.NotNil(t, childCall)
	assert.Equal(t, syncdomain.SyncBidirectional, childCall.mode)
	assert.True(t, childCall.opts.FullReconcile)
	assert.True(t, childCall.opts.ReleaseLocalTree, "the drain ends by releasing the local tree")
	assert.NoDirExists(t, childRoot)
	assertShortcutChildArtifactsPurgedForTest(t, cfg.DataDir, &parent, &child, true)
}

// Validates: R-2.1.5, R-2.4.8
func TestBuildEngineWork_FinalDrainChildPreservesDryRunOption(t *testing.T) {
	t.Parallel()

	orch := NewOrchestrator(testOrchestratorConfig(t))
	mount := testFinalDrainMount(t, "child-dry-run", "binding-dry-run")

	var gotMode syncdomain.SyncMode
	var gotOpts syncengine.RunOptions
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runOnceFn: func(_ context.Context, mode syncdomain.SyncMode, opts syncengine.RunOptions) (*syncengine.Report, error) {
				gotMode = mode
				gotOpts = opts
				return &syncengine.Report{Mode: mode, DryRun: opts.DryRun}, nil
			},
		}, nil
	}

	work, err := orch.buildEngineWork(
		t.Context(),
		mount,
		nil,
		syncdomain.SyncDownloadOnly,
		syncengine.RunOptions{DryRun: true},
	)
	require.NoError(t, err)

	report, err := work.fn(t.Context())
	require.NoError(t, err)
	require.NotNil(t, report)
	assert.Equal(t, syncdomain.SyncBidirectional, gotMode)
	assert.True(t, gotOpts.FullReconcile)
	assert.True(t, gotOpts.ReleaseLocalTree)
	assert.True(t, gotOpts.DryRun)
	assert.True(t, report.DryRun)
}

// Validates: R-2.4.8
func TestRunOnce_FinalDrainChildFailureKeepsProjectionReserved(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:final-drain-fail@example.com", "Parent")
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-drain", "Shortcuts/Docs")
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	childID := child.ChildMountID

	childRoot := filepath.Join(parent.SyncRoot, "Shortcuts", "Docs")
	child.Engine.LocalRoot = childRoot
	require.NoError(t, os.MkdirAll(childRoot, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(childRoot, "local-change.txt"), []byte("pending upload"), 0o600))

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	seedShortcutChildStateArtifactsForTest(t, cfg.DataDir, &parent, &child, false)
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runOnceFn: func(ctx context.Context, mode syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
				if req.Mount.projectionKind() == MountProjectionStandalone {
					if !assert.NotNil(t, req.Mount.shortcutChildWorkSink()) {
						return nil, assert.AnError
					}
					if err := req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(parent.CanonicalID.String(), child)); err != nil {
						return nil, err
					}
				}
				report := &syncengine.Report{Mode: mode}
				if req.Mount.id().String() == childID {
					report.Failed = 1
					report.LastPassFailed = 1
					report.Errors = []error{errors.New("upload blocked")}
				}
				return report, nil
			},
		}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.Len(t, result.Reports, 2)
	assert.DirExists(t, childRoot)
	assert.FileExists(t, config.MountStatePathForDataDir(cfg.DataDir, childID))
}

// Validates: R-2.4.8
func TestRunOnce_ParentCleanupRequestPurgesShortcutChildStateArtifacts(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:manual-discard@example.com", "Parent")
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-discard", "Shortcuts/Docs")
	child.Engine.LocalRoot = filepath.Join(parent.SyncRoot, "Shortcuts", "Docs")

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	seedShortcutChildStateArtifactsForTest(t, cfg.DataDir, &parent, &child, true)
	orch := NewOrchestrator(cfg)
	cleanupAckRef := testShortcutChildAckRef(t, "binding-discard")
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		assert.Equal(t, MountProjectionStandalone, req.Mount.projectionKind())
		return &mockEngine{
			runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
				if req.Mount.shortcutChildWorkSink() == nil {
					return nil, errors.New("missing parent child work sink")
				}
				err := req.Mount.shortcutChildWorkSink()(ctx, cleanupRequestSnapshot(
					parent.CanonicalID.String(),
					syncshortcut.ShortcutChildCleanupCommand{
						ChildMountID: child.ChildMountID,
						LocalRoot:    child.Engine.LocalRoot,
						Reason:       syncshortcut.ShortcutChildArtifactCleanupParentRemoved,
						AckRef:       cleanupAckRef,
					},
				))
				return &syncengine.Report{}, err
			},
			ackCleanupFn: func(_ context.Context, ack syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
				assert.False(t, ack.Ref.IsZero())
				snapshot := syncshortcut.ShortcutChildWorkSnapshot{NamespaceID: parent.CanonicalID.String()}
				return snapshot, nil
			},
		}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.Len(t, result.Reports, 1)
	assertShortcutChildArtifactsPurgedForTest(t, cfg.DataDir, &parent, &child, true)
}

// Validates: R-2.4.8
func TestRunOnce_DropsStaleChildSkipAfterParentPublishesRunnableChild(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:stale-child-skip@example.com", "Parent")
	runnableChild := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-stale", "Shortcuts/Docs")
	childID := runnableChild.ChildMountID

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	var childRan atomic.Bool
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		switch req.Mount.projectionKind() {
		case MountProjectionStandalone:
			return &mockEngine{
				runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
					if req.Mount.shortcutChildWorkSink() == nil {
						return nil, errors.New("missing parent child work sink")
					}
					err := req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(parent.CanonicalID.String(), runnableChild))
					return &syncengine.Report{}, err
				},
			}, nil
		case MountProjectionChild:
			assert.Equal(t, childID, req.Mount.id().String())
			childRan.Store(true)
			return &mockEngine{report: &syncengine.Report{Mode: syncdomain.SyncBidirectional, Downloads: 1}}, nil
		default:
			return nil, fmt.Errorf("unexpected projection %s", req.Mount.projectionKind())
		}
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	assert.True(t, childRan.Load())
	require.Len(t, result.Reports, 2)
	assert.Empty(t, result.Startup.SkippedResults())

	var childStartup *MountStartupResult
	for i := range result.Startup.Results {
		if result.Startup.Results[i].Identity.MountID == childID {
			childStartup = &result.Startup.Results[i]
			break
		}
	}
	require.NotNil(t, childStartup)
	assert.Equal(t, MountStartupRunnable, childStartup.Status)
	assert.NoError(t, childStartup.Err)
}

// Validates: R-2.4.8
func TestRunOnce_UsesFinalParentSnapshotInsteadOfIntermediateSkip(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:intermediate-child-skip@example.com", "Parent")
	runnableChild := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-final", "Shortcuts/Docs")
	childID := runnableChild.ChildMountID

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	var childRan atomic.Bool
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		switch req.Mount.projectionKind() {
		case MountProjectionStandalone:
			return &mockEngine{
				runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
					if !assert.NotNil(t, req.Mount.shortcutChildWorkSink()) {
						return nil, assert.AnError
					}
					if !assert.NoError(t, req.Mount.shortcutChildWorkSink()(ctx, syncshortcut.ShortcutChildWorkSnapshot{
						NamespaceID: parent.CanonicalID.String(),
					})) {
						return nil, assert.AnError
					}
					if !assert.NoError(t, req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(parent.CanonicalID.String(), runnableChild))) {
						return nil, assert.AnError
					}
					return &syncengine.Report{}, nil
				},
			}, nil
		case MountProjectionChild:
			assert.Equal(t, childID, req.Mount.id().String())
			childRan.Store(true)
			return &mockEngine{report: &syncengine.Report{Mode: syncdomain.SyncBidirectional, Downloads: 1}}, nil
		default:
			return nil, fmt.Errorf("unexpected projection %s", req.Mount.projectionKind())
		}
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	assert.True(t, childRan.Load())
	require.Len(t, result.Reports, 2)
	assert.Empty(t, result.Startup.SkippedResults())
}

// Validates: R-2.4
func TestRunOnce_InitialStartupFailureDoesNotBlockRunnableMount(t *testing.T) {
	rd := testStandaloneMount(t, "personal:healthy@example.com", "Healthy")
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.InitialStartupResults = []MountStartupResult{{
		SelectionIndex: 1,
		DisplayName:    "Bad",
		Status:         MountStartupFatal,
		Err:            errors.New("compile standalone mount config: bad min_free_space"),
	}}

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{report: &syncengine.Report{Mode: syncdomain.SyncBidirectional, Uploads: 1}}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Startup.Results, 2)
	require.Len(t, result.Reports, 1)
	assert.Equal(t, MountStartupFatal, result.Startup.Results[0].Status)
	require.Error(t, result.Startup.Results[0].Err)
	assert.Contains(t, result.Startup.Results[0].Err.Error(), "bad min_free_space")
	assert.Equal(t, MountStartupRunnable, result.Startup.Results[1].Status)
	assert.NotEqual(t, result.Startup.Results[0].SelectionIndex, result.Startup.Results[1].SelectionIndex)
	assert.Equal(t, testStandaloneMountIdentity(rd.CanonicalID), result.Reports[0].Identity)
	assert.Equal(t, result.Startup.Results[1].SelectionIndex, result.Reports[0].SelectionIndex)
}

// Validates: R-2.4, R-6.8
func TestRunOnce_PanicRecovery(t *testing.T) {
	rd1 := testStandaloneMount(t, "personal:panic@example.com", "Panicking")
	rd2 := testStandaloneMount(t, "personal:stable@example.com", "Stable")
	cfg := testOrchestratorConfig(t, rd1, rd2)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	stableReport := &syncengine.Report{Mode: syncdomain.SyncBidirectional, Downloads: 1}

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if req.Mount.syncRoot() == rd1.SyncRoot {
			return &mockEngine{shouldPanic: true}, nil
		}

		return &mockEngine{report: stableReport}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Startup.Results, 2)
	require.Len(t, result.Reports, 2)

	var panicReport, stableMountReport *MountReport
	for i := range result.Reports {
		if result.Reports[i].Identity.CanonicalID == rd1.CanonicalID {
			panicReport = result.Reports[i]
		} else {
			stableMountReport = result.Reports[i]
		}
	}

	require.NotNil(t, panicReport)
	require.Error(t, panicReport.Err)
	assert.Contains(t, panicReport.Err.Error(), "panic")
	assert.Nil(t, panicReport.Report)

	require.NotNil(t, stableMountReport)
	require.NoError(t, stableMountReport.Err)
	assert.Equal(t, 1, stableMountReport.Report.Downloads)
}

// Validates: R-2.8.5
func TestPrepareMountWork_ThreadsWebsocketConfig(t *testing.T) {
	rd := testStandaloneMount(t, "personal:websocket@example.com", "Websocket")
	rd.EnableWebsocket = true
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)
	var captured *engineFactoryRequest
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		captured = &req
		return &mockEngine{report: &syncengine.Report{}}, nil
	}

	mounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts)
	require.NoError(t, err)

	work, summary, reports := orch.prepareRunOnceWork(
		t.Context(),
		syncdomain.SyncBidirectional,
		mounts,
		nil,
		syncengine.RunOptions{},
		nil,
		nil,
	)
	require.Len(t, work, 1)
	require.Len(t, summary.Results, 1)
	require.Len(t, reports, 1)
	require.Nil(t, reports[0])

	_, err = work[0].work.fn(t.Context())
	require.NoError(t, err)
	require.NotNil(t, captured)
	assert.True(t, captured.Mount.enableWebsocket())
	assert.True(t, captured.VerifyDrive)
	assert.NotNil(t, captured.Session)
	assert.NotNil(t, captured.Session.Meta)
}

// Validates: R-2.8.5
func TestStartWatchRunner_ThreadsWebsocketConfig(t *testing.T) {
	rd := testStandaloneMount(t, "personal:watch-websocket@example.com", "WatchWebsocket")
	rd.EnableWebsocket = true
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)
	var captured *engineFactoryRequest
	started := make(chan struct{}, 1)
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		captured = &req
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				select {
				case started <- struct{}{}:
				default:
				}
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	mounts, err := buildStandaloneMountSpecs([]StandaloneMountConfig{rd})
	require.NoError(t, err)

	wr, err := orch.startWatchRunner(ctx, mounts[0], 1, syncdomain.SyncDownloadOnly, syncengine.WatchOptions{}, nil)
	require.NoError(t, err)
	require.NotNil(t, captured)
	assert.True(t, captured.Mount.enableWebsocket())
	assert.True(t, captured.VerifyDrive)
	assert.NotNil(t, captured.Session)
	assert.NotNil(t, captured.Session.Meta)
	assert.Equal(t, rd.RemoteRootItemID, captured.Mount.remoteRootItemID())
	assert.Equal(t, rd.CanonicalID.Email(), captured.Mount.accountEmail())

	receiveWithin(t, started, "the watch runner to start")

	wr.cancel()
	receiveWithin(t, wr.done, "the canceled watch runner to return")
	require.NoError(t, wr.engine.Close(t.Context()))
}

// A watch runner starts no engine for an account the catalog no longer
// holds: after another command changed the account's email (or logged it
// out), the mount still carries the old ID until the watch reloads, and an
// engine started under it would open a fresh store under the old name. A
// catalog that cannot be read starts nothing either.
//
// Validates: R-3.7.3, R-3.7.5
func TestRunner_DoesNotStartAnEngineForAnAccountTheCatalogNoLongerHolds(t *testing.T) {
	rd := testStandaloneMount(t, "personal:watch-renamed@example.com", "Renamed")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	mounts, err := buildStandaloneMountSpecs([]StandaloneMountConfig{rd})
	require.NoError(t, err)

	for _, tc := range []struct {
		name    string
		answer  func(driveid.CanonicalID) (bool, error)
		wantErr string
	}{
		{
			name: "not in the catalog", answer: func(driveid.CanonicalID) (bool, error) { return false, nil },
			wantErr: "no longer signed in under this name",
		},
		{name: "catalog unreadable", answer: func(driveid.CanonicalID) (bool, error) {
			return false, errors.New("catalog damaged")
		}, wantErr: "catalog damaged"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
			cfg.Runtime.TokenSourceFn = stubTokenSourceFn
			var asked []driveid.CanonicalID
			cfg.AccountInCatalog = func(account driveid.CanonicalID) (bool, error) {
				asked = append(asked, account)
				return tc.answer(account)
			}
			orch := NewOrchestrator(cfg)
			engines := 0
			orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
				engines++
				return &mockEngine{}, nil
			}

			wr, startErr := orch.startWatchRunner(t.Context(), mounts[0], 1, syncdomain.SyncDownloadOnly, syncengine.WatchOptions{}, nil)

			require.ErrorContains(t, startErr, tc.wantErr)
			assert.Nil(t, wr)
			assert.Zero(t, engines, "no engine is built")
			assert.Equal(t, []driveid.CanonicalID{rd.CanonicalID}, asked, "the mount's account is asked about")
		})
	}
}

// Validates: R-2.4.8
func TestStartWatchRunner_FinalDrainRunsOnceBidirectionalFullReconcile(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:watch-final-drain@example.com", "Parent")
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-drain", "Shortcuts/Docs")
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	childID := child.ChildMountID
	snapshots := testParentSnapshots(&parent, child)

	decisions, err := buildRuntimeWork([]StandaloneMountConfig{parent}, snapshots, t.TempDir())
	require.NoError(t, err)
	var childMount *mountSpec
	for i := range decisions.Mounts {
		if decisions.Mounts[i].id().String() == childID {
			childMount = decisions.Mounts[i]
			break
		}
	}
	require.NotNil(t, childMount)
	require.True(t, childMount.isFinalDrainChild())

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	captured := make(chan struct {
		mode syncdomain.SyncMode
		opts syncengine.RunOptions
	}, 1)
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runOnceFn: func(_ context.Context, mode syncdomain.SyncMode, opts syncengine.RunOptions) (*syncengine.Report, error) {
				captured <- struct {
					mode syncdomain.SyncMode
					opts syncengine.RunOptions
				}{mode: mode, opts: opts}
				return &syncengine.Report{Mode: mode}, nil
			},
		}, nil
	}

	runnerEvents := make(chan watchRunnerEvent, 1)
	wr, err := orch.startWatchRunner(
		t.Context(),
		childMount,
		1,
		syncdomain.SyncDownloadOnly,
		syncengine.WatchOptions{},
		runnerEvents,
	)
	require.NoError(t, err)
	defer func() {
		require.NoError(t, wr.engine.Close(t.Context()))
	}()

	call := receiveWithin(t, captured, "the final-drain runner to run")
	assert.Equal(t, syncdomain.SyncBidirectional, call.mode)
	assert.True(t, call.opts.FullReconcile)
	assert.True(t, call.opts.ReleaseLocalTree)
	event := receiveWithin(t, runnerEvents, "the final-drain runner to report completion")
	assert.Equal(t, mountID(childID), event.mountID)
	require.NoError(t, event.err)
	require.NotNil(t, event.report)
	receiveWithin(t, wr.done, "the final-drain runner to return after reporting completion")
}

// Validates: R-2.4.8
func TestHandleFinalDrainWatchRunnerEvent_DoesNotAckParentWhenDrainErrs(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:watch-final-drain-error@example.com", "Parent")
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-drain", "Shortcuts/Docs")
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	childID := child.ChildMountID

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	childWork := newParentChildWorkSnapshots()
	seedShortcutChildRunCommand(childWork, &parent, &child)

	parentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts)
	require.NoError(t, err)
	decisions, err := orch.buildRuntimeWorkFromParentSnapshots(parentMounts, childWork.forParents(parentMounts))
	require.NoError(t, err)
	var parentMount, childMount *mountSpec
	for i := range decisions.Mounts {
		if decisions.Mounts[i].id().String() == parent.CanonicalID.String() {
			parentMount = decisions.Mounts[i]
		}
		if decisions.Mounts[i].id().String() == childID {
			childMount = decisions.Mounts[i]
		}
	}
	require.NotNil(t, parentMount)
	require.NotNil(t, childMount)

	ackCount := 0
	parentEngine := &mockEngine{
		ackDrainFn: func(context.Context, syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
			ackCount++
			return syncshortcut.ShortcutChildWorkSnapshot{}, nil
		},
	}
	runners := map[mountID]*watchRunner{
		parentMount.id(): {
			mount:  parentMount,
			engine: parentEngine,
		},
	}
	wr := &watchRunner{
		mount: childMount,
	}

	err = orch.handleFinalDrainWatchRunnerEvent(t.Context(), runners, wr, watchRunnerEvent{
		mountID: childMount.id(),
		report:  &syncengine.Report{},
		err:     fmt.Errorf("opening child root: %w", syncdomain.ErrMountRootUnavailable),
	}, childWork)

	require.ErrorIs(t, err, errFinalDrainKept)
	assert.Equal(t, 0, ackCount)
	publication := childWork.latestFor(mountID(parent.CanonicalID.String()))
	require.Len(t, publication.RunCommands, 1)
	assert.Equal(t, syncshortcut.ShortcutChildRunModeFinalDrain, publication.RunCommands[0].Mode)
}

// Two shared folders were removed online and one's last sync ends: watch mode
// says nothing about the other, whose own is still running. It said that it
// keeps the other's local copy.
//
// Validates: R-2.4.8
func TestHandleFinalDrainWatchRunnerEvent_SaysNothingOfADrainStillRunning(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:watch-two-drains@example.com", "Parent")
	parentID := mountID(parent.CanonicalID.String())
	ended := testChildRecord(t, parentID, "binding-ended", "Shortcuts/Ended")
	ended.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	running := testChildRecord(t, parentID, "binding-running", "Shortcuts/Running")
	running.Mode = syncshortcut.ShortcutChildRunModeFinalDrain

	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	childWork := newParentChildWorkSnapshots()
	childWork.receive(parentID, processSnapshotForParent(&parent, ended, running))

	parentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts)
	require.NoError(t, err)
	decisions, err := orch.buildRuntimeWorkFromParentSnapshots(parentMounts, childWork.forParents(parentMounts))
	require.NoError(t, err)
	at := slices.IndexFunc(decisions.Mounts, func(mount *mountSpec) bool { return mount.id().String() == ended.ChildMountID })
	require.NotEqual(t, -1, at)

	err = orch.handleFinalDrainWatchRunnerEvent(t.Context(), nil, &watchRunner{mount: decisions.Mounts[at]}, watchRunnerEvent{
		mountID: mountID(ended.ChildMountID),
		err:     errors.New("sync did not finish"),
	}, childWork)

	require.ErrorIs(t, err, errFinalDrainKept)
	notices := keptDrainNotices(capture)
	require.Len(t, notices, 1)
	assert.Contains(t, notices[0].Message, "Ended")
}

// Validates: R-2.4
func TestRunOnce_ContextCanceled(t *testing.T) {
	rd := testStandaloneMount(t, "personal:cancel@example.com", "Cancel")
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{err: context.Canceled}, nil
	}

	result := orch.RunOnce(ctx, syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Reports, 1)
	assert.ErrorIs(t, result.Reports[0].Err, context.Canceled)
}

// Validates: R-2.4
func TestRunOnce_EngineFactoryError(t *testing.T) {
	rd := testStandaloneMount(t, "personal:factory-err@example.com", "FactoryErr")
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return nil, errors.New("db init failed")
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Startup.SkippedResults(), 1)
	require.Empty(t, result.Reports)
	require.Error(t, result.Startup.SkippedResults()[0].Err)
	assert.Contains(t, result.Startup.SkippedResults()[0].Err.Error(), "db init failed")
}

// Validates: R-6.10.7
func TestRunOnce_EngineFactoryError_IsolatesAffectedMount(t *testing.T) {
	rd1 := testStandaloneMount(t, "personal:storefail@example.com", "StoreFail")
	rd2 := testStandaloneMount(t, "personal:healthy@example.com", "Healthy")
	cfg := testOrchestratorConfig(t, rd1, rd2)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	okReport := &syncengine.Report{Mode: syncdomain.SyncBidirectional, Downloads: 1}

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if req.Mount.syncRoot() == rd1.SyncRoot {
			return nil, errors.New("open sync store: corrupted database")
		}

		return &mockEngine{report: okReport}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Startup.Results, 2)
	require.Len(t, result.Reports, 1)

	var failedResult *MountStartupResult
	var healthyReport *MountReport
	for i := range result.Startup.Results {
		if result.Startup.Results[i].Identity.CanonicalID == rd1.CanonicalID {
			failedResult = &result.Startup.Results[i]
		}
	}
	for i := range result.Reports {
		if result.Reports[i].Identity.CanonicalID == rd2.CanonicalID {
			healthyReport = result.Reports[i]
		}
	}

	require.NotNil(t, failedResult)
	require.Error(t, failedResult.Err)
	assert.Contains(t, failedResult.Err.Error(), "open sync store")
	assert.Equal(t, MountStartupFatal, failedResult.Status)

	require.NotNil(t, healthyReport)
	require.NoError(t, healthyReport.Err)
	require.NotNil(t, healthyReport.Report)
	assert.Equal(t, 1, healthyReport.Report.Downloads)
}

// Validates: R-2.4
func TestRunOnce_PublishesParentChildWorkSnapshotBeforeStartingChildren(t *testing.T) {
	parent := testStandaloneMount(t, "personal:bootstrap@example.com", "Bootstrap")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	bindingID := "binding-bootstrap"
	childID := config.ChildMountID(parent.CanonicalID.String(), bindingID)
	var startup atomic.Bool
	var parentRan atomic.Bool
	var runMountsMu sync.Mutex
	runMounts := make([]mountID, 0)
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), bindingID, "Shortcuts/Bootstrap")
	child.Engine.LocalRoot = filepath.Join(parent.SyncRoot, "Shortcuts", "Bootstrap")
	child.Engine.RemoteDriveID = testChildRemoteDriveID
	child.Engine.RemoteItemID = testChildRemoteRootID
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if req.Mount.projectionKind() == MountProjectionStandalone {
			return &mockEngine{
				runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
					if !assert.False(t, startup.Swap(true), "parent child work sink published more than once") {
						return nil, assert.AnError
					}
					if !assert.NotNil(t, req.Mount.shortcutChildWorkSink()) {
						return nil, assert.AnError
					}
					//nolint:testifylint // the run is on the pass's goroutine, where require cannot end the test
					if !assert.NoError(t, req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(
						req.Mount.id().String(),
						child,
					))) {
						return nil, assert.AnError
					}
					runMountsMu.Lock()
					runMounts = append(runMounts, req.Mount.id())
					runMountsMu.Unlock()
					parentRan.Store(true)
					return &syncengine.Report{}, nil
				},
			}, nil
		}

		if !assert.True(t, startup.Load(), "child engine started before parent snapshot") {
			return nil, assert.AnError
		}
		runMountsMu.Lock()
		runMounts = append(runMounts, req.Mount.id())
		runMountsMu.Unlock()
		return &mockEngine{report: &syncengine.Report{}}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.True(t, startup.Load())
	require.Len(t, result.Reports, 2)
	assert.True(t, parentRan.Load())
	runMountsMu.Lock()
	runMountsSnapshot := append([]mountID(nil), runMounts...)
	runMountsMu.Unlock()
	assert.Contains(t, runMountsSnapshot, mountID(parent.CanonicalID.String()))
	assert.Contains(t, runMountsSnapshot, mountID(childID))
}

// Validates: R-2.4.8
func TestRunOnce_StartsParentChildrenWithoutWaitingForOtherParents(t *testing.T) {
	parentA := testStandaloneMount(t, "personal:parent-a@example.com", "ParentA")
	parentB := testStandaloneMount(t, "personal:parent-b@example.com", "ParentB")
	setupXDGIsolation(t, parentA.CanonicalID, parentB.CanonicalID)

	cfg := testOrchestratorConfig(t, parentA, parentB)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	child := testChildRecord(t, mountID(parentA.CanonicalID.String()), "binding-a", "Shortcuts/A")
	childID := child.ChildMountID
	parentBStarted := make(chan struct{})
	releaseParentB := make(chan struct{})
	childStarted := make(chan struct{})
	var parentBDone atomic.Bool
	var childStartedOnce sync.Once
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		switch req.Mount.id().String() {
		case parentA.CanonicalID.String():
			return &mockEngine{
				runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
					if req.Mount.shortcutChildWorkSink() == nil {
						return nil, errors.New("missing parent child work sink")
					}
					err := req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(parentA.CanonicalID.String(), child))
					return &syncengine.Report{}, err
				},
			}, nil
		case parentB.CanonicalID.String():
			return &mockEngine{
				runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
					close(parentBStarted)
					select {
					case <-releaseParentB:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					parentBDone.Store(true)
					return &syncengine.Report{}, nil
				},
			}, nil
		case childID:
			return &mockEngine{
				runOnceFn: func(context.Context, syncdomain.SyncMode, syncengine.RunOptions) (*syncengine.Report, error) {
					assert.False(t, parentBDone.Load(), "child should start before unrelated parent finishes")
					childStartedOnce.Do(func() { close(childStarted) })
					return &syncengine.Report{}, nil
				},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected mount %s", req.Mount.id())
		}
	}

	result, finished := runOnceInBackground(t, orch)

	receiveWithin(t, parentBStarted, "parent B to start")
	receiveWithin(t, childStarted, "parent A's child to start while parent B still runs")
	close(releaseParentB)

	require.NoError(t, receiveWithin(t, finished, "RunOnce to finish"))
	require.Len(t, result.Reports, 3)
	assert.Empty(t, result.Startup.SkippedResults())
}

// Validates: R-2.4.8
func TestRunOnce_StartsParentChildrenAfterPublishingParentSafePoint(t *testing.T) {
	parent := testStandaloneMount(t, "personal:parent-publishing@example.com", "Parent")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-publish", "Shortcuts/Publish")
	childID := child.ChildMountID
	releaseParent := make(chan struct{})
	childStarted := make(chan struct{})
	var parentReturned atomic.Bool
	var childStartedOnce sync.Once
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		switch req.Mount.id().String() {
		case parent.CanonicalID.String():
			return &mockEngine{
				runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
					if req.Mount.shortcutChildWorkSink() == nil {
						return nil, errors.New("missing parent child work sink")
					}
					if err := req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(parent.CanonicalID.String(), child)); err != nil {
						return nil, err
					}
					select {
					case <-releaseParent:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					parentReturned.Store(true)
					return &syncengine.Report{}, nil
				},
			}, nil
		case childID:
			return &mockEngine{
				runOnceFn: func(context.Context, syncdomain.SyncMode, syncengine.RunOptions) (*syncengine.Report, error) {
					assert.True(t, parentReturned.Load(), "child should start after publishing parent returns")
					childStartedOnce.Do(func() { close(childStarted) })
					return &syncengine.Report{}, nil
				},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected mount %s", req.Mount.id())
		}
	}

	result, finished := runOnceInBackground(t, orch)

	select {
	case <-childStarted:
		require.FailNow(t, "child started before parent safe point")
	default:
	}
	close(releaseParent)
	receiveWithin(t, childStarted, "the child to start after the parent's safe point")

	require.NoError(t, receiveWithin(t, finished, "RunOnce to finish"))
	require.Len(t, result.Reports, 2)
}

// Validates: R-2.4.8
func TestRunOnce_EmptySnapshotDoesNotConsumeOneShotChildStart(t *testing.T) {
	parent := testStandaloneMount(t, "personal:empty-then-child@example.com", "Parent")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-later", "Shortcuts/Later")
	childID := child.ChildMountID
	childStarted := make(chan struct{})
	var childStartedOnce sync.Once
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		switch req.Mount.id().String() {
		case parent.CanonicalID.String():
			return &mockEngine{
				runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
					if req.Mount.shortcutChildWorkSink() == nil {
						return nil, errors.New("missing parent child work sink")
					}
					if err := req.Mount.shortcutChildWorkSink()(ctx, syncshortcut.ShortcutChildWorkSnapshot{
						NamespaceID: parent.CanonicalID.String(),
					}); err != nil {
						return nil, err
					}
					if err := req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(parent.CanonicalID.String(), child)); err != nil {
						return nil, err
					}
					return &syncengine.Report{}, nil
				},
			}, nil
		case childID:
			return &mockEngine{
				runOnceFn: func(context.Context, syncdomain.SyncMode, syncengine.RunOptions) (*syncengine.Report, error) {
					childStartedOnce.Do(func() { close(childStarted) })
					return &syncengine.Report{}, nil
				},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected mount %s", req.Mount.id())
		}
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	select {
	case <-childStarted:
	default:
		require.Fail(t, "child did not start after later non-empty publication")
	}
	require.Len(t, result.Reports, 2)
}

// Validates: R-2.4.8
func TestRunOnce_DelaysFinalDrainAckUntilPublishingParentSafePoint(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:final-drain-safe-point@example.com", "Parent")
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-drain-safe", "Shortcuts/Docs")
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	childID := child.ChildMountID

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	seedShortcutChildStateArtifactsForTest(t, cfg.DataDir, &parent, &child, true)
	orch := NewOrchestrator(cfg)

	releaseParent := make(chan struct{})
	childCompleted := make(chan struct{})
	acked := make(chan struct{})
	var childCompletedOnce sync.Once
	var ackedOnce sync.Once
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		switch req.Mount.id().String() {
		case parent.CanonicalID.String():
			return &mockEngine{
				runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
					if req.Mount.shortcutChildWorkSink() == nil {
						return nil, errors.New("missing parent child work sink")
					}
					if err := req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(parent.CanonicalID.String(), child)); err != nil {
						return nil, err
					}
					select {
					case <-releaseParent:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					return &syncengine.Report{}, nil
				},
				ackDrainFn: func(context.Context, syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
					ackedOnce.Do(func() { close(acked) })
					return syncshortcut.ShortcutChildWorkSnapshot{}, nil
				},
			}, nil
		case childID:
			return &mockEngine{
				runOnceFn: func(context.Context, syncdomain.SyncMode, syncengine.RunOptions) (*syncengine.Report, error) {
					childCompletedOnce.Do(func() { close(childCompleted) })
					return &syncengine.Report{Succeeded: 1}, nil
				},
			}, nil
		default:
			return nil, fmt.Errorf("unexpected mount %s", req.Mount.id())
		}
	}

	result, finished := runOnceInBackground(t, orch)

	select {
	case <-childCompleted:
		require.FailNow(t, "final-drain child started before parent safe point")
	default:
	}
	select {
	case <-acked:
		require.FailNow(t, "final-drain ack happened before parent safe point")
	default:
	}
	close(releaseParent)
	receiveWithin(t, childCompleted, "the final-drain child to start after the parent's safe point")
	receiveWithin(t, acked, "the final-drain ack after the parent's safe point")
	require.NoError(t, receiveWithin(t, finished, "RunOnce to finish"))
	require.Len(t, result.Reports, 2)
}

// Validates: R-2.4.8, R-6.3.4
func TestOneShotChildRuns_ContextCancelBeforeParentSafePointSkipsAck(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	parent := testStandaloneMount(t, "personal:cancel-before-safe-point@example.com", "Parent")
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-cancel", "Shortcuts/Docs")
	child.Mode = syncshortcut.ShortcutChildRunModeFinalDrain
	childID := child.ChildMountID

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	parentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts)
	require.NoError(t, err)
	require.Len(t, parentMounts, 1)

	childCompleted := make(chan struct{})
	acked := make(chan struct{})
	var childCompletedOnce sync.Once
	var ackedOnce sync.Once
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if !assert.Equal(t, childID, req.Mount.id().String()) {
			return nil, assert.AnError
		}
		return &mockEngine{
			runOnceFn: func(context.Context, syncdomain.SyncMode, syncengine.RunOptions) (*syncengine.Report, error) {
				childCompletedOnce.Do(func() { close(childCompleted) })
				return &syncengine.Report{Succeeded: 1}, nil
			},
		}, nil
	}

	coordinator := newOneShotChildRuns(orch, syncdomain.SyncBidirectional, syncengine.RunOptions{}, parentMounts)
	coordinator.registerParents([]indexedMountWork{{
		work: mountWork{
			mount: parentMounts[0],
			parentAck: mockShortcutChildAckHandle{
				ackDrainFn: func(context.Context, syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error) {
					ackedOnce.Do(func() { close(acked) })
					return syncshortcut.ShortcutChildWorkSnapshot{}, nil
				},
			},
		},
	}})
	ctx, cancel := context.WithCancel(t.Context())
	require.NoError(t, coordinator.notifyParentSnapshot(
		ctx,
		mountID(parent.CanonicalID.String()),
		processSnapshot(parent.CanonicalID.String(), child),
	))
	cancel()
	coordinator.markParentDone(ctx, mountID(parent.CanonicalID.String()))
	coordinator.wait()

	select {
	case <-childCompleted:
		require.FailNow(t, "child started after cancellation before parent safe point")
	default:
	}
	select {
	case <-acked:
		require.FailNow(t, "final-drain ack happened after context cancellation before parent safe point")
	default:
	}
	reports := coordinator.reports()
	assert.Empty(t, reports)
}

// Validates: R-2.4
func TestRunWatch_PublishesParentChildWorkSnapshotBeforeStartingChildren(t *testing.T) {
	parent := testStandaloneMount(t, "personal:watch-bootstrap@example.com", "WatchBootstrap")
	cfgPath := writeTestConfig(t, parent.CanonicalID)
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfigWithPath(t, cfgPath, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	bindingID := "binding-watch-bootstrap"
	childID := config.ChildMountID(parent.CanonicalID.String(), bindingID)
	startup := false
	childStarted := make(chan struct{})
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), bindingID, "Shortcuts/WatchBootstrap")
	child.Engine.LocalRoot = filepath.Join(parent.SyncRoot, "Shortcuts", "WatchBootstrap")
	child.Engine.RemoteDriveID = testChildRemoteDriveID
	child.Engine.RemoteItemID = testChildRemoteRootID
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		switch req.Mount.projectionKind() {
		case MountProjectionStandalone:
			return &mockEngine{
				runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
					startup = true
					if !assert.NotNil(t, req.Mount.shortcutChildWorkSink()) {
						return assert.AnError
					}
					//nolint:testifylint // the run is on the watch's goroutine, where require cannot end the test
					if !assert.NoError(t, req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(
						req.Mount.id().String(),
						child,
					))) {
						return assert.AnError
					}
					<-ctx.Done()
					return ctx.Err()
				},
			}, nil
		case MountProjectionChild:
			if !assert.True(t, startup, "child engine started before parent snapshot") {
				return nil, assert.AnError
			}
			assert.Equal(t, mountID(childID), req.Mount.id())
			return &mockEngine{
				runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
					close(childStarted)
					<-ctx.Done()
					return ctx.Err()
				},
			}, nil
		default:
			assert.Fail(t, "unexpected mount projection")
		}
		return nil, assert.AnError
	}

	cancel, done := runWatchInBackground(t, orch)

	receiveWithin(t, childStarted, "RunWatch to start the bootstrapped child")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4
func TestRunWatch_ReconcilesChildRunnersFromLiveParentSnapshot(t *testing.T) {
	parent := testStandaloneMount(t, "personal:watch-live-pub@example.com", "WatchLivePub")
	cfgPath := writeTestConfig(t, parent.CanonicalID)
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfigWithPath(t, cfgPath, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	harness := newLiveParentSnapshotWatchHarness(t, orch, &parent, "binding-first", "binding-second")

	cancel, done := runWatchInBackground(t, orch)
	// The parent ignores its context and returns only when released, so a
	// test that fails before it releases the parent still releases it.
	// Registered after the watch's own cleanup, so it runs first.
	releaseParent := sync.OnceFunc(func() { close(harness.parentRelease) })
	t.Cleanup(releaseParent)

	receiveWithin(t, harness.parentStarted, "the parent to start")
	receiveWithin(t, harness.secondStarted, "the second child to start from the live parent snapshot")
	assert.Equal(t, int32(1), harness.parentRunCount.Load())
	releaseParent()
	stopWatch(t, cancel, done)
}

type liveParentSnapshotWatchHarness struct {
	firstStarted   chan struct{}
	secondStarted  chan struct{}
	parentStarted  chan struct{}
	parentRelease  chan struct{}
	parentRunCount atomic.Int32
}

func newLiveParentSnapshotWatchHarness(
	t *testing.T,
	orch *Orchestrator,
	parent *StandaloneMountConfig,
	firstBinding string,
	secondBinding string,
) *liveParentSnapshotWatchHarness {
	t.Helper()

	require.NotNil(t, parent)
	firstChildID := config.ChildMountID(parent.CanonicalID.String(), firstBinding)
	secondChildID := config.ChildMountID(parent.CanonicalID.String(), secondBinding)
	harness := &liveParentSnapshotWatchHarness{
		firstStarted:  make(chan struct{}),
		secondStarted: make(chan struct{}),
		parentStarted: make(chan struct{}),
		parentRelease: make(chan struct{}),
	}
	var firstStartedOnce sync.Once
	var secondStartedOnce sync.Once
	firstSnapshot := shortcutSnapshot(t, parent.CanonicalID.String(), firstBinding, "First")
	secondSnapshot := shortcutSnapshot(t, parent.CanonicalID.String(), secondBinding, "Second")
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		switch req.Mount.projectionKind() {
		case MountProjectionStandalone:
			return harness.parentSnapshotEngine(t, req.Mount, firstSnapshot, secondSnapshot), nil
		case MountProjectionChild:
			return harness.childSnapshotEngine(t, req.Mount.id().String(), firstChildID, secondChildID, &firstStartedOnce, &secondStartedOnce), nil
		default:
			assert.Fail(t, "unexpected mount projection")
		}
		return nil, assert.AnError
	}
	return harness
}

// parentSnapshotEngine publishes first, waits for the first child to start,
// publishes second, and returns when released. A run restarted after a failed
// one counts itself but does not close parentStarted again.
func (h *liveParentSnapshotWatchHarness) parentSnapshotEngine(
	t *testing.T,
	mount *mountSpec,
	first syncshortcut.ShortcutChildWorkSnapshot,
	second syncshortcut.ShortcutChildWorkSnapshot,
) *mockEngine {
	t.Helper()

	return &mockEngine{
		runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
			if h.parentRunCount.Add(1) == 1 {
				close(h.parentStarted)
			}
			if !assert.NotNil(t, mount.shortcutChildWorkSink()) {
				return assert.AnError
			}
			if !assert.NoError(t, mount.shortcutChildWorkSink()(ctx, first)) {
				return assert.AnError
			}
			select {
			case <-h.firstStarted:
			case <-ctx.Done():
				return ctx.Err()
			}
			if !assert.NoError(t, mount.shortcutChildWorkSink()(ctx, second)) {
				return assert.AnError
			}
			<-h.parentRelease
			return nil
		},
	}
}

func (h *liveParentSnapshotWatchHarness) childSnapshotEngine(
	t *testing.T,
	childID string,
	firstChildID string,
	secondChildID string,
	firstStartedOnce *sync.Once,
	secondStartedOnce *sync.Once,
) *mockEngine {
	t.Helper()

	return &mockEngine{
		runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
			switch childID {
			case firstChildID:
				firstStartedOnce.Do(func() { close(h.firstStarted) })
			case secondChildID:
				secondStartedOnce.Do(func() { close(h.secondStarted) })
			default:
				assert.Fail(t, "unexpected child mount", childID)
				return assert.AnError
			}
			<-ctx.Done()
			return ctx.Err()
		},
	}
}

func shortcutSnapshot(
	t *testing.T,
	namespaceID string,
	bindingItemID string,
	alias string,
) syncshortcut.ShortcutChildWorkSnapshot {
	t.Helper()

	return processSnapshot(
		namespaceID,
		syncshortcut.ShortcutChildRunCommand{
			ChildMountID: config.ChildMountID(namespaceID, bindingItemID),
			DisplayName:  alias,
			Engine: syncshortcut.ShortcutChildEngineSpec{
				LocalRoot:     filepath.Join(os.TempDir(), "parent", "Shortcuts", alias),
				RemoteDriveID: testChildRemoteDriveID,
				RemoteItemID:  "remote-child-" + strings.ToLower(alias),
			},
			Mode:   syncshortcut.ShortcutChildRunModeNormal,
			AckRef: testShortcutChildAckRef(t, bindingItemID),
		},
	)
}

// Validates: R-2.4
func TestReconcileWatchRunnersForParentDoesNotTouchOtherParents(t *testing.T) {
	firstParent := testStandaloneMount(t, "personal:watch-scope-a@example.com", "ScopeA")
	secondParent := testStandaloneMount(t, "personal:watch-scope-b@example.com", "ScopeB")
	setupXDGIsolation(t, firstParent.CanonicalID, secondParent.CanonicalID)

	cfg := testOrchestratorConfig(t, firstParent, secondParent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	firstOld := testChildRecord(t, mountID(firstParent.CanonicalID.String()), "binding-old", "Shortcuts/Old")
	firstNew := testChildRecord(t, mountID(firstParent.CanonicalID.String()), "binding-new", "Shortcuts/New")
	secondChild := testChildRecord(t, mountID(secondParent.CanonicalID.String()), "binding-keep", "Shortcuts/Keep")
	childWork := newParentChildWorkSnapshots()
	childWork.receive(mountID(firstParent.CanonicalID.String()), processSnapshot(firstParent.CanonicalID.String(), firstOld))
	childWork.receive(mountID(secondParent.CanonicalID.String()), processSnapshot(secondParent.CanonicalID.String(), secondChild))

	parentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts)
	require.NoError(t, err)
	initialDecisions, err := buildRuntimeWorkForParents(
		parentMounts,
		childWork.forParents(parentMounts),
		t.TempDir(),
		nil,
	)
	require.NoError(t, err)

	var firstOldMount, secondChildMount *mountSpec
	for i := range initialDecisions.Mounts {
		mount := initialDecisions.Mounts[i]
		if mount.projectionKind() != MountProjectionChild {
			continue
		}
		switch mount.id().String() {
		case firstOld.ChildMountID:
			firstOldMount = mount
		case secondChild.ChildMountID:
			secondChildMount = mount
		}
	}
	require.NotNil(t, firstOldMount)
	require.NotNil(t, secondChildMount)

	events := make([]string, 0)
	firstDone := make(chan struct{})
	secondDone := make(chan struct{})
	runners := map[mountID]*watchRunner{
		firstOldMount.id(): {
			mount:  firstOldMount,
			engine: &mockEngine{},
			cancel: func() {
				events = append(events, "stop-first")
				close(firstDone)
			},
			done: firstDone,
		},
		secondChildMount.id(): {
			mount:  secondChildMount,
			engine: &mockEngine{},
			cancel: func() {
				events = append(events, "stop-second")
				close(secondDone)
			},
			done: secondDone,
		},
	}
	nextSnapshot, _ := childWork.receive(
		mountID(firstParent.CanonicalID.String()),
		processSnapshot(firstParent.CanonicalID.String(), firstNew),
	)
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		// The reconcile below calls this on the test's goroutine.
		require.Equal(t, MountProjectionChild, req.Mount.projectionKind())
		assert.Equal(t, firstNew.ChildMountID, req.Mount.id().String())
		events = append(events, "start-first")
		return &mockEngine{}, nil
	}

	require.NoError(t, orch.reconcileWatchRunnersForParent(
		t.Context(),
		mountID(firstParent.CanonicalID.String()),
		nextSnapshot,
		syncdomain.SyncBidirectional,
		syncengine.WatchOptions{},
		runners,
		nil,
		childWork,
	))

	assert.Equal(t, []string{"stop-first", "start-first"}, events)
	assert.Contains(t, runners, secondChildMount.id())
	assert.NotContains(t, runners, firstOldMount.id())
	assert.Contains(t, runners, mountID(firstNew.ChildMountID))
}

// Validates: R-2.4
func TestHandleWatchRunnerEvent_IgnoresStaleParentSnapshotEvents(t *testing.T) {
	parent := testStandaloneMount(t, "personal:watch-stale-event@example.com", "WatchStaleEvent")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	parentID := mountID(parent.CanonicalID.String())
	staleSnapshot := shortcutSnapshot(t, parentID.String(), "binding-stale", "Stale")
	currentSnapshot := shortcutSnapshot(t, parentID.String(), "binding-current", "Current")

	parentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts)
	require.NoError(t, err)
	require.Len(t, parentMounts, 1)
	parentMount := parentMounts[0]

	tests := []struct {
		name            string
		cache           func(*parentChildWorkSnapshots)
		runners         map[mountID]*watchRunner
		eventGeneration uint64
	}{
		{
			name: "parent runner already gone",
			cache: func(childWork *parentChildWorkSnapshots) {
				childWork.receive(parentID, staleSnapshot)
				childWork.forget(parentID)
			},
			runners: map[mountID]*watchRunner{},
		},
		{
			name: "cache has newer publication",
			cache: func(childWork *parentChildWorkSnapshots) {
				childWork.receive(parentID, currentSnapshot)
			},
			runners: map[mountID]*watchRunner{
				parentID: {
					mount:  parentMount,
					engine: &mockEngine{},
					cancel: func() {},
					done:   make(chan struct{}),
				},
			},
		},
		{
			// Validates: R-6.3.9
			// The snapshot equals the cached one, but it was published by
			// the parent runner this one replaced.
			name: "replacement parent runner, equal snapshot, older generation",
			cache: func(childWork *parentChildWorkSnapshots) {
				childWork.receive(parentID, staleSnapshot)
			},
			runners: map[mountID]*watchRunner{
				parentID: {
					mount:      parentMount,
					engine:     &mockEngine{},
					cancel:     func() {},
					done:       make(chan struct{}),
					generation: 2,
				},
			},
			eventGeneration: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			orch := NewOrchestrator(cfg)
			orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
				require.FailNow(t, "stale parent snapshot event started child work")
				return nil, assert.AnError
			}
			childWork := newParentChildWorkSnapshots()
			tt.cache(childWork)

			require.NoError(t, orch.handleWatchRunnerEvent(
				t.Context(),
				watchRunnerEvent{
					mountID:               parentID,
					generation:            tt.eventGeneration,
					parentSnapshot:        staleSnapshot,
					parentSnapshotChanged: true,
				},
				syncdomain.SyncBidirectional,
				syncengine.WatchOptions{},
				tt.runners,
				nil,
				childWork,
			))

			assert.NotContains(t, tt.runners, mountID(config.ChildMountID(parentID.String(), "binding-stale")))
		})
	}
}

// Validates: R-2.4
func TestApplyWatchMountSet_StopsStaleChildBeforeStartingReplacement(t *testing.T) {
	parent := testStandaloneMount(t, "personal:watch-replace@example.com", "WatchReplace")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	parentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts)
	require.NoError(t, err)
	child := testPublishedShortcutChild(t)
	child.Engine.LocalRootIdentity = &syncshortcut.ShortcutRootIdentity{Device: 1, Inode: 2}
	oldDecisions, err := buildRuntimeWorkForParents(parentMounts, testParentSnapshots(&parent, child), t.TempDir(), nil)
	require.NoError(t, err)

	nextChild := child
	nextChild.Engine.LocalRootIdentity = &syncshortcut.ShortcutRootIdentity{Device: 3, Inode: 4}
	nextParentMounts, err := buildStandaloneMountSpecs(cfg.StandaloneMounts)
	require.NoError(t, err)
	newDecisions, err := buildRuntimeWorkForParents(nextParentMounts, testParentSnapshots(&parent, nextChild), t.TempDir(), nil)
	require.NoError(t, err)

	var oldChildMount *mountSpec
	for i := range oldDecisions.Mounts {
		if oldDecisions.Mounts[i].projectionKind() == MountProjectionChild {
			oldChildMount = oldDecisions.Mounts[i]
			break
		}
	}
	require.NotNil(t, oldChildMount)

	events := make([]string, 0)
	oldDone := make(chan struct{})
	runners := map[mountID]*watchRunner{
		oldChildMount.id(): {
			mount:  oldChildMount,
			engine: &mockEngine{},
			cancel: func() {
				events = append(events, "stop-child")
				close(oldDone)
			},
			done: oldDone,
		},
	}
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if req.Mount.projectionKind() == MountProjectionChild {
			// The apply below calls this on the test's goroutine.
			require.Equal(t, []string{"stop-child"}, events)
			events = append(events, "start-child")
		}
		return &mockEngine{}, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	stopped, started, startResults, err := orch.applyWatchMountSet(
		ctx,
		runners,
		newDecisions,
		syncdomain.SyncBidirectional,
		syncengine.WatchOptions{},
		nil,
		newParentChildWorkSnapshots(),
	)
	require.NoError(t, err)

	assert.Empty(t, summarizeStartupResults(startResults).SkippedResults())
	assert.Equal(t, 1, stopped)
	assert.Equal(t, 2, started)
	assert.Equal(t, []string{"stop-child", "start-child"}, events)

	cancel()
	for id, runner := range runners {
		receiveWithin(t, runner.done, "the watch runner of mount "+id.String()+" to return after its context was canceled")
	}
}

// Validates: R-2.4.8
func TestApplyWatchMountSet_ParentRestartClearsSnapshotAndDoesNotRestartChild(t *testing.T) {
	parent := testStandaloneMount(t, "personal:watch-parent-restart@example.com", "WatchRestart")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-restart", "Shortcuts/Restart")
	childWork := newParentChildWorkSnapshots()
	seedShortcutChildRunCommand(childWork, &parent, &child)

	decisions, err := orch.buildRuntimeWorkSet(t.Context(), cfg.StandaloneMounts, nil, childWork)
	require.NoError(t, err)
	var parentMount, childMount *mountSpec
	for _, mount := range decisions.Mounts {
		switch mount.projectionKind() {
		case MountProjectionStandalone:
			parentMount = mount
		case MountProjectionChild:
			childMount = mount
		}
	}
	require.NotNil(t, parentMount)
	require.NotNil(t, childMount)

	parentRestart := parent
	parentRestart.EnableWebsocket = !parent.EnableWebsocket
	nextCfg := testOrchestratorConfig(t, parentRestart)
	nextDecisions, err := orch.buildRuntimeWorkSet(t.Context(), nextCfg.StandaloneMounts, nil, childWork)
	require.NoError(t, err)

	events := make([]string, 0, 3)
	parentDone := make(chan struct{})
	childDone := make(chan struct{})
	runners := map[mountID]*watchRunner{
		parentMount.id(): {
			mount:  parentMount,
			engine: &mockEngine{},
			cancel: func() {
				events = append(events, "stop-parent")
				close(parentDone)
			},
			done: parentDone,
		},
		childMount.id(): {
			mount:  childMount,
			engine: &mockEngine{},
			cancel: func() {
				events = append(events, "stop-child")
				close(childDone)
			},
			done: childDone,
		},
	}
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		// The apply below calls this on the test's goroutine.
		require.Equal(t, MountProjectionStandalone, req.Mount.projectionKind())
		events = append(events, "start-parent")
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	stopped, started, startResults, err := orch.applyWatchMountSet(
		ctx,
		runners,
		nextDecisions,
		syncdomain.SyncBidirectional,
		syncengine.WatchOptions{},
		nil,
		childWork,
	)
	require.NoError(t, err)

	assert.Empty(t, summarizeStartupResults(startResults).SkippedResults())
	assert.Equal(t, 2, stopped)
	assert.Equal(t, 1, started)
	assert.Equal(t, []string{"stop-child", "stop-parent", "start-parent"}, events)
	assert.NotContains(t, runners, childMount.id())
	assert.Empty(t, childWork.latestFor(parentMount.id()).RunCommands)

	cancel()
	for id, runner := range runners {
		runner.cancel()
		receiveWithin(t, runner.done, "the canceled watch runner of mount "+id.String()+" to return")
	}
}

// Validates: R-2.4
func TestHandleWatchRunnerEvent_ParentExitStopsChildrenAndForgetsCachedSnapshot(t *testing.T) {
	parent := testStandaloneMount(t, "personal:parent-exit@example.com", "ParentExit")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	clock := newTestClock()
	orch.now = clock.now

	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-exit", "Shortcuts/Exit")
	childWork := newParentChildWorkSnapshots()
	seedShortcutChildRunCommand(childWork, &parent, &child)
	decisions, err := orch.buildRuntimeWorkSet(t.Context(), cfg.StandaloneMounts, cfg.InitialStartupResults, childWork)
	require.NoError(t, err)
	require.Len(t, decisions.Mounts, 2)

	var parentMount, childMount *mountSpec
	for _, mount := range decisions.Mounts {
		switch mount.projectionKind() {
		case MountProjectionStandalone:
			parentMount = mount
		case MountProjectionChild:
			childMount = mount
		}
	}
	require.NotNil(t, parentMount)
	require.NotNil(t, childMount)

	parentRunnerDone := make(chan struct{})
	close(parentRunnerDone)
	childDone := make(chan struct{})
	childCanceled := false
	runners := map[mountID]*watchRunner{
		parentMount.id(): {
			mount:  parentMount,
			engine: &mockEngine{},
			cancel: func() {},
			done:   parentRunnerDone,
		},
		childMount.id(): {
			mount:  childMount,
			engine: &mockEngine{},
			cancel: func() {
				childCanceled = true
				close(childDone)
			},
			done: childDone,
		},
	}

	var restarted []mountID
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		// The event handling below calls this on the test's goroutine.
		require.Equal(t, MountProjectionStandalone, req.Mount.projectionKind())
		restarted = append(restarted, req.Mount.id())
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	require.NoError(t, orch.handleWatchRunnerEvent(
		ctx,
		watchRunnerEvent{mountID: parentMount.id(), err: errors.New("parent stopped")},
		syncdomain.SyncBidirectional,
		syncengine.WatchOptions{},
		runners,
		make(chan watchRunnerEvent, 4),
		childWork,
	))

	require.True(t, childCanceled)
	assert.NotContains(t, runners, childMount.id())
	assert.Empty(t, childWork.latestFor(parentMount.id()).RunCommands)
	// A failed runner restarts after its backoff, not in the same pass.
	assert.Empty(t, restarted)
	assert.NotContains(t, runners, parentMount.id())

	clock.advance(runnerRestartBaseDelay)
	require.NoError(t, orch.reconcileWatchRunners(
		ctx, syncdomain.SyncBidirectional, syncengine.WatchOptions{}, runners, make(chan watchRunnerEvent, 4), childWork,
	))
	assert.Equal(t, []mountID{parentMount.id()}, restarted)

	cancel()
	for id, runner := range runners {
		runner.cancel()
		receiveWithin(t, runner.done, "the canceled watch runner of mount "+id.String()+" to return")
		assert.NoError(t, runner.engine.Close(context.Background()))
	}
}

// Validates: R-2.4
func TestRunOnce_TokenError_ReportsPerMount(t *testing.T) {
	rd := testStandaloneMount(t, "personal:notoken@example.com", "NoToken")
	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		return nil, errors.New("token file not found")
	}

	orch := NewOrchestrator(cfg)

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Startup.SkippedResults(), 1)
	require.Empty(t, result.Reports)
	require.Error(t, result.Startup.SkippedResults()[0].Err)
	assert.Contains(t, result.Startup.SkippedResults()[0].Err.Error(), "token")
}

// --- zero DriveID ---

// Validates: R-2.4
func TestRunOnce_ZeroDriveID_ReportsError(t *testing.T) {
	cid := testCanonicalID(t, "personal:zero-id@example.com")

	tokenOwner, err := config.TokenAccountCanonicalID(cid)
	require.NoError(t, err)
	rd := StandaloneMountConfig{
		CanonicalID:         cid,
		DisplayName:         "ZeroID",
		SyncRoot:            t.TempDir(),
		StatePath:           config.DriveStatePath(cid),
		TokenOwnerCanonical: tokenOwner,
		AccountEmail:        cid.Email(),
		// RemoteDriveID intentionally zero — should produce an error, not trigger discovery.
	}
	require.True(t, rd.RemoteDriveID.IsZero())

	cfg := testOrchestratorConfig(t, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Len(t, result.Startup.SkippedResults(), 1)
	require.Empty(t, result.Reports)
	require.Error(t, result.Startup.SkippedResults()[0].Err)
	var unknown *driveops.UnknownDriveError
	require.ErrorAs(t, result.Startup.SkippedResults()[0].Err, &unknown)
	assert.Equal(t, cid.Email(), unknown.AccountEmail)
}

// Validates: R-2.9.1
func TestRunOnce_ControlSocketBlocksWatchOwner(t *testing.T) {
	rd := testStandaloneMount(t, "personal:owner-lock@example.com", "OwnerLock")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	started := make(chan struct{})
	release := make(chan struct{})

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
				close(started)
				select {
				case <-release:
					return &syncengine.Report{Mode: syncdomain.SyncBidirectional}, nil
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			},
		}, nil
	}

	result, finished := runOnceInBackground(t, orch)

	receiveWithin(t, started, "RunOnce to start")
	status := getControlStatus(t, cfg.ControlSocketPath)
	assert.Equal(t, synccontrol.OwnerModeOneShot, status.OwnerMode)

	watchErr := runWithin(t, t.Context(), "RunWatch to refuse the socket the one-shot pass owns", runWatchOf(orch))
	require.Error(t, watchErr)
	var inUse *ControlSocketInUseError
	require.ErrorAs(t, watchErr, &inUse)

	close(release)
	require.NoError(t, receiveWithin(t, finished, "RunOnce to finish"))
	require.Len(t, result.Reports, 1)
	require.NoError(t, result.Reports[0].Err)
}

// Validates: R-2.9.1
func TestRunOnce_BindsControlSocketBeforeEngineStartup(t *testing.T) {
	rd := testStandaloneMount(t, "personal:owner-lock-first@example.com", "OwnerLockFirst")
	setupXDGIsolation(t, rd.CanonicalID)

	socketPath := shortControlSocketPath(t)
	releaseSocket := occupyControlSocket(t, socketPath)

	cfg := testOrchestratorConfig(t, rd)
	cfg.ControlSocketPath = socketPath
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		require.Fail(t, "engine factory should not run when control socket is already owned")
		return nil, assert.AnError
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.Len(t, result.Startup.Results, 1)
	var inUse *ControlSocketInUseError
	require.ErrorAs(t, result.Startup.Results[0].Err, &inUse)
	assert.Equal(t, MountStartupFatal, result.Startup.Results[0].Status)

	releaseSocket()
}

// Validates: R-2.9.1
func TestRunWatch_BindsControlSocketBeforeEngineStartup(t *testing.T) {
	rd := testStandaloneMount(t, "personal:watch-owner-lock-first@example.com", "WatchOwnerLockFirst")
	setupXDGIsolation(t, rd.CanonicalID)

	socketPath := shortControlSocketPath(t)
	releaseSocket := occupyControlSocket(t, socketPath)

	cfg := testOrchestratorConfig(t, rd)
	cfg.ControlSocketPath = socketPath
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		assert.Fail(t, "engine factory should not run when control socket is already owned")
		return nil, assert.AnError
	}

	err := runWithin(t, t.Context(), "RunWatch to refuse the socket another owner holds", runWatchOf(orch))

	var inUse *ControlSocketInUseError
	require.ErrorAs(t, err, &inUse)

	releaseSocket()
}

// --- mockEngine ---

// mockEngine implements engineRunner for unit tests.
type mockEngine struct {
	report       *syncengine.Report
	err          error
	shouldPanic  bool
	closed       bool
	runOnceFn    func(ctx context.Context, mode syncdomain.SyncMode, opts syncengine.RunOptions) (*syncengine.Report, error)
	runWatchFn   func(ctx context.Context, mode syncdomain.SyncMode, opts syncengine.WatchOptions) error
	closeFn      func(ctx context.Context) error
	ackDrainFn   func(ctx context.Context, ack syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error)
	ackCleanupFn func(ctx context.Context, ack syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error)
	confirmFn    func(ctx context.Context, confirmation syncdomain.HeldDeleteConfirmation) error
}

// ConfirmHeldDeletes answers as confirmFn does; without one, the mock is an
// engine whose watch never takes a confirmation.
func (m *mockEngine) ConfirmHeldDeletes(ctx context.Context, confirmation syncdomain.HeldDeleteConfirmation) error {
	if m.confirmFn != nil {
		return m.confirmFn(ctx, confirmation)
	}
	<-ctx.Done()

	return fmt.Errorf("mock confirm: %w: %w", syncengine.ErrConfirmationNotTaken, ctx.Err())
}

func (m *mockEngine) RunOnce(ctx context.Context, mode syncdomain.SyncMode, opts syncengine.RunOptions) (*syncengine.Report, error) {
	if m.shouldPanic {
		panic("mock engine panic")
	}
	if m.runOnceFn != nil {
		return m.runOnceFn(ctx, mode, opts)
	}

	return m.report, m.err
}

func (m *mockEngine) RunWatch(ctx context.Context, mode syncdomain.SyncMode, opts syncengine.WatchOptions) error {
	if m.runWatchFn != nil {
		return m.runWatchFn(ctx, mode, opts)
	}

	// Default: block until context is canceled.
	<-ctx.Done()

	return fmt.Errorf("watch context: %w", ctx.Err())
}

func (m *mockEngine) Close(ctx context.Context) error {
	if m.closeFn != nil {
		return m.closeFn(ctx)
	}
	m.closed = true
	return nil
}

func (m *mockEngine) ShortcutChildAckHandle() shortcutChildAckHandle {
	if m.ackDrainFn == nil && m.ackCleanupFn == nil {
		return nil
	}
	return mockShortcutChildAckHandle{
		ackDrainFn:   m.ackDrainFn,
		ackCleanupFn: m.ackCleanupFn,
	}
}

type mockShortcutChildAckHandle struct {
	ackDrainFn   func(ctx context.Context, ack syncshortcut.ShortcutChildDrainAck) (syncshortcut.ShortcutChildWorkSnapshot, error)
	ackCleanupFn func(ctx context.Context, ack syncshortcut.ShortcutChildArtifactCleanupAck) (syncshortcut.ShortcutChildWorkSnapshot, error)
}

func (h mockShortcutChildAckHandle) IsZero() bool {
	return h.ackDrainFn == nil && h.ackCleanupFn == nil
}

func (h mockShortcutChildAckHandle) AcknowledgeChildFinalDrain(
	ctx context.Context,
	ack syncshortcut.ShortcutChildDrainAck,
) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	if h.ackDrainFn == nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, nil
	}
	return h.ackDrainFn(ctx, ack)
}

func (h mockShortcutChildAckHandle) AcknowledgeChildArtifactsPurged(
	ctx context.Context,
	ack syncshortcut.ShortcutChildArtifactCleanupAck,
) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	if h.ackCleanupFn == nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, nil
	}
	return h.ackCleanupFn(ctx, ack)
}

// --- RunWatch ---

// Validates: R-2.4
func TestOrchestrator_RunWatch_SingleMount(t *testing.T) {
	rd := testStandaloneMount(t, "personal:watch1@example.com", "Watch1")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	watchStarted := make(chan struct{})

	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				close(watchStarted)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	// Wait for watch to start, then shut down.
	receiveWithin(t, watchStarted, "RunWatch to start the drive")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4
func TestOrchestrator_RunWatch_MultiMount(t *testing.T) {
	rd1 := testStandaloneMount(t, "personal:multi1@example.com", "Multi1")
	rd2 := testStandaloneMount(t, "personal:multi2@example.com", "Multi2")
	cfgPath := writeTestConfig(t, rd1.CanonicalID, rd2.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd1, rd2)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	var started atomic.Int32

	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	// Wait until both mounts have started.
	require.Eventually(t, func() bool {
		return started.Load() >= 2
	}, eventWait, 10*time.Millisecond, "both drives start")

	stopWatch(t, cancel, done)
}

func TestOrchestrator_RunWatch_SkipsIncompatibleStoreMountWhenAnotherMountStarts(t *testing.T) {
	rd1 := testStandaloneMount(t, "personal:healthy@example.com", "Healthy")
	rd2 := testStandaloneMount(t, "personal:reset@example.com", "Reset")
	cfgPath := writeTestConfig(t, rd1.CanonicalID, rd2.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd1, rd2)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	warnings := make(chan StartupWarning, 1)
	cfg.StartWarning = func(warning StartupWarning) {
		warnings <- warning
	}

	orch := NewOrchestrator(cfg)

	watchStarted := make(chan struct{})
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if req.Mount.parentCanonicalID() == rd2.CanonicalID {
			return nil, &syncstore.StateStoreIncompatibleError{Reason: syncstore.StateStoreIncompatibleReasonIncompatibleSchema}
		}

		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				close(watchStarted)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	receiveWithin(t, watchStarted, "RunWatch to start the healthy drive")

	warning := receiveWithin(t, warnings, "RunWatch's startup warning")
	results := warning.Summary.SkippedResults()
	require.Len(t, results, 1)
	assert.Equal(t, testStandaloneMountIdentity(rd2.CanonicalID), results[0].Identity)
	assert.Equal(t, MountStartupIncompatibleStore, results[0].Status)

	stopWatch(t, cancel, done)
}

func TestOrchestrator_RunWatch_ReturnsStartupFailureWhenNoMountStarts(t *testing.T) {
	rd := testStandaloneMount(t, "personal:reset@example.com", "Reset")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return nil, &syncstore.StateStoreIncompatibleError{Reason: syncstore.StateStoreIncompatibleReasonIncompatibleSchema}
	}

	err := runWithin(t, t.Context(), "RunWatch to refuse a start in which no drive started", runWatchOf(orch))
	require.Error(t, err)

	var startupErr *WatchStartupError
	require.ErrorAs(t, err, &startupErr)
	require.Len(t, startupErr.Summary.Results, 1)
	assert.Equal(t, testStandaloneMountIdentity(rd.CanonicalID), startupErr.Summary.Results[0].Identity)
	assert.Equal(t, MountStartupIncompatibleStore, startupErr.Summary.Results[0].Status)
}

// Validates: R-3.4.2, R-4.4.2
//
// `sync --watch` with every drive paused exited with status 1, so a service
// wrapper restarted it every interval until a resume. It must start, report
// the paused state as ready, idle, and start the drive when a reload finds
// it resumed.
func TestOrchestrator_RunWatch_IdlesWhenAllMountsPausedUntilOneIsResumed(t *testing.T) {
	rd := testStandaloneMount(t, "personal:paused@example.com", "Paused")
	rd.Paused = true
	// XDG isolation so the reload's mount compilation finds the catalog
	// drive identity.
	setupXDGIsolation(t, rd.CanonicalID)
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	lifecycle := make(chan WatchLifecycleEvent, 16)
	cfg.WatchLifecycle = func(event WatchLifecycleEvent) { lifecycle <- event }
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused", "true"))

	orch := NewOrchestrator(cfg)
	var started atomic.Int32
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	event := receiveWithin(t, lifecycle, "RunWatch to report ready")
	assert.Equal(t, WatchReady, event.Phase, "an all-paused watch is ready, not failed")
	assert.Empty(t, event.SyncRoots)
	assert.Empty(t, event.Skipped)
	require.Len(t, event.Paused, 1)
	assert.Equal(t, testStandaloneMountIdentity(rd.CanonicalID), event.Paused[0].Identity)
	assert.Zero(t, started.Load(), "a paused drive is not started")

	// A resume reaches the running watch through the ordinary reload.
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused", "false"))
	postControlReload(t, cfg.ControlSocketPath)
	require.Eventually(t, func() bool {
		return started.Load() >= 1
	}, eventWait, 10*time.Millisecond, "the resumed drive starts syncing")

	cancel()
	require.NoError(t, receiveWithin(t, done, "RunWatch to stop"), "a watch stopped while idle exits cleanly")
}

// Validates: R-2.9.1
func TestOrchestrator_RunWatch_ClosesControlSocketWhenStartupValidationFails(t *testing.T) {
	rd := testStandaloneMount(t, "personal:reset-close@example.com", "ResetClose")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return nil, &syncstore.StateStoreIncompatibleError{Reason: syncstore.StateStoreIncompatibleReasonIncompatibleSchema}
	}

	err := runWithin(t, t.Context(), "RunWatch to refuse a start that failed validation", runWatchOf(orch))
	require.Error(t, err)
	assert.NoFileExists(t, cfg.ControlSocketPath)
}

// Validates: R-2.9.1, R-2.9.2
func TestOrchestrator_ControlSocket_StatusAndStop(t *testing.T) {
	rd := testStandaloneMount(t, "personal:control@example.com", "Control")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	watchStarted := make(chan struct{})
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				close(watchStarted)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	_, done := runWatchInBackground(t, orch)

	receiveWithin(t, watchStarted, "RunWatch to start the drive")

	client := controlTestClient(cfg.ControlSocketPath)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, synccontrol.HTTPBaseURL+synccontrol.PathStatus, http.NoBody)
	require.NoError(t, err)
	// #nosec G704 -- fixed Unix-domain test socket client.
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode)

	var status synccontrol.StatusResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&status))
	assert.Equal(t, synccontrol.OwnerModeWatch, status.OwnerMode)
	assert.Equal(t, []string{rd.CanonicalID.String()}, status.Mounts)

	stop := postControlJSON(t, cfg.ControlSocketPath, synccontrol.PathStop, nil)
	assert.Equal(t, synccontrol.StatusStopping, stop.Status)

	require.NoError(t, receiveWithin(t, done, "RunWatch to return after the stop request"))
}

// A watch that runs no drive, every one being paused, holds none: it named
// all of them, so status showed each as "Paused, watching for changes".
//
// Validates: R-6.6.25
func TestOrchestrator_ControlStatus_AWatchWithEveryDrivePausedHoldsNone(t *testing.T) {
	t.Parallel()

	mount := testStandaloneMount(t, "personal:paused@example.com", "Paused")
	orch := NewOrchestrator(testOrchestratorConfigWithPath(t, "", mount))

	assert.Equal(t, []string{mount.CanonicalID.String()}, orch.controlStatus(synccontrol.OwnerModeWatch).Mounts,
		"while it starts, a drive it may run counts as held")

	orch.setControlMountIDs(nil)

	assert.Empty(t, orch.controlStatus(synccontrol.OwnerModeWatch).Mounts)
}

// postControlConfirmDeletes sends one confirmDeletes request with body and
// returns the owner's status code and answer.
func postControlConfirmDeletes(t *testing.T, socketPath string, body string) (int, synccontrol.MutationResponse) {
	t.Helper()

	client := controlTestClient(socketPath)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost,
		synccontrol.HTTPBaseURL+synccontrol.PathConfirmDeletes, strings.NewReader(body))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	// #nosec G704 -- fixed Unix-domain test socket client.
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()

	var decoded synccontrol.MutationResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&decoded))

	return resp.StatusCode, decoded
}

// A running watch takes a confirmation of one drive's held deletes through
// the control socket and hands exactly the named set to that drive's engine.
// The engine's refusal of a set that changed since it was shown reaches the
// client as held_deletes_changed, and a confirmation for a drive the watch
// does not sync, or one that names no held set, confirms nothing.
//
// Validates: R-6.2.17, R-2.9.2, R-2.9.3
func TestOrchestrator_ControlSocket_ConfirmDeletesReachesTheDrivesEngine(t *testing.T) {
	rd := testStandaloneMount(t, "personal:confirm@example.com", "Confirm")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	held := syncdomain.HeldDeleteConfirmation{Count: 215, Token: "3fa9c1d2e4b5a6f7"} //nolint:gosec // a held-set token, not a credential
	var confirmed []syncdomain.HeldDeleteConfirmation
	var confirmedMu sync.Mutex
	watchStarted := make(chan struct{})
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				close(watchStarted)
				<-ctx.Done()
				return ctx.Err()
			},
			confirmFn: func(_ context.Context, confirmation syncdomain.HeldDeleteConfirmation) error {
				confirmedMu.Lock()
				defer confirmedMu.Unlock()
				confirmed = append(confirmed, confirmation)
				if confirmation != held {
					return fmt.Errorf("%w: %d were shown, %d are held now", syncengine.ErrHeldDeletesChanged, confirmation.Count, held.Count)
				}
				return nil
			},
		}, nil
	}

	_, done := runWatchInBackground(t, orch)
	receiveWithin(t, watchStarted, "RunWatch to start the drive")

	drive := rd.CanonicalID.String()
	status, answer := postControlConfirmDeletes(t, cfg.ControlSocketPath,
		`{"drive":"`+drive+`","count":215,"token":"3fa9c1d2e4b5a6f7"}`)
	assert.Equal(t, http.StatusOK, status)
	assert.Equal(t, synccontrol.StatusDeletesConfirmed, answer.Status)

	status, answer = postControlConfirmDeletes(t, cfg.ControlSocketPath,
		`{"drive":"`+drive+`","count":214,"token":"0000000000000000"}`)
	assert.Equal(t, http.StatusConflict, status)
	assert.Equal(t, synccontrol.ErrorHeldDeletesChanged, answer.Code)
	assert.Contains(t, answer.Message, "214 were shown, 215 are held now")

	status, answer = postControlConfirmDeletes(t, cfg.ControlSocketPath,
		`{"drive":"personal:other@example.com","count":215,"token":"3fa9c1d2e4b5a6f7"}`)
	assert.Equal(t, http.StatusNotFound, status)
	assert.Equal(t, synccontrol.ErrorUnknownDrive, answer.Code)

	status, answer = postControlConfirmDeletes(t, cfg.ControlSocketPath, `{"drive":"`+drive+`"}`)
	assert.Equal(t, http.StatusNotFound, status, "a confirmation must name the held set it confirms")
	assert.Equal(t, synccontrol.ErrorInvalidRequest, answer.Code)

	confirmedMu.Lock()
	assert.Equal(t, []syncdomain.HeldDeleteConfirmation{held, {Count: 214, Token: "0000000000000000"}}, confirmed,
		"the engine saw each well-formed confirmation for its drive, exactly as sent")
	confirmedMu.Unlock()

	stop := postControlJSON(t, cfg.ControlSocketPath, synccontrol.PathStop, nil)
	assert.Equal(t, synccontrol.StatusStopping, stop.Status)
	require.NoError(t, receiveWithin(t, done, "RunWatch to return after the stop request"))
}

// Validates: R-2.9.7
//
// A watch whose control server stopped would sync on with no way to pause,
// reload or query it. The watch ends with the error instead, so the CLI
// exits 1 and a service manager restarts it.
func TestRunWatch_ControlServerExitEndsTheWatch(t *testing.T) {
	rd := testStandaloneMount(t, "personal:control-exit@example.com", "ControlExit")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)
	listeners := make(chan net.Listener, 1)
	orch.controlListen = func(ctx context.Context, path string) (net.Listener, error) {
		listener, err := listenControlSocket(ctx, path)
		if err == nil {
			listeners <- listener
		}
		return listener, err
	}

	watchStarted := make(chan struct{})
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				close(watchStarted)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	_, done := runWatchInBackground(t, orch)

	receiveWithin(t, watchStarted, "RunWatch to start the drive")

	// Closing the listener under the server is an end nobody asked for.
	require.NoError(t, receiveWithin(t, listeners, "the control socket's listener").Close())

	err := receiveWithin(t, done, "RunWatch to end without its control channel")
	require.ErrorIs(t, err, net.ErrClosed)
	require.ErrorContains(t, err, "control channel stopped")
	assert.NoFileExists(t, cfg.ControlSocketPath)
}

// Validates: R-2.9.1
func TestOrchestrator_OneShotControlSocket_StatusAndRejectsNonStatus(t *testing.T) {
	rd := testStandaloneMount(t, "personal:oneshot@example.com", "OneShot")
	cfg := testOrchestratorConfig(t, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	orch := NewOrchestrator(cfg)

	control, err := orch.startControlServer(t.Context(), synccontrol.OwnerModeOneShot, nil, nil)
	require.NoError(t, err)
	t.Cleanup(func() { closeWithin(t, "the one-shot control server", control.Close) })

	status := getControlStatus(t, cfg.ControlSocketPath)
	assert.Equal(t, synccontrol.OwnerModeOneShot, status.OwnerMode)
	assert.Equal(t, []string{rd.CanonicalID.String()}, status.Mounts)

	client := controlTestClient(cfg.ControlSocketPath)
	req, err := http.NewRequestWithContext(
		t.Context(),
		http.MethodPost,
		synccontrol.HTTPBaseURL+synccontrol.PathReload,
		http.NoBody,
	)
	require.NoError(t, err)

	// #nosec G704 -- fixed Unix-domain test socket client.
	resp, err := client.Do(req)
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusConflict, resp.StatusCode)

	var decoded synccontrol.MutationResponse
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&decoded))
	assert.Equal(t, synccontrol.StatusError, decoded.Status)
	assert.Equal(t, synccontrol.ErrorForegroundSyncRunning, decoded.Code)
	assert.Contains(t, decoded.Message, "foreground sync")
}

// Validates: R-2.4
func TestOrchestrator_Reload_AddDrive(t *testing.T) {
	rd1 := testStandaloneMount(t, "personal:existing@example.com", "Existing")
	rd2CID := driveid.MustCanonicalID("personal:added@example.com")

	// XDG isolation so reload mount compilation finds catalog drive identity.
	setupXDGIsolation(t, rd1.CanonicalID, rd2CID)

	cfgPath := writeTestConfig(t, rd1.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd1)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	var started atomic.Int32

	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	// Wait for first mount to start.
	require.Eventually(t, func() bool {
		return started.Load() >= 1
	}, eventWait, 10*time.Millisecond, "the first drive starts")

	// Add a second mount to the config and request a control-socket reload.
	writeTestConfigMulti(t, cfgPath, rd1.CanonicalID, rd1.SyncRoot, rd2CID, t.TempDir())
	postControlReload(t, cfg.ControlSocketPath)

	// Wait for the second mount to start.
	require.Eventually(t, func() bool {
		return started.Load() >= 2
	}, eventWait, 10*time.Millisecond, "the added drive starts")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4.1, R-2.4.2
func TestOrchestrator_Reload_ContentFilterChangeRestartsOnlyAffectedMount(t *testing.T) {
	rd1 := testUnnamedMount(t, "personal:filter-reload-a@example.com")
	rd2 := testUnnamedMount(t, "personal:filter-reload-b@example.com")
	setupXDGIsolation(t, rd1.CanonicalID, rd2.CanonicalID)

	cfgPath := writeTestConfig(t, rd1.CanonicalID, rd2.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd1, rd2)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)

	var mu sync.Mutex
	made := make(map[string]int)
	started := make(map[string]int)
	stopped := make(map[string]int)

	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		mountID := string(req.Mount.id())
		mu.Lock()
		made[mountID]++
		mu.Unlock()
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				mu.Lock()
				started[mountID]++
				mu.Unlock()

				<-ctx.Done()

				mu.Lock()
				stopped[mountID]++
				mu.Unlock()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	rd1ID := rd1.CanonicalID.String()
	rd2ID := rd2.CanonicalID.String()
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return started[rd1ID] == 1 && started[rd2ID] == 1
	}, eventWait, 10*time.Millisecond, "both drives start")

	insertDriveConfigLine(t, cfgPath, rd1.CanonicalID, `ignored_dirs = ["hidden"]`)
	postControlReload(t, cfg.ControlSocketPath)

	// The reload answers once it has stopped and made the engines of what it
	// changes, so the counts are final when the answer arrives.
	mu.Lock()
	assert.Equal(t, 2, made[rd1ID], "the changed filter mount got a new engine")
	assert.Equal(t, 1, made[rd2ID], "unchanged filter mount should not restart")
	assert.Zero(t, stopped[rd2ID], "unchanged filter mount should not stop")
	mu.Unlock()
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return started[rd1ID] == 2 && stopped[rd1ID] == 1
	}, eventWait, 10*time.Millisecond, "the changed drive restarts once")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4
func TestOrchestrator_Reload_RemoveMount(t *testing.T) {
	rd1 := testStandaloneMount(t, "personal:keep@example.com", "Keep")
	rd2 := testStandaloneMount(t, "personal:remove@example.com", "Remove")
	cfgPath := writeTestConfig(t, rd1.CanonicalID, rd2.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd1, rd2)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	var started atomic.Int32
	var stopped atomic.Int32

	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				stopped.Add(1)
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	// Wait for both mounts to start.
	require.Eventually(t, func() bool {
		return started.Load() >= 2
	}, eventWait, 10*time.Millisecond, "both drives start")

	// Remove rd2 from config and request a control-socket reload.
	writeTestConfigSingle(t, cfgPath, rd1.CanonicalID, rd1.SyncRoot)
	postControlReload(t, cfg.ControlSocketPath)

	// Wait for one runner to stop (the removed mount).
	require.Eventually(t, func() bool {
		return stopped.Load() >= 1
	}, eventWait, 10*time.Millisecond, "the removed drive's runner stops")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4
func TestOrchestrator_Reload_PausedMount(t *testing.T) {
	rd := testStandaloneMount(t, "personal:pausetest@example.com", "PauseTest")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	var started atomic.Int32
	var stopped atomic.Int32

	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				stopped.Add(1)
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	// Wait for mount to start.
	require.Eventually(t, func() bool {
		return started.Load() >= 1
	}, eventWait, 10*time.Millisecond, "the drive starts")

	// Pause the mount and request a control-socket reload.
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused", "true"))
	postControlReload(t, cfg.ControlSocketPath)

	// The mount runner should stop.
	require.Eventually(t, func() bool {
		return stopped.Load() >= 1
	}, eventWait, 10*time.Millisecond, "the paused drive's runner stops")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4, R-2.9.3
func TestOrchestrator_Reload_InvalidConfig(t *testing.T) {
	rd := testStandaloneMount(t, "personal:invalidcfg@example.com", "InvalidCfg")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	var made, started atomic.Int32

	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		made.Add(1)
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	// Wait for mount to start.
	require.Eventually(t, func() bool {
		return started.Load() >= 1
	}, eventWait, 10*time.Millisecond, "the drive starts")

	// Write invalid TOML and request a control-socket reload; old state should
	// remain, and the requester must be told the reload did not apply instead
	// of getting "reloaded".
	require.NoError(t, os.WriteFile(cfgPath, []byte("{{invalid toml"), 0o600))
	statusCode, response := postControlReloadAnyStatus(t, cfg.ControlSocketPath)
	assert.Equal(t, http.StatusUnprocessableEntity, statusCode)
	assert.Equal(t, synccontrol.StatusError, response.Status)
	assert.Equal(t, synccontrol.ErrorReloadFailed, response.Code)
	assert.Contains(t, response.Message, "kept its previous settings")
	assert.Contains(t, response.Message, "loading config for reload")

	// The reload answers once it is done, so an engine it made for a restart
	// would be counted by now.
	assert.Equal(t, int32(1), made.Load(), "mount should still be running after invalid config reload")
	assert.Equal(t, int32(1), started.Load(), "mount should still be running after invalid config reload")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4
func TestOrchestrator_Reload_EmitsMountLocalCompilationFailures(t *testing.T) {
	rd := testStandaloneMount(t, "personal:reload-healthy@example.com", "ReloadHealthy")
	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	currentMount := cfg.StandaloneMounts[0]
	reloadErr := errors.New("compile standalone mount config: token owner")
	cfg.ReloadStandaloneMounts = func(*config.Config) (StandaloneMountSelection, error) {
		return StandaloneMountSelection{
			Mounts: []StandaloneMountConfig{currentMount},
			StartupResults: []MountStartupResult{{
				SelectionIndex: 1,
				DisplayName:    "BadReloadMount",
				Status:         MountStartupFatal,
				Err:            reloadErr,
			}},
		}, nil
	}
	warnings := make(chan StartupWarning, 1)
	cfg.StartWarning = func(warning StartupWarning) {
		warnings <- warning
	}

	orch := NewOrchestrator(cfg)

	var made, started atomic.Int32
	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		made.Add(1)
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	require.Eventually(t, func() bool {
		return started.Load() >= 1
	}, eventWait, 10*time.Millisecond, "the drive starts")

	postControlReload(t, cfg.ControlSocketPath)

	warning := receiveWithin(t, warnings, "the reload's warning")
	results := warning.Summary.SkippedResults()
	require.Len(t, results, 1)
	assert.Equal(t, MountStartupFatal, results[0].Status)
	require.ErrorIs(t, results[0].Err, reloadErr)

	// The reload warns after it has made the engines of what it restarts,
	// and the healthy mount did not change, so it kept its one engine.
	assert.Equal(t, int32(1), made.Load(), "the healthy mount should not restart")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4
func TestOrchestrator_Reload_TimedPauseExpiry(t *testing.T) {
	rd := testUnnamedMount(t, "personal:timedpause@example.com")

	// XDG isolation — defensive, so reload mount compilation can find metadata
	// if needed.
	setupXDGIsolation(t, rd.CanonicalID)

	cfgPath := writeTestConfig(t, rd.CanonicalID)
	cfg := testOrchestratorConfigWithPath(t, cfgPath, rd)
	cfg.ControlSocketPath = shortControlSocketPath(t)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn

	orch := NewOrchestrator(cfg)

	var started atomic.Int32
	var stopped atomic.Int32

	orch.engineFactory = func(_ context.Context, _ engineFactoryRequest) (engineRunner, error) {
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				started.Add(1)
				<-ctx.Done()
				stopped.Add(1)
				return ctx.Err()
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)

	// Wait for mount to start.
	require.Eventually(t, func() bool {
		return started.Load() >= 1
	}, eventWait, 10*time.Millisecond, "the drive starts")

	// Set an already-expired timed pause and request a control-socket reload.
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused", "true"))
	require.NoError(t, config.SetDriveKeyForTest(t.Context(), cfgPath, rd.CanonicalID, "paused_until", "2000-01-01T00:00:00Z"))
	postControlReload(t, cfg.ControlSocketPath)

	require.Eventually(t, func() bool {
		reloadedCfg, err := config.LoadOrDefault(cfgPath, slog.Default())
		if err != nil {
			return false
		}
		d := reloadedCfg.Drives[rd.CanonicalID]
		return d.Paused == nil && d.PausedUntil == nil
	}, eventWait, 10*time.Millisecond, "the reload clears the expired pause from the config")

	assert.Equal(t, int32(0), stopped.Load(), "mount should NOT be stopped — expired pause is cleared, mount stays running")
	assert.Equal(t, int32(1), started.Load(), "mount should NOT be restarted — the mount was already running")

	// Verify paused keys were cleared from config file.
	reloadedCfg, err := config.LoadOrDefault(cfgPath, slog.Default())
	require.NoError(t, err)
	d := reloadedCfg.Drives[rd.CanonicalID]
	assert.Nil(t, d.Paused, "paused should be cleared after timed pause expires")
	assert.Nil(t, d.PausedUntil, "paused_until should be cleared after timed pause expires")

	stopWatch(t, cancel, done)
}

// Validates: R-2.4
func TestOrchestrator_RunWatch_ZeroMounts(t *testing.T) {
	cfg := testOrchestratorConfig(t)
	orch := NewOrchestrator(cfg)

	err := runWithin(t, t.Context(), "RunWatch to refuse a start with no drives", runWatchOf(orch))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no drives selected for sync")
}

// --- test config helpers ---

// writeTestConfig creates a config file with the given drives using the
// real config API to ensure correct TOML format. Each call creates a fresh
// file (AppendDriveSectionForTest creates from template if the file doesn't exist).
func writeTestConfig(t *testing.T, cids ...driveid.CanonicalID) string {
	t.Helper()

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.toml")

	require.NotEmpty(t, cids, "writeTestConfig requires at least one CID")

	for _, cid := range cids {
		require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, t.TempDir()))
	}

	return cfgPath
}

func insertDriveConfigLine(t *testing.T, cfgPath string, cid driveid.CanonicalID, line string) {
	t.Helper()

	// #nosec G304 -- cfgPath is a test-owned config path from writeTestConfig.
	data, err := os.ReadFile(cfgPath)
	require.NoError(t, err)
	header := fmt.Sprintf("[%q]\n", cid.String())
	content := string(data)
	idx := strings.Index(content, header)
	require.NotEqual(t, -1, idx, "drive section %s not found", cid.String())
	insertAt := idx + len(header)
	content = content[:insertAt] + line + "\n" + content[insertAt:]
	// #nosec G703 -- cfgPath is a test-owned config path from writeTestConfig.
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))
}

// writeTestConfigSingle overwrites a config file with a single drive.
// Removes any existing file first to ensure a clean slate.
func writeTestConfigSingle(t *testing.T, cfgPath string, cid driveid.CanonicalID, syncDir string) {
	t.Helper()

	require.NoError(t, os.Remove(cfgPath))
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))
}

// writeTestConfigMulti overwrites a config file with two drives.
// Removes any existing file first to ensure a clean slate.
func writeTestConfigMulti(t *testing.T, cfgPath string, cid1 driveid.CanonicalID, dir1 string, cid2 driveid.CanonicalID, dir2 string) {
	t.Helper()

	require.NoError(t, os.Remove(cfgPath))
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid1, dir1))
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid2, dir2))
}

// Validates: R-6.6.28
//
// A drive whose shared folders cannot be set up has two startup results, its
// own and the setup failure; it is still one selected drive, so a sentence
// that counts what the user selected says one drive.
func TestRunOnce_DriveWhoseSharedFoldersCannotBeSetUpIsOneSelectedDrive(t *testing.T) {
	parent := testStandaloneMount(t, "personal:setup-failure@example.com", "SetupFailure")
	setupXDGIsolation(t, parent.CanonicalID)

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	child := testChildRecord(t, mountID(parent.CanonicalID.String()), "binding-incomplete", "Shortcuts/Incomplete")
	// Without the shared folder's remote root it cannot be set up.
	child.Engine.RemoteItemID = ""
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		// A shared folder's factory call would come from its own run's
		// goroutine, so this asserts and fails the call instead of requiring.
		if !assert.Equal(t, MountProjectionStandalone, req.Mount.projectionKind(), "no shared folder can be set up") {
			return nil, assert.AnError
		}
		return &mockEngine{
			runOnceFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.RunOptions) (*syncengine.Report, error) {
				if !assert.NoError(t, req.Mount.shortcutChildWorkSink()(ctx, processSnapshot(req.Mount.id().String(), child))) {
					return nil, assert.AnError
				}
				return &syncengine.Report{}, nil
			},
		}, nil
	}

	result := orch.RunOnce(t.Context(), syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.Equal(t, 2, result.Startup.StartupResultCount(), "the drive's own result and its shared folders' setup failure")
	require.ErrorContains(t, result.Startup.Results[1].Err, "set up shared-folder shortcuts")
	assert.Equal(t, 1, result.Startup.SelectedDriveCount())
}
