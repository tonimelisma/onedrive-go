package sync

// Private copies of test helpers whose home (syncexec, syncobserve)
// these tests cannot import, because it imports this package or
// is another package's tests.

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

const (
	testPlaceholderID = "placeholder"
)

// newPendingCreateTestExecutor returns an executor that uploads through ul, and
// the sync root.
func newPendingCreateTestExecutor(t *testing.T, ul driveops.Uploader, logger *slog.Logger) (*syncexec.Executor, string) {
	t.Helper()

	return newPendingCreateTestExecutorWith(t, ul, logger, nil)
}

// newPendingCreateTestExecutorWith is newPendingCreateTestExecutor with a last
// word on the executor's inputs.
func newPendingCreateTestExecutorWith(
	t *testing.T, ul driveops.Uploader, logger *slog.Logger, configure func(*syncexec.ExecutorInputs),
) (*syncexec.Executor, string) {
	t.Helper()

	syncRoot := t.TempDir()
	syncTree, err := synctree.Open(syncRoot)
	require.NoError(t, err)
	in := syncexec.ExecutorInputs{
		Items:     &syncfixture.ExecutorMockItemClient{},
		Transfers: driveops.NewTransferManager(&syncfixture.ExecutorMockDownloader{}, ul, nil, logger),
		SyncTree:  syncTree,
		DriveID:   driveid.New(syncfixture.TestDriveID),
		Logger:    logger,
	}
	if configure != nil {
		configure(&in)
	}

	cfg := mustNewTestExecutorConfig(t, &in)

	return syncexec.NewExecution(cfg), syncRoot
}

// mustNewTestExecutorConfig builds an executor configuration from in,
// on the wall clock when it names none. Its executors keep their notes in
// memory, on that clock.
func mustNewTestExecutorConfig(t *testing.T, in *syncexec.ExecutorInputs) *syncexec.ExecutorConfig {
	t.Helper()

	if in.Now == nil {
		in.Now = time.Now
	}
	cfg, err := syncexec.NewExecutorConfig(in)
	require.NoError(t, err)
	cfg.KeepRecordsForTest(syncexec.NoRecordsForTest{})

	return cfg
}

func newTestExecutorConfig(t *testing.T, items *syncfixture.ExecutorMockItemClient, dl *syncfixture.ExecutorMockDownloader, ul *syncfixture.ExecutorMockUploader) (*syncexec.ExecutorConfig, string) {
	t.Helper()

	return newTestExecutorConfigWith(t, items, dl, ul, nil)
}

// tryNewFile is one try to make action's file on OneDrive, as a worker runs it,
// with what the earlier tries of action noted. The note this one leaves is
// action's afterwards.
func tryNewFile(
	ctx context.Context, e *syncexec.Executor, action *syncexec.ActionForTest, driveID driveid.ID, local string,
) (*driveops.UploadResult, error) {
	work := action.Work()
	result, err := e.UploadNewFileForTest(ctx, work, driveID, syncexec.GraphRootID, action.Path, local)
	action.Begun = work.Step.Before.Begun

	return result, err
}

// newTestExecutorConfigWith is newTestExecutorConfig with a last word on the
// executor's inputs.
func newTestExecutorConfigWith(
	t *testing.T,
	items *syncfixture.ExecutorMockItemClient,
	dl *syncfixture.ExecutorMockDownloader,
	ul *syncfixture.ExecutorMockUploader,
	configure func(*syncexec.ExecutorInputs),
) (*syncexec.ExecutorConfig, string) {
	t.Helper()

	syncRoot := t.TempDir()
	syncTree, err := synctree.Open(syncRoot)
	require.NoError(t, err)
	in := syncexec.ExecutorInputs{
		Items:     items,
		Transfers: driveops.NewTransferManager(dl, ul, nil, synctest.TestLogger(t)),
		SyncTree:  syncTree,
		DriveID:   driveid.New(synctest.TestDriveID),
		Logger:    synctest.TestLogger(t),
		Now:       func() time.Time { return time.Date(2026, 1, 15, 12, 0, 0, 0, time.UTC) },
	}
	if configure != nil {
		configure(&in)
	}

	return mustNewTestExecutorConfig(t, &in), syncRoot
}

// forwardedSnapshot takes the snapshot a full scan sent, failing when it
// sent none. The scan sends before it returns, so the snapshot is already
// buffered.
func forwardedSnapshot(t *testing.T, batches <-chan syncobserve.LocalObservation) *syncobserve.LocalObservation {
	t.Helper()

	select {
	case batch := <-batches:
		require.Equal(t, syncobserve.LocalSnapshot, batch.Kind)
		return &batch
	default:
		require.Fail(t, "the full scan sent no snapshot")
		return &syncobserve.LocalObservation{}
	}
}

// newWorkerTestSetupWith builds a worker test's executor configuration, store
// and sync root, with a last word on the executor's inputs.
func newWorkerTestSetupWith(t *testing.T, configure func(*syncexec.ExecutorInputs)) (
	*syncexec.ExecutorConfig, *syncstore.SyncStore, string,
) {
	t.Helper()

	mgr := syncstoretest.NewTestStore(t)

	syncRoot := t.TempDir()
	syncTree, err := synctree.Open(syncRoot)
	require.NoError(t, err)

	in := syncexec.ExecutorInputs{
		Items: &syncfixture.WorkerMockItemClient{
			CreateFolderFn: func(_ context.Context, _ driveid.ID, _, name string) (*graph.Item, error) {
				return &graph.Item{ID: "created-" + name, Name: name}, nil
			},
			DeleteItemFn: func(_ context.Context, _ driveid.ID, _ string) error {
				return nil
			},
		},
		Transfers: driveops.NewTransferManager(&syncfixture.WorkerMockDownloader{
			DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
				n, err := w.Write([]byte("file-content"))
				return int64(n), err
			},
		}, &syncfixture.WorkerMockUploader{}, nil, synctest.TestLogger(t)),
		SyncTree: syncTree,
		DriveID:  driveid.New("0000000000000001"),
		Logger:   synctest.TestLogger(t),
		Now:      func() time.Time { return time.Date(2026, 2, 20, 10, 0, 0, 0, time.UTC) },
	}
	if configure != nil {
		configure(&in)
	}

	return mustNewTestExecutorConfig(t, &in), mgr, syncRoot
}
