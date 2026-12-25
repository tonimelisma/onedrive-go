package syncexec

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.8.10, R-6.6.17
//
//stress:repeat
func TestWorkerPool_SendResultCountsLivePreconditionSupersededByCapability(t *testing.T) {
	t.Parallel()

	collector := perf.NewCollector(nil)
	pool := NewWorkerPool(WorkerPoolInputs{Logger: syncfixture.TestLogger(t), CompletionBuffer: 2, Perf: collector})

	pool.sendResult(t.Context(), &syncdomain.TrackedAction{
		ID:     1,
		Action: syncdomain.Action{Type: syncdomain.ActionUpload, Path: "local.txt"},
	}, &Outcome{
		Err:        stalePreconditionError("upload source changed"),
		Capability: syncdomain.PermissionCapabilityLocalRead,
	}, syncdomain.ErrActionPreconditionChanged)
	pool.sendResult(t.Context(), &syncdomain.TrackedAction{
		ID:     2,
		Action: syncdomain.Action{Type: syncdomain.ActionRemoteDelete, Path: "remote.txt"},
	}, &Outcome{
		Err:        stalePreconditionError("remote source changed"),
		Capability: syncdomain.PermissionCapabilityRemoteRead,
	}, syncdomain.ErrActionPreconditionChanged)

	<-pool.Completions()
	<-pool.Completions()

	snapshot := collector.Snapshot()
	assert.Equal(t, 1, snapshot.SupersededLiveLocalPreconditionCount)
	assert.Equal(t, 1, snapshot.SupersededLiveRemotePreconditionCount)
}

// Validates: R-2.8.10, R-6.6.17
//
//stress:repeat
func TestWorkerPool_SendResultDoesNotGuessLivePreconditionSourceWithoutCapability(t *testing.T) {
	t.Parallel()

	collector := perf.NewCollector(nil)
	pool := NewWorkerPool(WorkerPoolInputs{Logger: syncfixture.TestLogger(t), CompletionBuffer: 2, Perf: collector})

	pool.sendResult(t.Context(), &syncdomain.TrackedAction{
		ID:     1,
		Action: syncdomain.Action{Type: syncdomain.ActionUpload, Path: "local.txt"},
	}, &Outcome{
		Err: stalePreconditionError("upload source changed"),
	}, syncdomain.ErrActionPreconditionChanged)
	pool.sendResult(t.Context(), &syncdomain.TrackedAction{
		ID:     2,
		Action: syncdomain.Action{Type: syncdomain.ActionDownload, Path: "remote.txt"},
	}, &Outcome{
		Err: stalePreconditionError("download target changed"),
	}, syncdomain.ErrActionPreconditionChanged)

	<-pool.Completions()
	<-pool.Completions()

	snapshot := collector.Snapshot()
	assert.Equal(t, 0, snapshot.SupersededLiveLocalPreconditionCount)
	assert.Equal(t, 0, snapshot.SupersededLiveRemotePreconditionCount)
}
