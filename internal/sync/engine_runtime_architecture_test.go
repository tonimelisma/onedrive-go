package sync

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.5
func TestRuntimeArchitecture_SteadyStatePrepareUsesCommittedTruthOnly(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	remoteCalls := 0
	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, _ string) (*graph.DeltaPage, error) {
			remoteCalls++
			return nil, errors.New("unexpected remote observation")
		},
	}

	eng, _ := newTestEngine(t, mock)
	ctx := t.Context()

	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	require.NoError(t, rt.commitObservedItems(ctx, &syncobserve.RemoteObservationBatch{Observed: []syncdomain.ObservedItem{{
		DriveID:  driveID,
		ItemID:   "item-1",
		Path:     "remote.txt",
		ItemType: syncdomain.ItemTypeFile,
		Hash:     "hash-1",
		Size:     10,
	}}}, ""))
	rt.noteListing(rt.deps.now())

	runtime, err := rt.runSteadyStateCurrentPlan(ctx, syncdomain.SyncDownloadOnly)
	require.NoError(t, err)
	require.NotNil(t, runtime)
	planned := plannedActions(t, runtime)
	require.Len(t, planned, 1)
	assert.Zero(t, remoteCalls, "steady-state current-plan load must use committed truth instead of observing remote again")
	assert.Equal(t, syncdomain.ActionDownload, planned[0].Type)
	assert.Equal(t, "remote.txt", planned[0].Path)
}

// Validates: R-6.10.10
//
//stress:repeat
func TestRuntimeArchitecture_ShutdownDrainSealsAdmissionOnCompletionError(t *testing.T) {
	t.Parallel()

	eng := newSingleOwnerEngine(t)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	ctx, cancel := context.WithCancel(t.Context())
	bl, err := eng.baseline.Load(ctx)
	require.NoError(t, err)

	current := rt.sched.AddForTest(&syncdomain.Action{
		Type:    syncdomain.ActionUpload,
		Path:    "drain.txt",
		DriveID: eng.driveID,
	}, 1, nil)
	require.NotNil(t, current)

	p := &watchPipeline{
		bl:          bl,
		replanReady: make(chan syncobserve.DirtyBatch),
	}
	rt.resources.localBatches = make(chan syncobserve.LocalObservation)
	rt.resources.remoteBatches = make(chan syncobserve.RemoteObservationBatch)

	cancel()
	rt.beginWatchDrain(ctx)
	require.NoError(t, eng.baseline.Close(context.Background()))

	done, err := rt.handleDrainingCompletion(ctx, p, syncexec.CompletionForTest(&syncdomain.ActionCompletion{
		ActionID:   1,
		Path:       "drain.txt",
		ActionType: syncdomain.ActionUpload,
		Err:        assert.AnError,
		ErrMsg:     "retry later",
	}), true)
	require.NoError(t, err)
	assert.False(t, done)
	assert.True(t, rt.isDraining())
	assert.Empty(t, rt.currentOutbox(), "shutdown drain must stay sealed after suppressed completion bookkeeping errors")
	// The phase table, not nil-ed channels, turns the intake off.
	assert.False(t, watchInputOn(rt.phase(), watchInputObservations))
}

// No run holds the engine: neither the flow, nor the runtimes that embed it,
// nor the observation the off-loop goroutines hold, nor any owner they reach
// by value or pointer has a field of type *Engine. What a run reads of the
// engine is what flowInputs handed it by name.
//
// Validates: R-6.10.29
func TestRuntimeArchitecture_NoRunStateHoldsTheEngine(t *testing.T) {
	t.Parallel()

	engineType := reflect.TypeFor[*Engine]()
	pkgPath := reflect.TypeFor[engineFlow]().PkgPath()
	seen := make(map[reflect.Type]bool)
	var found []string
	var walk func(typ reflect.Type, path string)
	walk = func(typ reflect.Type, path string) {
		if typ.Kind() == reflect.Pointer {
			typ = typ.Elem()
		}
		if typ.Kind() != reflect.Struct || typ.PkgPath() != pkgPath || seen[typ] {
			return
		}
		seen[typ] = true
		for i := range typ.NumField() {
			field := typ.Field(i)
			if field.Type == engineType {
				found = append(found, path+"."+field.Name)
				continue
			}
			walk(field.Type, path+"."+field.Name)
		}
	}
	for _, root := range []reflect.Type{
		reflect.TypeFor[watchRuntime](),
		reflect.TypeFor[oneShotRunner](),
		reflect.TypeFor[engineFlow](),
		reflect.TypeFor[observation](),
		reflect.TypeFor[flowInputs](),
	} {
		walk(root, root.Name())
	}

	assert.Empty(t, found, "run state that holds the engine")
	assert.True(t, seen[reflect.TypeFor[shortcutRoots]()], "the walk reaches the shortcut roots")
	assert.True(t, seen[reflect.TypeFor[remoteSource]()], "the walk reaches the remote source")
}
