package multisync

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4, R-2.8.11
//
// The shared folders of a drive whose snapshot cannot be read as mounts keep
// syncing as they are, with one warning that names the drive, and hold up nothing
// of another drive.
//
//stress:repeat
func TestReconcileWatchRunners_ADriveWithABrokenSnapshotHoldsUpNoOther(t *testing.T) {
	broken := testStandaloneMount(t, "personal:watch-broken-example-com", "Broken")
	sound := testStandaloneMount(t, "personal:watch-sound-example-com", "Sound")
	sound.SelectionIndex = 1
	setupXDGIsolation(t, broken.CanonicalID, sound.CanonicalID)
	brokenID, soundID := mountID(broken.CanonicalID.String()), mountID(sound.CanonicalID.String())
	kept := testChildRecord(t, brokenID, "binding-kept", "Shortcuts/Kept")
	added := testChildRecord(t, soundID, "binding-added", "Shortcuts/Added")

	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfig(t, broken, sound)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		return blockingWatchEngine(), nil
	}
	runners := make(map[mountID]*watchRunner)
	t.Cleanup(func() { stopTestRunners(t, runners) })
	childWork := newParentChildWorkSnapshots()
	events := make(chan watchRunnerEvent, 4)
	reconcile := func() {
		require.NoError(t, orch.reconcileWatchRunners(t.Context(), syncdomain.SyncBidirectional, syncengine.WatchOptions{},
			runners, events, childWork))
	}
	childWork.receive(brokenID, processSnapshot(brokenID.String(), kept))
	reconcile()
	before := runners[mountID(kept.ChildMountID)]
	require.NotNil(t, before)

	unusable := kept
	unusable.Engine.RemoteItemID = ""
	childWork.receive(brokenID, processSnapshot(brokenID.String(), unusable))
	childWork.receive(soundID, processSnapshot(soundID.String(), added))
	for range 2 {
		reconcile()
	}

	assert.Contains(t, runners, mountID(added.ChildMountID), "the other drive's new shared folder syncs")
	assert.Same(t, before, runners[mountID(kept.ChildMountID)], "what synced goes on")
	assert.Equal(t, []string{"Couldn't update shared-folder shortcuts for Broken; the shortcuts already syncing keep syncing"},
		warningsContaining(capture, "Couldn't update"))
}

// Validates: R-2.8.11
//
// A drive that stops takes its shared folders along, whose log lines say why.
//
//stress:repeat
func TestHandleWatchRunnerEvent_ADriveThatExitsStopsItsSharedFoldersAndSaysWhy(t *testing.T) {
	f := newStuckStopFixture(t, false)
	f.orch.retireTimer = func(time.Duration) (<-chan time.Time, func()) { return make(chan time.Time), func() {} }
	runners := map[mountID]*watchRunner{f.parent.id(): handMadeRunner(f.parent, true), f.child.id(): handMadeRunner(f.child, true)}

	require.NoError(t, f.handle(t.Context(), runners, watchRunnerEvent{mountID: f.parent.id(), generation: 1, err: assert.AnError}))

	assert.Empty(t, runners)
	stopped := 0
	for _, record := range f.capture.Records() {
		if record.Attrs["mount_id"] == f.child.id().String() && record.Attrs["reason"] == stopReasonParent {
			stopped++
		}
	}
	assert.Equal(t, 1, stopped)
}

// Validates: R-2.4.8
//
// Many shared folders are removed at once: the watch loop acknowledges each
// cleanup, and the drive publishes after each on that same goroutine, more often
// than any queue the loop reads would hold.
//
//stress:repeat
func TestRunWatch_CleansUpManyRemovedSharedFoldersInOnePass(t *testing.T) {
	const removed = 70
	parent := testStandaloneMount(t, "personal:watch-many-cleanups-example-com", "Many")
	setupXDGIsolation(t, parent.CanonicalID)
	namespaceID := parent.CanonicalID.String()
	commands := make([]syncshortcut.ShortcutChildCleanupCommand, removed)
	for i := range commands {
		binding := fmt.Sprintf("binding-%d", i)
		commands[i] = syncshortcut.ShortcutChildCleanupCommand{
			ChildMountID: config.ChildMountID(namespaceID, binding), DisplayName: binding, AckRef: testShortcutChildAckRef(t, binding),
		}
	}

	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	allAcknowledged := make(chan struct{})
	acknowledged := 0 // the loop's goroutine alone counts
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		publish := req.Mount.shortcutChildWorkSink()
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				if err := publish(ctx, cleanupRequestSnapshot(namespaceID, commands...)); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			},
			ackCleanupFn: func(
				ctx context.Context, _ syncshortcut.ShortcutChildArtifactCleanupAck,
			) error {
				acknowledged++
				left := cleanupRequestSnapshot(namespaceID, commands[acknowledged:]...)
				if acknowledged == removed {
					close(allAcknowledged)
				}
				return publish(ctx, left)
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)
	synctest.ReceiveWithin(t, allAcknowledged, "every cleanup to be acknowledged")
	synctest.StopWatch(t, cancel, done)
}

// Validates: R-2.4.8, R-2.8.11
//
// A clean-up that keeps failing is one warning for each thing that is wrong, and
// one that failed again after it had succeeded is a new one.
//
//stress:repeat
func TestReconcileWatchRunners_AFailedCleanupWarnsOncePerCause(t *testing.T) {
	parent := testStandaloneMount(t, "personal:watch-cleanup-fails-example-com", "Drive")
	setupXDGIsolation(t, parent.CanonicalID)
	parentID := mountID(parent.CanonicalID.String())
	capture, logger := synctest.NewLogCapture()
	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Logger = logger
	orch := NewOrchestrator(cfg)
	orch.engineFactory = func(context.Context, engineFactoryRequest) (engineRunner, error) {
		engine := blockingWatchEngine()
		engine.ackCleanupFn = func(
			context.Context, syncshortcut.ShortcutChildArtifactCleanupAck,
		) error {
			return nil
		}
		return engine, nil
	}
	var wrong error
	orch.artifactCleanup.deleteUploadSessions = func(string) error { return wrong }
	runners := make(map[mountID]*watchRunner)
	t.Cleanup(func() { stopTestRunners(t, runners) })
	childWork := newParentChildWorkSnapshots()
	asked := cleanupRequestSnapshot(parentID.String(), syncshortcut.ShortcutChildCleanupCommand{
		ChildMountID: config.ChildMountID(parentID.String(), "binding"), DisplayName: "Team", AckRef: testShortcutChildAckRef(t, "binding"),
	})
	pass := func(cause error) int {
		wrong = cause
		require.NoError(t, orch.reconcileWatchRunners(t.Context(), syncdomain.SyncBidirectional, syncengine.WatchOptions{},
			runners, make(chan watchRunnerEvent, 4), childWork))
		return len(warningsContaining(capture, "Couldn't clean up local state for removed shortcuts; will retry"))
	}

	require.Zero(t, pass(nil), "the drive starts")
	childWork.receive(parentID, asked)
	assert.Equal(t, 1, pass(errors.New("the disk is full")))
	assert.Equal(t, 1, pass(errors.New("the disk is full")))
	assert.Equal(t, 2, pass(errors.New("access denied")))
	assert.Equal(t, 2, pass(nil))
	childWork.receive(parentID, asked)
	assert.Equal(t, 3, pass(errors.New("access denied")))
}

// Validates: R-2.4.8
//
// A drive finds a new shared folder while it answers that another is cleaned up, and
// publishes that too: what it published last is what is synced.
//
//stress:repeat
func TestRunWatch_SyncsASharedFolderPublishedDuringACleanup(t *testing.T) {
	parent := testStandaloneMount(t, "personal:watch-published-last-example-com", "Drive")
	setupXDGIsolation(t, parent.CanonicalID)
	namespaceID := parent.CanonicalID.String()
	added := testChildRecord(t, mountID(namespaceID), "binding-new", "Shortcuts/New")
	asked := cleanupRequestSnapshot(namespaceID, syncshortcut.ShortcutChildCleanupCommand{
		ChildMountID: config.ChildMountID(namespaceID, "binding-old"), DisplayName: "Old", AckRef: testShortcutChildAckRef(t, "binding-old"),
	})
	cfg := testOrchestratorConfig(t, parent)
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	orch := NewOrchestrator(cfg)
	syncing := make(chan struct{})
	orch.engineFactory = func(_ context.Context, req engineFactoryRequest) (engineRunner, error) {
		if req.Mount.kind() != MountKindStandalone {
			return &mockEngine{runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				close(syncing)
				<-ctx.Done()
				return ctx.Err()
			}}, nil
		}
		publish := req.Mount.shortcutChildWorkSink()
		return &mockEngine{
			runWatchFn: func(ctx context.Context, _ syncdomain.SyncMode, _ syncengine.WatchOptions) error {
				if err := publish(ctx, asked); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			},
			ackCleanupFn: func(ctx context.Context, _ syncshortcut.ShortcutChildArtifactCleanupAck) error {
				if err := publish(ctx, cleanupRequestSnapshot(namespaceID)); err != nil {
					return err
				}
				return publish(ctx, processSnapshot(namespaceID, added))
			},
		}, nil
	}

	cancel, done := runWatchInBackground(t, orch)
	synctest.ReceiveWithin(t, syncing, "the new shared folder to sync")
	synctest.StopWatch(t, cancel, done)
}
