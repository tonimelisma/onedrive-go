package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// The tests here follow a pending-create record to its end: every way a row
// is written has an end that comes once its file can no longer receive this
// client's upload, and no record swallows a remote change or adopts an item.

// renamedPath is where these tests rename or move a placeholder, and
// folderDeltaToken the token a mount-root test folder's delta returns.
const (
	renamedPath      = "renamed.txt"
	folderDeltaToken = "folder-token"
)

// zeroByteCreatedItem is what graph.UploadCreating returns for a zero-byte
// file: the created item is the whole file, and the create hook never runs.
func zeroByteCreatedItem() *graph.Item {
	return &graph.Item{ID: "empty-item", ETag: `"e,1"`, Size: 0, QuickXorHash: syncfixture.EmptyQuickXor}
}

// newFileUploadAction is the planned upload of a new file at path in the
// drive's root.
func newFileUploadAction(path string) *syncexec.ActionForTest {
	return &syncexec.ActionForTest{Type: syncdomain.ActionUpload, Item: syncfixture.ItemAt(path), Path: path, DriveID: driveid.New(syncfixture.TestDriveID)}
}

func requireNoPendingCreateAt(t *testing.T, store *syncstore.SyncStore, path, why string) {
	t.Helper()

	_, found, err := pendingCreateAt(t.Context(), store, path)
	require.NoError(t, err)
	require.False(t, found, why)
}

// Validates: R-5.6.15
//
// A zero-byte file is complete as created: graph runs no create hook for it,
// so only the note of its step names the path, and the record of the finished
// step ends that note, also when a shutdown landed as the create succeeded.
// Kept, it outlived a file that was already synced.
func TestUploadNewFile_ZeroByteCreateLeavesNoPendingRow(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name     string
		canceled bool
	}{
		{name: "completed"},
		{name: "canceled as it completed", canceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			actionCtx, cancelAction := context.WithCancel(t.Context())
			defer cancelAction()
			var store *syncstore.SyncStore
			ul := &syncfixture.CreatingTestUploader{Create: func(ctx context.Context, _ graph.CreatedFunc) (*graph.Item, error) {
				if _, _, noted, err := store.CreateNotedForTest(ctx, "empty.txt"); err != nil || !noted {
					return nil, fmt.Errorf("the create is not noted before it is asked for: %w", err)
				}
				if tc.canceled {
					cancelAction()
				}
				return zeroByteCreatedItem(), nil
			}}
			cfg, store, syncRoot := newWorkerTestSetupWith(t, func(in *syncexec.ExecutorInputs) {
				in.Transfers = driveops.NewTransferManager(&syncfixture.WorkerMockDownloader{}, ul, nil, synctest.TestLogger(t))
			})
			syncfixture.WriteExecTestFile(t, syncRoot, "empty.txt", "")
			item := syncdecide.Item{Key: 1, Type: syncdomain.ItemTypeFile}
			here := &item.Sides[syncdecide.Here]
			here.Presence, here.Place, here.Version = syncdecide.Has, syncdecide.Place{Parent: syncdecide.Root, Name: "empty.txt"}, 1
			require.NoError(t, store.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}))
			work := newFileUploadAction("empty.txt").Work()
			work.Step.Item, work.Step.To, work.DriveID = item.Key, here.Place, driveid.New(syncfixture.EngineTestDriveID)
			steps := syncexec.NewStepBook(&stepRecords{SyncStore: store, driveID: work.DriveID})
			steps.Put(1, work)
			pool := syncexec.NewWorkerPool(syncexec.WorkerPoolInputs{Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Steps: steps})

			pool.ExecuteActionForTest(actionCtx, &syncdomain.TrackedAction{ID: 1, Action: work.Action})

			require.NotNil(t, work.Result, "the step ended")
			_, _, noted, err := store.CreateNotedForTest(t.Context(), "empty.txt")
			require.NoError(t, err)
			assert.False(t, noted, "the step that ended has no note")
			known, _, err := store.ReadLook(t.Context(), &syncstore.LookOptions{})
			require.NoError(t, err)
			require.Len(t, known.Items, 1)
			assert.Nil(t, known.Items[0].Sides[syncdecide.OneDrive].Begun)
		})
	}
}

// Validates: R-5.6.15, R-2.4.4
//
// The whole life of a zero-byte file whose create answer was lost, on a drive
// that gives empty files no hash: the next pass claims the empty file for the
// intent and settles it, and nothing is left recording it. A later change on
// OneDrive that moves only its eTag and modification time is then a remote
// change and is applied. With the record kept, the change was absorbed as the
// placeholder following its eTag, and the local file never learned of it.
func TestRunOnce_ClaimedZeroByteFileThenRemoteMtimeChangeIsARemoteChange(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.hashlessEmptyFiles = true
	// A file both sides keep, so no pass sees one side emptied.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	require.NoError(t, os.WriteFile(filepath.Join(h.syncRoot, "empty.txt"), nil, 0o600))

	loseCreateAnswers(remote, true)
	_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	loseCreateAnswers(remote, false)
	created, ok := remote.itemAt("empty.txt")
	require.True(t, ok, "the create landed")
	pending, found, err := pendingCreateAt(t.Context(), h.eng.store, "empty.txt")
	require.NoError(t, err)
	require.True(t, found, "only the intent names the path")
	require.Empty(t, pending.ItemID)

	expireRetryWork(t, h.eng)
	runScenarioPass(t, h.eng)
	requireNoPendingCreateAt(t, h.eng.store, "empty.txt", "the settled zero-byte file keeps no record")

	remote.mu.Lock()
	touched := remote.items[created.ID]
	touched.ETag = remote.nextETag()
	touched.ModifiedAt = touched.ModifiedAt.Add(time.Hour)
	remote.touch(created.ID)
	remote.mu.Unlock()

	// Both sides still hold the same empty content, so the change is only
	// recorded; absorbed by a record, the pass had nothing to do.
	report := runScenarioPass(t, h.eng)
	assert.Equal(t, 0, report.Downloads, "the remote change is planned and applied: %+v", report)
	synced := releaseSyncedRow(t, h.eng, "empty.txt")
	assert.Equal(t, touched.ModifiedAt.UnixNano(), synced.RemoteMtime, "sync knows the time OneDrive has now")
	assert.Equal(t, touched.ETag, synced.ETag)
	h.beginRound(t)
	h.emptyFilesAllowed = map[string]bool{"empty.txt": true}
	assertSyncInvariants(t, h)
}

// Validates: R-5.6.15
//
// An adopted placeholder whose local file is empty too has nothing left to
// upload: both sides hold the same empty file, so the pass plans nothing and
// commits nothing, and the record stayed for good, absorbing every later move
// of the item's eTag. The step after planning drops it.
func TestRunOnce_AdoptedPlaceholderWithAnEmptyLocalFileLosesItsRecord(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	// A file both sides keep, so no pass sees one side emptied.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)

	// A zero-byte file's create landed and its answer was lost: OneDrive
	// holds the empty file and only the intent names its path.
	require.NoError(t, os.WriteFile(filepath.Join(h.syncRoot, "empty.txt"), nil, 0o600))
	require.NoError(t, recordCreate(t.Context(), h.eng.store, &syncdomain.PendingCreate{
		Path: "empty.txt",
	}))
	remote.mu.Lock()
	remote.addFile(t, "orphan", "root", "empty.txt", "")
	remote.mu.Unlock()
	h.beginRound(t)

	report := runScenarioPass(t, h.eng)

	assert.Zero(t, report.Uploads+report.Downloads, "both sides hold the same empty file: %+v", report)
	_, _, adopted := syncstoretest.ReadSyncedRow(t, h.eng.store, "orphan")
	require.True(t, adopted, "observation claimed and adopted the empty file")
	requireNoPendingCreateAt(t, h.eng.store, "empty.txt", "nothing is left to upload into the placeholder")
	h.emptyFilesAllowed = map[string]bool{"empty.txt": true}
	assertSyncInvariants(t, h)
}

// Validates: R-5.6.14, R-5.6.15
//
// The failure that names a created item says whether the cleanup removed it.
// A removed item can never receive the content, so the attempt drops its
// record at once, also when a shutdown canceled it: nothing on OneDrive is
// left to recognize. An item the cleanup left in place keeps its record.
func TestUploadNewFile_RemovedPlaceholderLeavesNoRecord(t *testing.T) {
	t.Parallel()

	created := func() *graph.Item { return &graph.Item{ID: "new-item", ETag: `"c,1"`} }
	refused := errors.New("access denied")
	for _, tc := range []struct {
		name     string
		canceled bool
		answer   func(context.Context, graph.CreatedFunc) (*graph.Item, error)
		wantKept bool
	}{
		{
			name: "graph removed it",
			answer: func(_ context.Context, onCreated graph.CreatedFunc) (*graph.Item, error) {
				item := created()
				if err := onCreated(item); err != nil {
					return nil, &graph.CreatedItemError{Item: item, Err: err}
				}
				return nil, &graph.CreatedItemError{Item: item, Err: refused, Removed: true}
			},
		},
		{
			name: "graph removed it and the action was canceled", canceled: true,
			answer: func(ctx context.Context, onCreated graph.CreatedFunc) (*graph.Item, error) {
				item := created()
				if err := onCreated(item); err != nil {
					return nil, &graph.CreatedItemError{Item: item, Err: err}
				}
				return nil, &graph.CreatedItemError{Item: item, Err: ctx.Err(), Removed: true}
			},
		},
		{
			name: "graph removed it before it was recorded",
			answer: func(context.Context, graph.CreatedFunc) (*graph.Item, error) {
				return nil, &graph.CreatedItemError{Item: created(), Err: refused, Removed: true}
			},
		},
		{
			name: "the transfer manager removed it after a final fragment that did not land",
			answer: func(_ context.Context, onCreated graph.CreatedFunc) (*graph.Item, error) {
				item := created()
				if err := onCreated(item); err != nil {
					return nil, &graph.CreatedItemError{Item: item, Err: err}
				}
				return nil, &graph.CreatedItemError{Item: item, Err: &graph.FinalFragmentError{Err: errors.New(scenarioConnectionReset)}}
			},
		},
		{
			name: "left in place", wantKept: true,
			answer: func(_ context.Context, onCreated graph.CreatedFunc) (*graph.Item, error) {
				item := created()
				if err := onCreated(item); err != nil {
					return nil, &graph.CreatedItemError{Item: item, Err: err}
				}
				return nil, &graph.CreatedItemError{Item: item, Err: refused}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			actionCtx, cancelAction := context.WithCancel(t.Context())
			defer cancelAction()
			ul := &syncfixture.CreatingTestUploader{
				Create: func(ctx context.Context, onCreated graph.CreatedFunc) (*graph.Item, error) {
					if tc.canceled {
						cancelAction()
					}
					return tc.answer(ctx, onCreated)
				},
				GetItemFunc: func(itemID string) (*graph.Item, error) {
					// Still empty: the content did not land.
					return &graph.Item{ID: itemID, ETag: `"c,2"`, QuickXorHash: syncfixture.EmptyQuickXor}, nil
				},
			}
			_, logger := syncfixture.NewDebugLogBuffer()
			e, syncRoot := newPendingCreateTestExecutor(t, ul, logger)
			local := syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", "my words\n")
			action := newFileUploadAction("doc.txt")
			action.Begun = syncexec.NotedCreateForTest(time.Now())

			_, uploadErr := tryNewFile(actionCtx, e, action, driveid.New(syncfixture.TestDriveID), local)
			require.Error(t, uploadErr)

			require.Equal(t, tc.wantKept, action.Begun != nil)
			if tc.wantKept {
				assert.Equal(t, "new-item", action.Begun.Facts.ID)
			}
		})
	}
}

// Validates: R-5.6.15, R-5.5.2
//
// An upload that completed without returning its item is looked up by the
// created item's ID. A lookup that answered 404 came back without the create
// mark, and the executor read it as the create's own 404: the parent folder
// gone (remoteCreateParentGone). The failure keeps the mark, so it is an
// unknown outcome of this create, and the record of the created item stays.
func TestExecuteUpload_LookupFailureAfterACreateIsNotAGoneParent(t *testing.T) {
	t.Parallel()

	ul := &syncfixture.CreatingTestUploader{
		Create: func(_ context.Context, onCreated graph.CreatedFunc) (*graph.Item, error) {
			item := &graph.Item{ID: "new-item", ETag: `"c,1"`}
			if err := onCreated(item); err != nil {
				return nil, &graph.CreatedItemError{Item: item, Err: err}
			}
			return nil, &graph.CreatedItemError{
				Item: item, Err: fmt.Errorf("graph: uploading chunk at offset 0: %w", graph.ErrUploadCompletedWithoutItem),
			}
		},
		GetItemFunc: func(string) (*graph.Item, error) { return nil, graph.ErrNotFound },
	}
	_, logger := syncfixture.NewDebugLogBuffer()
	e, syncRoot := newPendingCreateTestExecutor(t, ul, logger)
	syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", "my words\n")

	work := newFileUploadAction("doc.txt").Work()
	outcome := e.ExecuteUpload(t.Context(), work)

	syncfixture.RequireOutcomeFailure(t, &outcome)
	var gone *syncexec.RemoteItemGoneError
	require.NotErrorAs(t, outcome.Error, &gone, "a failed lookup of the created item says nothing about its parent")
	var created *graph.CreatedItemError
	require.ErrorAs(t, outcome.Error, &created)
	assert.Equal(t, "new-item", created.Item.ID)
	require.NotNil(t, work.Step.Before.Begun, "the outcome is unknown: the created item may hold the content")
	assert.Equal(t, "new-item", work.Step.Before.Begun.Facts.ID)
}

// Validates: R-5.6.15, R-5.5.2
//
// The fault end to end: the 404 from the lookup of the created item reached
// the engine as the parent proven gone, and the parent folder and its subtree
// were forgotten from remote truth, so the plan that followed read the folder
// as deleted on OneDrive. The folder stays in remote truth, the attempt fails
// as an unknown outcome, and nothing is deleted.
func TestRunOnce_LookupFailureAfterACreateKeepsItsParentInRemoteTruth(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("folder-docs", "root", "docs")
	remote.addFile(t, "item-keep", "folder-docs", "keep.txt", "keep\n")
	client := remote.client(t)
	client.UploadCreatingFn = func(
		_ context.Context, _, _ string, _ io.ReaderAt, _ int64, onCreated graph.CreatedFunc,
	) (*graph.Item, error) {
		// The content went up and the completion carried no item, and the
		// item cannot be read back: OneDrive does not list it.
		item := &graph.Item{ID: "unreadable-item", ETag: `"u,1"`}
		if err := onCreated(item); err != nil {
			return nil, &graph.CreatedItemError{Item: item, Err: err}
		}
		return nil, &graph.CreatedItemError{
			Item: item, Err: fmt.Errorf("graph: uploading chunk at offset 0: %w", graph.ErrUploadCompletedWithoutItem),
		}
	}
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "docs", "new.txt"), []byte("my words\n"), 0o600))

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	assert.Equal(t, 1, report.Failed, "errors: %v", report.Errors)
	assert.Zero(t, report.Superseded, "a failed lookup proves nothing about the plan")
	assert.Zero(t, report.LocalDeletes+report.HeldLocalDeletes)
	require.NotNil(t, syncstoretest.ReadRemoteStateRow(t, eng.store, "folder-docs"), "the parent folder stays in remote truth")
	require.NotNil(t, syncstoretest.ReadRemoteStateRow(t, eng.store, "item-keep"), "and so does its subtree")
	assert.FileExists(t, filepath.Join(syncRoot, "docs", "keep.txt"))
}

// finishIntoPlaceholderCase is an item a refused create reads back by the ID
// its record names, and whether the create finishes into it.
type finishIntoPlaceholderCase struct {
	name       string
	path       string // the create's path
	parentID   string // the create's parent, "root" for the drive root
	item       graph.Item
	wantFinish bool
	wantErr    string
}

// Validates: R-5.6.15
//
// A placeholder is finished only while it is an empty live file at the
// create's own path: a folder, a deleted item, a package or an item of
// unknown size also reads as size 0 or below, and an item renamed or moved
// online (before observation took its record along) is no longer where the
// create puts the user's file. The upload by ID would write the user's file
// into something that is not this create's placeholder; nothing is sent.
// The drive root's alias is resolved through the item's parent path.
func TestFinishIntoPlaceholder_RefusesAnItemThatIsNotAnEmptyLiveFile(t *testing.T) {
	t.Parallel()

	inDocs := func(item graph.Item) graph.Item {
		item.ID, item.Name, item.ParentID = testPlaceholderID, "doc.txt", "folder-docs"
		return item
	}
	atRoot := func(name, parentID, parentPath string) graph.Item {
		return graph.Item{
			ID: testPlaceholderID, Name: name, ParentID: parentID, ParentPath: parentPath, ParentPathKnown: true,
			ETag: `"r,1"`,
		}
	}
	for _, tc := range []finishIntoPlaceholderCase{
		{name: "folder", path: "docs/doc.txt", parentID: "folder-docs", item: inDocs(graph.Item{ETag: `"f,1"`, IsFolder: true})},
		{name: "deleted", path: "docs/doc.txt", parentID: "folder-docs", item: inDocs(graph.Item{ETag: `"d,1"`, IsDeleted: true})},
		{name: "package", path: "docs/doc.txt", parentID: "folder-docs", item: inDocs(graph.Item{ETag: `"k,1"`, IsPackage: true})},
		{name: "unknown size", path: "docs/doc.txt", parentID: "folder-docs", item: inDocs(graph.Item{ETag: `"u,1"`, Size: -1})},
		{
			name: "renamed online", path: "docs/doc.txt", parentID: "folder-docs",
			item: graph.Item{ID: testPlaceholderID, Name: renamedPath, ParentID: "folder-docs", ETag: `"n,1"`},
		},
		{
			name: "moved to another folder", path: "docs/doc.txt", parentID: "folder-docs",
			item: graph.Item{ID: testPlaceholderID, Name: "doc.txt", ParentID: "folder-other", ETag: `"m,1"`},
		},
		{name: "moved out of the drive root", path: "doc.txt", parentID: syncexec.GraphRootID, item: atRoot("doc.txt", "folder-other", "other")},
		{
			name: "without an eTag", path: "docs/doc.txt", parentID: "folder-docs", item: inDocs(graph.Item{}),
			wantFinish: true, wantErr: "has no eTag",
		},
		{name: "still in its folder", path: "docs/doc.txt", parentID: "folder-docs", item: inDocs(graph.Item{ETag: `"s,1"`}), wantFinish: true},
		{name: "still at the drive root", path: "doc.txt", parentID: syncexec.GraphRootID, item: atRoot("doc.txt", "root-id", ""), wantFinish: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			finished, uploads := runFinishIntoPlaceholderCase(t, &tc)

			assert.Equal(t, tc.wantFinish, finished)
			if !tc.wantFinish || tc.wantErr != "" {
				assert.Zero(t, uploads, "nothing is written into an item that is not this create's placeholder")
			}
		})
	}
}

// runFinishIntoPlaceholderCase reads tc's item back as the placeholder of a
// create at tc's path and reports whether the create finished into it and
// how many uploads by ID it sent.
func runFinishIntoPlaceholderCase(t *testing.T, tc *finishIntoPlaceholderCase) (finished bool, uploads int) {
	t.Helper()

	ul := &syncfixture.CreatingTestUploader{}
	ul.UploadToItemFn = func(
		context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc,
	) (*graph.Item, error) {
		uploads++
		return &graph.Item{ID: testPlaceholderID}, nil
	}
	_, logger := syncfixture.NewDebugLogBuffer()
	e, syncRoot := newPendingCreateTestExecutorWith(t, ul, logger, func(in *syncexec.ExecutorInputs) {
		in.Items = &syncfixture.ExecutorMockItemClient{GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
			item := tc.item
			return &item, nil
		}}
	})
	local := syncfixture.WriteExecTestFile(t, syncRoot, tc.path, "my words\n")

	_, finished, err := e.FinishIntoPlaceholderForTest(t.Context(), (&syncexec.ActionForTest{Type: syncdomain.ActionUpload, Item: syncfixture.ItemAt(tc.path), Path: tc.path}).Work(),
		driveid.New(syncfixture.TestDriveID), tc.parentID, testPlaceholderID, tc.path, local)
	if tc.wantErr != "" {
		require.ErrorContains(t, err, tc.wantErr)
	} else {
		require.NoError(t, err)
	}

	return finished, uploads
}

// Validates: R-2.8.7, R-5.6.15
//
// The read of the placeholder a refused create would finish into is a read
// made while resolving the 409, and one that fails is that read's failure,
// classified by its own answer (an outage, a throttle). Taken for "not my
// placeholder", it fell through to the folder listing and came back as a
// stale plan under the 409's status. A placeholder that is gone (404) is
// still no placeholder: the listing decides.
func TestFinishIntoPlaceholder_AReadThatFailsIsThatReadsFailure(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	newExecutor := func(t *testing.T, readErr error) (*syncexec.Executor, string) {
		t.Helper()

		_, logger := syncfixture.NewDebugLogBuffer()
		e, syncRoot := newPendingCreateTestExecutorWith(t, &syncfixture.CreatingTestUploader{}, logger, func(in *syncexec.ExecutorInputs) {
			in.Items = &syncfixture.ExecutorMockItemClient{GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
				return nil, readErr
			}}
		})

		return e, syncfixture.WriteExecTestFile(t, syncRoot, "doc.txt", "my words\n")
	}

	for _, read := range followUpReadFailures() {
		t.Run(read.name, func(t *testing.T) {
			t.Parallel()

			e, local := newExecutor(t, read.err)
			_, finished, err := e.FinishIntoPlaceholderForTest(t.Context(), (&syncexec.ActionForTest{Type: syncdomain.ActionUpload, Item: syncfixture.ItemAt("doc.txt"), Path: "doc.txt"}).Work(),
				driveID, syncexec.GraphRootID, testPlaceholderID, "doc.txt", local)

			assert.True(t, finished, "the failed read settles the attempt")
			requireClassifiedAsTheRead(t, read, syncdomain.ActionUpload, driveID, syncexec.UploadTransferError(err))
		})
	}

	t.Run("gone", func(t *testing.T) {
		t.Parallel()

		e, local := newExecutor(t, graph.ErrNotFound)
		_, finished, err := e.FinishIntoPlaceholderForTest(t.Context(), (&syncexec.ActionForTest{Type: syncdomain.ActionUpload, Item: syncfixture.ItemAt("doc.txt"), Path: "doc.txt"}).Work(),
			driveID, syncexec.GraphRootID, testPlaceholderID, "doc.txt", local)

		require.NoError(t, err)
		assert.False(t, finished, "a placeholder that is gone is no placeholder")
	})
}

// dispatchTestCreate queues the create of the new file doc.txt as action id
// and lets rt's loop dispatch it to a worker.
func dispatchTestCreate(t *testing.T, rt *watchRuntime, id int64) *syncdomain.TrackedAction {
	t.Helper()

	const path = "doc.txt"
	return dispatchTestAction(t, rt, id, &syncdomain.Action{
		Type: syncdomain.ActionUpload, Item: syncfixture.ItemAt(path), Path: path, DriveID: rt.cfg.driveID,
	})
}

// dispatchTestAction queues action as action id and lets rt's loop dispatch
// it to a worker, which leaves it running.
func dispatchTestAction(t *testing.T, rt *watchRuntime, id int64, action *syncdomain.Action) *syncdomain.TrackedAction {
	t.Helper()

	queued := rt.sched.Track(action, id)
	rt.sched.Queued(queued)
	rt.replaceOutbox([]*syncdomain.TrackedAction{queued})
	_, err := rt.runNonDrainingWatchStep(t.Context(), &watchPipeline{}, nil)
	require.NoError(t, err)
	select {
	case dispatched := <-rt.dispatchCh:
		require.Equal(t, queued.ID, dispatched.ID)
	default:
		require.Fail(t, "the create was not dispatched")
	}

	return queued
}

// failTestCreate completes the dispatched create as one whose answer was
// lost, a second after clock's now, and returns when it ended.
func failTestCreate(t *testing.T, rt *watchRuntime, bl syncdomain.SyncedState, clock *syncfixture.ManualClock, create *syncdomain.TrackedAction) time.Time {
	t.Helper()

	clock.Advance(time.Second)
	endedAt := clock.Now()
	require.NoError(t, rt.handleWatchActionCompletion(t.Context(), &watchPipeline{bl: bl}, syncexec.CompletionForTest(&syncdomain.ActionCompletion{
		Item: syncfixture.ItemAt(create.Action.Path),
		Path: create.Action.Path, DriveID: rt.cfg.driveID, ActionType: syncdomain.ActionUpload, ActionID: create.ID,
		Err: scenarioCreateAnswerLost(filepath.Base(create.Action.Path)), ErrMsg: "create answer lost",
	})))

	return endedAt
}

// pollWatchTest is a watch runtime past one synced pass, with keep.txt on
// both sides and a fresh intent at doc.txt whose file the user removed.
type pollWatchTest struct {
	remote *moveScenarioRemote
	eng    *testEngine
	rt     *watchRuntime
	bl     syncdomain.SyncedState
	clock  *syncfixture.ManualClock
	root   string
}

func newPollWatchTest(t *testing.T) *pollWatchTest {
	t.Helper()

	return newPollWatchTestWith(t, "")
}

// newPollWatchTestWith is newPollWatchTest where OneDrive answered the create
// with placeholder, the empty item it made.
func newPollWatchTestWith(t *testing.T, placeholder string) *pollWatchTest {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	eng, root := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 12, 10, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	runScenarioPass(t, eng)
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	require.NoError(t, recordCreate(t.Context(), eng.store, &syncdomain.PendingCreate{
		Path: "doc.txt", ItemID: placeholder,
	}))

	judgeCreates(t, rt, bl) // sees that the file is gone here

	return &pollWatchTest{remote: remote, eng: eng, rt: rt, bl: bl, clock: clock, root: root}
}

// poll applies a batch whose poll began at startedAt, the kind a poll that
// returned no items sends or, withEvents, one that carries another change,
// and returns the store transactions it cost.
func (w *pollWatchTest) poll(t *testing.T, startedAt time.Time, withEvents bool) int {
	t.Helper()

	batch := syncobserve.RemoteObservationBatch{Source: syncobserve.RemoteObservationBatchPrimaryWatch, PollStartedAt: startedAt, PollOnly: true}
	if withEvents {
		keep, ok := w.remote.itemAt("keep.txt")
		require.True(t, ok)
		batch = syncobserve.RemoteObservationBatch{
			Source: syncobserve.RemoteObservationBatchPrimaryWatch, PollStartedAt: startedAt,
			Observed: []syncdomain.ObservedItem{{
				DriveID: w.remote.driveID, ItemID: keep.ID, ParentID: "root", Path: "keep.txt",
				ItemType: syncdomain.ItemTypeFile, Hash: keep.QuickXorHash, Size: keep.Size,
				Mtime: keep.ModifiedAt.UnixNano(), ETag: `"keep-touched"`,
			}},
		}
	}
	collector := perf.NewCollector(nil)
	require.NoError(t, w.rt.handleRemoteObservationBatch(perf.WithCollector(t.Context(), collector), &batch))

	return collector.Snapshot().DBTransactionCount
}

// intentKept reports whether the intent at doc.txt outlived the poll.
func (w *pollWatchTest) intentKept(t *testing.T) bool {
	t.Helper()

	judgeCreates(t, w.rt, w.bl)

	pending, found, err := pendingCreateAt(t.Context(), w.eng.store, "doc.txt")
	require.NoError(t, err)
	require.True(t, !found || pending.ItemID == "", "the row stays an intent")

	return found
}

// judgeCreates has a watch judge the creates it is not sure of,
// which it does with the replan after a poll: the poll alone, which the
// plan has judge them, says only what it saw.
func judgeCreates(t *testing.T, rt *watchRuntime, bl syncdomain.SyncedState) {
	t.Helper()

	rt.queuePendingReplan()
	_, err := rt.runPendingWatchReplan(t.Context(), &watchPipeline{bl: bl, mode: syncdomain.SyncBidirectional})
	require.NoError(t, err)
}

// Validates: R-5.6.15
//
// A watch replan observes the local tree only, so the fresh intent of a
// create whose file the user removed stayed until the next start or the
// 72-hour expiry, and in that window an empty file another device made at the
// path was claimed and then deleted. Once a remote poll that began after the
// last create attempt at the path ended has been applied without claiming
// anything there, every create of that attempt that landed has been seen, and
// the intent is dropped: after a poll that returned no items as after one
// with other changes. A poll that returned no items costs no replan and no
// store write unless it drops an intent. Only the intent of the attempt is
// judged: one at a path no attempt of this process ended at stays for the
// start pass or its TTL.
//
//stress:repeat
func TestWatch_FreshIntentOfAGoneFileIsDroppedAfterTheNextRemotePoll(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		withEvents bool
	}{
		{name: "zero-event poll"},
		{name: "poll with other events", withEvents: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newPollWatchTest(t)
			require.NoError(t, recordCreate(t.Context(), w.eng.store, &syncdomain.PendingCreate{
				Path: "elsewhere.txt",
			}))
			endedAt := failTestCreate(t, w.rt, w.bl, w.clock, dispatchTestCreate(t, w.rt, 1))

			w.poll(t, endedAt.Add(time.Second), tc.withEvents)

			assert.False(t, w.intentKept(t), "dropped once a poll that began after the attempt was applied")
		})
	}
}

// Validates: R-5.6.15
//
// A poll that began after the attempt ended judges its intent, and keeps it
// while the local tree still holds the file: its create may still be retried.
// The path stays in memory, so a later poll judges it again and drops the
// intent once the file is gone.
//
//stress:repeat
func TestWatch_PollKeepsTheIntentOfAFileThatIsStillThere(t *testing.T) {
	t.Parallel()

	w := newPollWatchTest(t)
	syncfixture.WriteLocalFile(t, w.root, "doc.txt", "my words\n")
	judgeCreates(t, w.rt, w.bl)
	require.NoError(t, w.eng.store.ApplyLocalStatePatch(t.Context(), []syncdomain.LocalStateRow{{
		Path: "doc.txt", ItemType: syncdomain.ItemTypeFile, Hash: "my-hash", Size: 9,
	}}, nil))
	endedAt := failTestCreate(t, w.rt, w.bl, w.clock, dispatchTestCreate(t, w.rt, 1))

	w.poll(t, endedAt.Add(time.Second), false)
	assert.True(t, w.intentKept(t), "the intent is kept: the file is still there")

	require.NoError(t, os.Remove(filepath.Join(w.root, "doc.txt")))
	judgeCreates(t, w.rt, w.bl)
	require.NoError(t, w.eng.store.ApplyLocalStatePatch(t.Context(), nil, []string{"doc.txt"}))
	w.poll(t, endedAt.Add(2*time.Second), false)
	assert.False(t, w.intentKept(t), "a later poll drops it once the file is gone")
}

// Validates: R-5.6.15, R-2.8.5
//
// A mount-root engine's watch polls its folder on its own goroutine. Its
// batches carry when their poll began, as the primary watch's do, so the
// fresh intent of a create whose file the user removed is dropped there too;
// unstamped, a create attempt in a mount-root engine never ended. A poll
// that saw no events hands over a batch as well (its findings clear the
// read-denied issue), and ends the attempt the same way.
//
//stress:repeat
func TestWatch_MountRootPollDropsTheFreshIntentOfAGoneFile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		withEvents bool
	}{
		{name: "zero-event poll"},
		{name: "poll with events", withEvents: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			w := newMountRootWatchTest(t, tc.withEvents)
			endedAt := failTestCreate(t, w.rt, w.bl, w.clock, dispatchTestCreate(t, w.rt, 1))
			w.clock.Advance(time.Second)
			polledAt := w.clock.Now()

			batches := make(chan syncobserve.RemoteObservationBatch)
			cancel, done := synctest.RunInBackground(t, t.Context(), func(ctx context.Context) error {
				return w.rt.watchMountRootRemote(ctx, w.bl, batches, syncdomain.MinPollInterval)
			})
			batch := synctest.ReceiveWithin(t, batches, "the mount-root poll's batch")

			assert.Equal(t, syncobserve.RemoteObservationBatchMountRoot, batch.Source)
			assert.Equal(t, polledAt, batch.PollStartedAt, "stamped when the poll began")
			assert.True(t, batch.PollStartedAt.After(endedAt))
			assert.NotNil(t, batch.ApplyAck, "a whole batch, whose apply the poll waits for")
			ended, end := context.WithCancel(t.Context())
			end()
			require.ErrorIs(t, w.rt.listing.Take(ended), context.Canceled, "no full check lists the folder before the batch is saved")
			require.NoError(t, w.rt.handleRemoteObservationBatch(t.Context(), &batch))
			synctest.StopWatch(t, cancel, done)

			judgeCreates(t, w.rt, w.bl)
			_, found, err := pendingCreateAt(t.Context(), w.eng.store, "doc.txt")
			require.NoError(t, err)
			assert.False(t, found, "dropped once the poll that began after the attempt was applied")
		})
	}
}

// Validates: R-5.6.15, R-2.17.2
//
// The create of doc.txt never landed, and the user removed the file. After a
// poll that shows so, another device makes an empty doc.txt: it is that
// device's file, brought here, and never deleted as the empty item of the
// create.
//
//stress:repeat
func TestWatch_AnEmptyFileAnotherDeviceMakesAfterALostCreateIsKept(t *testing.T) {
	t.Parallel()

	w := newPollWatchTest(t)
	endedAt := failTestCreate(t, w.rt, w.bl, w.clock, dispatchTestCreate(t, w.rt, 1))
	w.poll(t, endedAt.Add(time.Second), false)
	judgeCreates(t, w.rt, w.bl)
	w.clock.Advance(time.Minute)
	w.remote.putFileAt(t, "doc.txt", "")

	report := runScenarioPass(t, w.eng)

	assert.Equal(t, 1, report.Downloads)
	assert.Empty(t, w.remote.deletes, "the other device's file is not deleted")
	want := map[string]string{"keep.txt": "keep\n", "doc.txt": ""}
	assert.Equal(t, want, w.remote.tree(), "OneDrive")
	assert.Equal(t, want, harnessLocalTree(t, w.root), "this computer")
	requireScenarioQuietPlan(t, w.eng)
}

// mountRootWatchTest is a mount-root engine's watch runtime past one synced
// pass of an empty folder, with a fresh intent at doc.txt whose file the
// user removed.
type mountRootWatchTest struct {
	eng   *testEngine
	rt    *watchRuntime
	bl    syncdomain.SyncedState
	clock *syncfixture.ManualClock
}

// newMountRootWatchTest builds a mountRootWatchTest whose folder's polls
// after the first report a new folder when withEvents, and nothing otherwise.
func newMountRootWatchTest(t *testing.T, withEvents bool) *mountRootWatchTest {
	t.Helper()

	const mountRoot = "mount-root-root"
	driveID := driveid.New(syncfixture.EngineTestDriveID)
	var polls atomic.Int32
	mock := &syncfixture.EngineMockClient{
		ListChildrenFn: func(context.Context, driveid.ID, string) ([]graph.Item, error) { return nil, nil }, // asked about doc.txt
		FolderDeltaFn: func(_ context.Context, _ driveid.ID, folderID, token string) ([]graph.Item, string, error) {
			polls.Add(1)
			assert.Equal(t, mountRoot, folderID)
			if token == "" || !withEvents {
				return nil, folderDeltaToken, nil
			}
			return []graph.Item{{
				ID: "folder-new", Name: "new", ParentID: mountRoot, DriveID: driveID, IsFolder: true, ETag: `"n,1"`,
			}}, folderDeltaToken, nil
		},
	}
	eng, _ := newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), func(inputs *engineInputs) {
		inputs.RemoteRootItemID = mountRoot
		inputs.RemoteRootDeltaCapable = true
	})
	clock := syncfixture.NewManualClock(time.Date(2026, 11, 13, 10, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	runScenarioPass(t, eng)
	require.Positive(t, polls.Load(), "the pass read the folder")
	setupWatchEngine(t, eng)
	rt := testWatchRuntime(t, eng)
	rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
	bl, err := eng.store.Load(t.Context())
	require.NoError(t, err)
	require.NoError(t, recordCreate(t.Context(), eng.store, &syncdomain.PendingCreate{
		Path: "doc.txt",
	}))

	judgeCreates(t, rt, bl) // sees that the file is gone here

	return &mountRootWatchTest{eng: eng, rt: rt, bl: bl, clock: clock}
}

// Validates: R-5.6.15
//
// A poll proves the create of an attempt was seen only when it began after
// the attempt ended and while no other create at the path was running: one
// that began earlier, or while a retry was in flight, may have missed it. Such
// a poll keeps the intent, and costs no store write and no replan; the next
// poll that began after the last attempt ended drops it.
//
//stress:repeat
func TestWatch_PollThatMayHaveMissedTheCreateKeepsTheIntent(t *testing.T) {
	t.Parallel()

	t.Run("began before the attempt ended", func(t *testing.T) {
		t.Parallel()

		w := newPollWatchTest(t)
		endedAt := failTestCreate(t, w.rt, w.bl, w.clock, dispatchTestCreate(t, w.rt, 1))

		assert.Zero(t, w.poll(t, endedAt.Add(-time.Second/2), false), "nothing to judge: no store access")
		assert.Nil(t, w.rt.resources.dirtyBuf.FlushImmediate(), "and no replan")
		assert.True(t, w.intentKept(t))

		w.poll(t, endedAt.Add(time.Second), false)
		assert.False(t, w.intentKept(t), "the next poll that began after the attempt drops it")
	})

	t.Run("another create at the path in flight", func(t *testing.T) {
		t.Parallel()

		w := newPollWatchTest(t)
		failTestCreate(t, w.rt, w.bl, w.clock, dispatchTestCreate(t, w.rt, 1))
		retry := dispatchTestCreate(t, w.rt, 2)

		assert.Zero(t, w.poll(t, w.clock.Now().Add(time.Second), false), "nothing to judge: no store access")
		assert.True(t, w.intentKept(t))

		endedAt := failTestCreate(t, w.rt, w.bl, w.clock, retry)
		w.poll(t, endedAt.Add(time.Second), false)
		assert.False(t, w.intentKept(t), "dropped once the retry ended and a later poll was applied")
	})
}
