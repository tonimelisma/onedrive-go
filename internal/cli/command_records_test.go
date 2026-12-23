package cli

import (
	"bytes"
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synccontrol"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// commandRecord is a record a command must leave, with the attributes that
// say what it did.
type commandRecord struct {
	message string
	attrs   map[string]string
}

func assertCommandRecords(t *testing.T, capture *synctest.LogCapture, want []commandRecord) {
	t.Helper()

	for _, record := range want {
		attrs := requireLogRecord(t, capture, record.message)
		for key, value := range record.attrs {
			assert.Equal(t, value, attrs[key], "%s of %q", key, record.message)
		}
	}
}

// driveCommandContext is the context of a command that names a configured
// drive with a saved login, logging to the returned capture.
func driveCommandContext(t *testing.T) (*CLIContext, *synctest.LogCapture, driveid.CanonicalID) {
	t.Helper()
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:user@example.com")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, t.TempDir()))
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user@example.com.json")

	var out bytes.Buffer
	capture, logger := synctest.NewLogCapture()
	cc := newCommandContext(&out, cfgPath)
	cc.Logger = logger
	cc.Flags.Drive = []string{cid.String()}

	return cc, capture, cid
}

// Validates: R-6.6.42
func TestDriveAndAccountCommands_LogWhatTheyDid(t *testing.T) {
	drive := "personal:user@example.com"
	tests := []struct {
		name string
		run  func(t *testing.T, cc *CLIContext) error
		want []commandRecord
	}{
		{
			name: "pause",
			run: func(t *testing.T, cc *CLIContext) error {
				t.Helper()
				return runPauseCommand(t.Context(), cc, time.Now, nil)
			},
			want: []commandRecord{
				{"drive paused", map[string]string{"drive": drive, "paused_until": ""}},
				{"looked for a running sync", map[string]string{"state": string(controlOwnerStateNoSocket)}},
			},
		},
		{
			name: "resume of a drive that is not paused",
			run: func(t *testing.T, cc *CLIContext) error {
				t.Helper()
				return runResumeCommand(t.Context(), cc, time.Now)
			},
			want: []commandRecord{{"drive is not paused", map[string]string{"drive": drive}}},
		},
		{
			name: "drive remove",
			run: func(t *testing.T, cc *CLIContext) error {
				t.Helper()
				return runDriveRemoveWithContext(t.Context(), cc, false)
			},
			want: []commandRecord{{"drive remove finished", map[string]string{
				"drive": drive, "removed_from_config": "true", "purged": "false",
			}}},
		},
		{
			name: "drive remove --purge without a state database",
			run: func(t *testing.T, cc *CLIContext) error {
				t.Helper()
				return runDriveRemoveWithContext(t.Context(), cc, true)
			},
			want: []commandRecord{
				{"no state database to remove", nil},
				{"drive remove finished", map[string]string{"drive": drive, "purged": "true"}},
			},
		},
		{
			name: "drive add",
			run: func(t *testing.T, cc *CLIContext) error {
				t.Helper()
				return runDriveAddWithContext(t.Context(), cc, []string{drive})
			},
			want: []commandRecord{
				{"drive to add read from its selector", map[string]string{"canonical_id": "true", "shared": "false"}},
				{"drive add finished", map[string]string{"drive": drive, "added": "false", "completed": "true"}},
			},
		},
		{
			name: "logout",
			run: func(t *testing.T, cc *CLIContext) error {
				t.Helper()
				cc.Flags.Drive = nil
				return runLogoutWithContext(t.Context(), cc, false)
			},
			want: []commandRecord{{"logout finished", map[string]string{
				"account": "user@example.com", "token_removed": "true", "purged": "false",
			}}},
		},
		{
			name: "trash empty",
			run: func(t *testing.T, cc *CLIContext) error {
				t.Helper()
				return runTrashEmpty(t.Context(), cc, true)
			},
			want: []commandRecord{
				{"local trash opened", map[string]string{"drive": drive, "shared_folder_trashes": "0"}},
				{"local trash empty finished", map[string]string{"drive": drive, "files": "0"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cc, capture, _ := driveCommandContext(t)

			require.NoError(t, tt.run(t, cc))
			assertCommandRecords(t, capture, tt.want)
		})
	}
}

// The user sees a plain sentence; the log keeps the answer behind it.
//
// Validates: R-6.6.42
func TestRecycleBin_LogsTheAnswersItDoesNotShow(t *testing.T) {
	cc, capture, _ := driveCommandContext(t)
	refusing := func(context.Context) (recycleBinSession, error) {
		return &mockRecycleBinSession{listErr: graph.ErrBadRequest}, nil
	}
	require.Error(t, runRecycleBinListWithFactory(t.Context(), cc, refusing))

	noPermanentDelete := func(context.Context) (recycleBinSession, error) {
		return &mockRecycleBinSession{
			items:              []graph.Item{{ID: "item-1", Name: "old.txt"}},
			permanentDeleteErr: graph.ErrMethodNotAllowed,
		}, nil
	}
	require.NoError(t, runRecycleBinEmptyWithFactory(t.Context(), cc, true, noPermanentDelete))

	assertCommandRecords(t, capture, []commandRecord{
		{"recycle bin listing refused", map[string]string{"error": graph.ErrBadRequest.Error()}},
		{"permanent delete not offered here; using a plain delete", map[string]string{"item_id": "item-1"}},
		{"recycle bin item deleted", map[string]string{"item_id": "item-1", "name": "old.txt"}},
		{"recycle bin empty finished", map[string]string{"deleted": "1", "failed": "0"}},
	})
}

// A forced copy is several changes on OneDrive; the log has each. The
// monitor address of the copy is pre-authenticated and is never logged.
//
// Validates: R-6.6.42
func TestCpForce_LogsEachStepAndNotTheMonitorAddress(t *testing.T) {
	setTestDriveHome(t)

	cc, fake := jsonContractFileContext(t)
	fake.addFile("src.txt", "new")
	fake.addFile("dst.txt", "old")
	fake.mu.Lock()
	replacedID := fake.byPath("/dst.txt").ID
	fake.mu.Unlock()
	cc.seams.cpAwaitCopy = fakeCopyFinishes(fake)
	capture, logger := synctest.NewLogCapture()
	cc.Logger = logger

	_, err := runDetachedLeaf(t, freshLeaf(t, newCpCmd()), cc, "--force", "/src.txt", "/dst.txt")
	require.NoError(t, err)

	assertCommandRecords(t, capture, []commandRecord{
		{"cp: destination resolved", map[string]string{"replaces_id": replacedID, "force": "true", "into_folder": "false"}},
		{"existing destination set aside", map[string]string{"path": "/dst.txt", "item_id": replacedID}},
		{"replaced destination deleted", map[string]string{"item_id": replacedID}},
		{"cp complete", map[string]string{"source": "/src.txt", "dest": "/dst.txt"}},
	})
	for _, record := range capture.Records() {
		for key, value := range record.Attrs {
			assert.NotContains(t, value, fakeGraphCopyMonitorPrefix, "%s of %q", key, record.Message)
		}
	}
}

// Validates: R-6.6.42
func TestDriveRebindRoot_LogsTheConfirmationAndTheOutcome(t *testing.T) {
	cc, capture, cid := driveCommandContext(t)

	statePath := config.DriveStatePath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	store, err := syncstore.NewSyncStore(t.Context(), statePath, cc.Logger)
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))

	require.NoError(t, runDriveRebindRootWithInput(t.Context(), cc, bytes.NewBufferString(""), true))
	assertCommandRecords(t, capture, []commandRecord{
		{"drive state change confirmed", map[string]string{
			"drive": cid.String(), "action": rebindRootAction, "yes_flag": "true", "files_in_folder": "0",
		}},
		{"locking the drive for an offline change", map[string]string{"state_db": statePath}},
		{"sync folder rebound", map[string]string{"drive": cid.String()}},
	})
}

// Validates: R-6.6.42
func TestControlClient_LogsTheOwnerAndEachRequest(t *testing.T) {
	setTestDriveHome(t)
	startCLIControlSocket(t, synccontrol.StatusResponse{
		OwnerMode: synccontrol.OwnerModeWatch, Mounts: []string{"personal:user@example.com"},
	}, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	})
	capture, logger := synctest.NewLogCapture()

	probe, err := probeControlOwner(t.Context(), logger)
	require.NoError(t, err)
	_, err = probe.client.reload(t.Context())
	require.Error(t, err)

	assertCommandRecords(t, capture, []commandRecord{
		{"looked for a running sync", map[string]string{
			"state": string(controlOwnerStateWatchOwner), "mounts": "[personal:user@example.com]",
		}},
		{"control request done", map[string]string{
			"method": http.MethodPost, "path": synccontrol.PathReload, "error": err.Error(),
		}},
	})
}

// Validates: R-6.6.42
func TestSyncNotifier_LogsWhatItTellsSystemd(t *testing.T) {
	socket := newFakeNotifySocket(t)
	capture, logger := synctest.NewLogCapture()
	s := newSyncNotifier(socket.notifier(map[string]string{}), logger, &syncConsole{})

	s.lifecycle(multisync.WatchLifecycleEvent{Phase: multisync.WatchStopping})
	socket.next()
	assertCommandRecords(t, capture, []commandRecord{
		{"systemd notified", map[string]string{"state": "stopping", "status": "Stopping"}},
	})

	silent, logger := synctest.NewLogCapture()
	newSyncNotifier(nil, logger, &syncConsole{}).lifecycle(multisync.WatchLifecycleEvent{Phase: multisync.WatchStopping})
	assert.Empty(t, silent.Records(), "nothing is told, so nothing is claimed")
}

// A sync refused before it starts still says what was asked and why it went
// no further.
//
// Validates: R-6.6.42
func TestSyncCommand_LogsAStartRefusedForARunningOwner(t *testing.T) {
	setTestDriveHome(t)
	startCLIControlSocket(t, synccontrol.StatusResponse{OwnerMode: synccontrol.OwnerModeWatch}, refuseControlMutation(t))
	cfgPath, logPath := writeDebugLogConfig(t)
	var out bytes.Buffer
	cc := newCommandContext(&out, cfgPath)

	err := runSyncCommand(t.Context(), cc, syncCommandOptions{Mode: syncdomain.SyncDownloadOnly})
	var inUse *multisync.ControlSocketInUseError
	require.ErrorAs(t, err, &inUse)
	require.NoError(t, cc.closeCommandLogger())

	log := readLogFile(t, logPath)
	started := logFileRecord(t, log, "sync starting")
	assert.Equal(t, "download_only", started["mode"])
	assert.Equal(t, false, started["watch"])
	assert.Equal(t, string(controlOwnerStateWatchOwner), logFileRecord(t, log, "looked for a running sync")["state"])
}
