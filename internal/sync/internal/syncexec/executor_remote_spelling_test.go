package syncexec

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// liveETag is the version OneDrive names of the files read here.
const liveETag = "e1"

// Validates: R-2.12.5
func TestExecutor_Upload_NFDRemoteSpellingIsNotAMove(t *testing.T) {
	t.Parallel()

	// OneDrive keeps an NFD name as uploaded (L-04); the action path is NFC.
	// The preflight read the raw NFD path as "moved to café.txt" and
	// superseded the overwrite on every pass.
	ul := &syncfixture.ExecutorMockUploader{
		UploadToItemFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "nfd-item"}, nil
		},
	}
	items := &syncfixture.ExecutorMockItemClient{
		GetItemFn: func(_ context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
			item := syncfixture.DefaultMockGetItem(driveID, itemID)
			item.ETag = liveETag
			item.Name = "café.txt"
			item.ParentPath = ""
			item.ParentPathKnown = true
			return item, nil
		},
	}
	cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, ul)
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "café.txt", "content")

	o := e.ExecuteUpload(t.Context(), (&StepForTest{
		Does:    UploadForTest,
		Path:    "café.txt",
		ItemID:  "nfd-item",
		DriveID: driveid.New(synctest.TestDriveID),
	}).Work())
	require.NoError(t, o.Err)
}

// Validates: R-6.7.3, R-6.7.23
func TestExecutor_Upload_PreflightLocatesTheItemByParentIDAndName(t *testing.T) {
	t.Parallel()

	// The parent folder is literally named "a%20b" (L-32: parentReference.path
	// is not encoded). The old preflight decoded the live path to "a b/x.txt"
	// and superseded the overwrite as "moved".
	live := func(parentID string) *syncfixture.ExecutorMockItemClient {
		return &syncfixture.ExecutorMockItemClient{
			GetItemFn: func(_ context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
				item := syncfixture.DefaultMockGetItem(driveID, itemID)
				item.Name, item.ETag = "x.txt", liveETag
				item.ParentID = parentID
				item.ParentPath = "a%20b"
				item.ParentPathKnown = true
				return item, nil
			},
		}
	}
	upload := func(t *testing.T, items *syncfixture.ExecutorMockItemClient) Outcome {
		t.Helper()
		ul := &syncfixture.ExecutorMockUploader{
			UploadToItemFn: func(_ context.Context, _ driveid.ID, _, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
				return &graph.Item{ID: "x-item"}, nil
			},
		}
		cfg, syncRoot := newTestExecutorConfig(t, items, &syncfixture.ExecutorMockDownloader{}, ul)
		e := NewExecution(cfg)
		require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "a%20b"), 0o700))
		syncfixture.WriteExecTestFile(t, syncRoot, "a%20b/x.txt", "content")

		return e.ExecuteUpload(t.Context(), (&StepForTest{
			Does:    UploadForTest,
			Path:    "a%20b/x.txt",
			ItemID:  "x-item",
			DriveID: driveid.New(synctest.TestDriveID),
			Folders: map[string]string{"a%20b": "folder-a"},
		}).Work())
	}

	o := upload(t, live("folder-a"))
	require.NoError(t, o.Err)

	// Same name and same verbatim path, but under another folder ID: moved.
	o = upload(t, live("another-folder"))
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, syncdomain.ErrActionPreconditionChanged)
}
