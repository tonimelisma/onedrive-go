package multisync

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.4, R-2.8.11
//
// The shared folders of a drive whose snapshot cannot be read as mounts keep
// syncing as they are, with one warning that names the drive, and hold up nothing
// of another drive: not on its own event, and not on a pass over every drive.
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

	for name, pass := range map[string]watchRunnerEvent{
		"the event of the other drive": {mountID: soundID, parentSnapshot: processSnapshot(soundID.String(), added), parentSnapshotChanged: true},
		"a pass over every drive":      {},
	} {
		t.Run(name, func(t *testing.T) {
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
				if pass.parentSnapshotChanged {
					pass.generation = runners[soundID].generation
					require.NoError(t, orch.handleWatchRunnerEvent(t.Context(), pass, syncdomain.SyncBidirectional,
						syncengine.WatchOptions{}, runners, events, childWork))
				} else {
					reconcile()
				}
			}

			assert.Contains(t, runners, mountID(added.ChildMountID), "the other drive's new shared folder syncs")
			assert.Same(t, before, runners[mountID(kept.ChildMountID)], "what synced goes on")
			assert.Equal(t, []string{"Couldn't update shared-folder shortcuts for Broken; the shortcuts already syncing keep syncing"},
				warningsContaining(capture, "Couldn't update"))
		})
	}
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
