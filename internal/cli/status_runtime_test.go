package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

// Validates: R-2.3.3
func TestStatusRuntime_SummaryJSONWithActiveOwner(t *testing.T) {
	setTestDriveHome(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cid := driveid.MustCanonicalID("personal:runtime-example-com")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	seedCatalogAccount(t, cid, func(account *config.CatalogAccount) {
		account.DisplayName = "Runtime User"
	})
	seedCatalogDrive(t, cid, func(drive *config.CatalogDrive) {
		drive.RemoteDriveID = "drive-runtime"
	})

	startCLIControlSocket(t, synccontrol.StatusResponse{
		OwnerMode: synccontrol.OwnerModeWatch,
		Mounts:    []string{cid.String()},
	}, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unexpected request", http.StatusNotFound)
	})

	var out bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	cc.Flags.JSON = true

	require.NoError(t, runStatusCommand(t.Context(), cc, false))

	var decoded statusOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &decoded))
	require.Len(t, decoded.Accounts, 1)
	require.Len(t, decoded.Accounts[0].Drives, 1)
	drive := decoded.Accounts[0].Drives[0]
	assert.Equal(t, driveStateSyncing, drive.State, "the watch that holds a drive without sync state is syncing it")
	assert.Equal(t, "watch", decoded.Summary.RuntimeOwner)
	assert.Equal(t, 1, decoded.Summary.RuntimeActiveDrives)
}

// busyRuntimeStatusCommand configures one drive whose running sync holds the
// control socket but answers every status request with busy, and returns a
// status command context whose stderr is the second buffer.
func busyRuntimeStatusCommand(t *testing.T) (*CLIContext, *bytes.Buffer, *bytes.Buffer) {
	t.Helper()
	setTestDriveHome(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cid := driveid.MustCanonicalID("personal:busy-runtime-example-com")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	seedCatalogAccount(t, cid, func(account *config.CatalogAccount) {
		account.DisplayName = "Busy Runtime User"
	})
	seedCatalogDrive(t, cid, func(drive *config.CatalogDrive) {
		drive.RemoteDriveID = "drive-busy-runtime"
	})

	startCLIControlSocketWithStatusHandler(t, answerControlBusy(t), refuseControlMutation(t))

	var out, status bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	cc.StatusWriter = &status

	return cc, &out, &status
}

// Validates: R-2.3.3, R-2.9.3
//
// A sync owns the socket but did not answer: status says so, since a drive the
// watch is syncing reads as pending without the live state.
func TestRunStatusCommand_SaysWhenTheRunningSyncDidNotAnswer(t *testing.T) {
	cc, out, status := busyRuntimeStatusCommand(t)
	cc.Flags.JSON = true

	require.NoError(t, runStatusCommand(t.Context(), cc, false))

	var decoded statusOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &decoded), "the note goes to stderr, so stdout stays one JSON document")
	assert.Empty(t, decoded.Summary.RuntimeOwner)
	assert.Equal(t, "Note: the running sync did not answer in time, so its live state is not shown.\n", status.String())
}

// Validates: R-2.9.3, R-6.3.6
//
// A status the user stopped says nothing about the running sync: its control
// socket request ended with the command, which is no news about the sync.
func TestRunStatusCommand_AStoppedStatusSaysNothingAboutTheRunningSync(t *testing.T) {
	cc, out, status := busyRuntimeStatusCommand(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	require.NoError(t, runStatusCommand(ctx, cc, false))
	assert.Contains(t, out.String(), "Account: Busy Runtime User <busy-runtime@example.com>")
	assert.Empty(t, status.String())
}

// Validates: R-2.3.3
func TestStatusRuntimeOverlayApplyAndSummary(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{{
		Drives: []statusDrive{{
			InternalID:    "parent",
			State:         driveStateReady,
			SharedFolders: []statusDrive{{InternalID: "child"}, {InternalID: "idle-child"}},
		}},
	}}

	applyStatusRuntimeOverlay(accounts, statusRuntimeOverlay{
		ownerMode: synccontrol.OwnerModeWatch,
		activeMounts: map[string]struct{}{
			"parent": {},
			"child":  {},
		},
	})

	parent := accounts[0].Drives[0]
	assert.Equal(t, "watch", parent.RuntimeOwner)
	assert.Equal(t, statusRuntimeStateActive, parent.RuntimeState)
	assert.Equal(t, statusRuntimeStateActive, parent.SharedFolders[0].RuntimeState)
	assert.Equal(t, statusRuntimeStateInactive, parent.SharedFolders[1].RuntimeState)

	summary := newStatusOutput(accounts).Summary
	assert.Equal(t, "watch", summary.RuntimeOwner)
	assert.Equal(t, 2, summary.RuntimeActiveDrives)
}

// A drive that the running watch could not start says why, not only what its last sync
// recorded. The cause and what to do about it are the running sync's words, also where
// the state database, as status reads it, would say something else.
//
// Validates: R-2.3.3
func TestStatusRuntimeOverlay_ADriveThatDidNotStartSaysWhy(t *testing.T) {
	t.Parallel()

	accounts := []statusAccount{{Drives: []statusDrive{
		{InternalID: "stopped", State: driveStateReady, SyncState: &syncStateInfo{ConditionCount: 1}},
		{InternalID: "unusable", State: driveStateReady, SyncState: &syncStateInfo{StoreVersion: storeVersionOlder}},
		{InternalID: "runs", State: driveStateReady, SyncState: &syncStateInfo{}},
	}}}
	applyStatusRuntimeOverlay(accounts, statusRuntimeOverlay{
		ownerMode:    synccontrol.OwnerModeWatch,
		activeMounts: map[string]struct{}{"runs": {}},
		startFailures: map[string]synccontrol.StartFailure{
			"stopped":  {Cause: "the local disk is full", Action: "It keeps trying.", Detail: "open personal:id: no space"},
			"unusable": {Cause: "its database is damaged", Action: "Reset it."},
		},
	})
	drives := accounts[0].Drives

	var out bytes.Buffer
	require.NoError(t, printDriveStatus(&out, &drives[0], 0))
	assert.Contains(t, out.String(), "Status: Unavailable\n")
	assert.Contains(t, out.String(), "Reason: The running sync could not start it: the local disk is full. ")
	assert.Contains(t, out.String(), "Action: It keeps trying.\n")
	assert.Contains(t, out.String(), "Detail: open personal:id: no space\n")
	out.Reset()
	require.NoError(t, printDriveStatus(&out, &drives[1], 0))
	assert.Contains(t, out.String(), "could not start it: its database is damaged. ")
	assert.Contains(t, out.String(), "Action: Reset it.\n")
	assert.Equal(t, 1, strings.Count(out.String(), "Action:"), out.String())
	assert.Equal(t, driveStateReady, drives[2].State)

	dropStatusDebugDetail(accounts)
	out.Reset()
	require.NoError(t, printStatusJSON(&out, accounts))
	assert.Contains(t, out.String(), `"state_reason": "start_failed"`)
	assert.NotContains(t, out.String(), "personal:id", "the error is for --verbose: it can hold the ID of a drive")
	assert.NotContains(t, out.String(), "Reset it.", "and so can a command")
}

// Validates: R-2.3.3
func TestPrintDriveStatus_ShowsRuntimeState(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	err := printDriveStatus(&out, asBuiltStatusDrive(&statusDrive{
		InternalID:   "personal:user-example-com",
		Kind:         statusDriveKindPersonalOneDrive,
		Name:         "user@example.com",
		Folder:       "~/OneDrive",
		State:        driveStateReady,
		RuntimeOwner: "watch",
		RuntimeState: statusRuntimeStateActive,
	}), 0)

	require.NoError(t, err)
	assert.NotContains(t, out.String(), "Runtime:")
}

// status --perf asks the running sync's control socket for its status once
// and gives the answer to both overlays: a watch too busy to answer
// costs one probe timeout.
//
// Validates: R-2.3.3, R-2.9.3
func TestRunStatusCommand_PerfProbesTheSocketOnce(t *testing.T) {
	setTestDriveHome(t)
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	cid := driveid.MustCanonicalID("personal:probe-once-example-com")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	seedCatalogAccount(t, cid, func(account *config.CatalogAccount) {
		account.DisplayName = "Probe Once User"
	})
	seedCatalogDrive(t, cid, func(drive *config.CatalogDrive) {
		drive.RemoteDriveID = "drive-probe-once"
	})

	var statusProbes atomic.Int32
	startCLIControlSocketWithStatusHandler(t, func(w http.ResponseWriter, _ *http.Request) {
		statusProbes.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		assert.NoError(t, json.NewEncoder(w).Encode(synccontrol.StatusResponse{
			OwnerMode: synccontrol.OwnerModeWatch,
			Mounts:    []string{cid.String()},
		}))
	}, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != synccontrol.PathPerfStatus {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		assert.NoError(t, json.NewEncoder(w).Encode(synccontrol.PerfStatusResponse{OwnerMode: synccontrol.OwnerModeWatch}))
	})

	var out bytes.Buffer
	cc := newCommandContext(&out, cfgPath)
	cc.Flags.JSON = true

	require.NoError(t, runStatusCommand(t.Context(), cc, true))

	assert.Equal(t, int32(1), statusProbes.Load(), "one status probe feeds the runtime and the perf overlay")
	var decoded statusOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &decoded))
	assert.Equal(t, "watch", decoded.Summary.RuntimeOwner)
}
