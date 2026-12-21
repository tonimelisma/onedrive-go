package syncexec

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// actionLogStore is an ExecutorStore with no observed truth, so every action
// is fresh, whose baseline and failures a test sets.
type actionLogStore struct {
	baseline  *syncdomain.BaselineSnapshot
	loadErr   error
	commitErr error
}

func (s *actionLogStore) CommitMutation(context.Context, *syncdomain.BaselineMutation) error {
	return s.commitErr
}

func (s *actionLogStore) GetLocalStateByPath(context.Context, string) (*syncdomain.LocalStateRow, bool, error) {
	return nil, false, nil
}

func (s *actionLogStore) GetRemoteStateByID(context.Context, driveid.ID, string) (*syncdomain.RemoteStateRow, bool, error) {
	return nil, false, nil
}

func (s *actionLogStore) GetRemoteStateByPath(context.Context, string, driveid.ID) (*syncdomain.RemoteStateRow, bool, error) {
	return nil, false, nil
}

func (s *actionLogStore) Load(context.Context) (syncdomain.BaselineView, error) {
	if s.loadErr != nil {
		return nil, s.loadErr
	}

	return s.baseline, nil
}

func (s *actionLogStore) ReadObservationState(context.Context) (*syncdomain.ObservationState, error) {
	return &syncdomain.ObservationState{}, nil
}

// actionLogClients are Graph fakes that answer every call an action makes.
func actionLogClients() (*syncfixture.ExecutorMockItemClient, *syncfixture.ExecutorMockDownloader, *syncfixture.ExecutorMockUploader) {
	items := &syncfixture.ExecutorMockItemClient{
		CreateFolderFn: func(_ context.Context, _ driveid.ID, _, name string) (*graph.Item, error) {
			return &graph.Item{ID: "created-" + name, Name: name, IsFolder: true}, nil
		},
		MoveItemFn: func(_ context.Context, _ driveid.ID, itemID, _, _ string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, ETag: "moved"}, nil
		},
		DeleteItemFn: func(context.Context, driveid.ID, string) error { return nil },
	}
	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("downloaded"))
			return int64(n), err
		},
	}
	ul := &syncfixture.ExecutorMockUploader{
		UploadFn: func(_ context.Context, _ driveid.ID, _, name string, _ io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "uploaded-" + name, Name: name, Size: size}, nil
		},
	}

	return items, dl, ul
}

// runLoggedAction runs action as a worker does and returns what it logged.
func runLoggedAction(
	t *testing.T, ctx context.Context, store *actionLogStore, action *syncdomain.Action, prepare func(root string),
) []synctest.CapturedRecord {
	t.Helper()

	capture, logger := synctest.NewLogCapture()
	items, dl, ul := actionLogClients()
	root := t.TempDir()
	tree, err := synctree.Open(root)
	require.NoError(t, err)
	cfg := mustNewExecutorConfig(t, &ExecutorInputs{
		Items: items, Transfers: driveops.NewTransferManager(dl, ul, nil, logger), SyncTree: tree,
		DriveID: driveid.New(synctest.TestDriveID), Logger: logger,
	})
	if prepare != nil {
		prepare(root)
	}
	if store.baseline == nil {
		store.baseline = syncfixture.EmptyBaseline()
	}
	pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Store: store, Logger: logger, CompletionBuffer: 1})
	pool.ExecuteActionForTest(ctx, &syncdomain.TrackedAction{ID: 7, Action: *action})
	<-pool.Completions()

	return capture.Records()
}

// recordsNamed are the records whose message is message.
func recordsNamed(records []synctest.CapturedRecord, message string) []synctest.CapturedRecord {
	var out []synctest.CapturedRecord
	for _, record := range records {
		if record.Message == message {
			out = append(out, record)
		}
	}

	return out
}

// requireOneRecord returns the only record whose message is message.
func requireOneRecord(t *testing.T, records []synctest.CapturedRecord, message string) synctest.CapturedRecord {
	t.Helper()

	found := recordsNamed(records, message)
	require.Len(t, found, 1, "records named %q", message)

	return found[0]
}

// loggedAction is an action that succeeds, and what its records say.
type loggedAction struct {
	name    string
	action  syncdomain.Action
	prepare func(string)
	started map[string]string
	ended   map[string]string
	// did is the record that names what the action changed.
	did string
}

// localFile prepares a.txt in the sync folder.
func localFile(t *testing.T, content string) func(string) {
	t.Helper()
	return func(root string) {
		require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte(content), 0o600))
	}
}

func loggedTransfersAndDeletes(t *testing.T) []loggedAction {
	t.Helper()

	driveID := driveid.New(synctest.TestDriveID)
	contentHash := func(content string) string {
		path := filepath.Join(t.TempDir(), "content")
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		hash, err := driveops.ComputeQuickXorHashContext(t.Context(), path)
		require.NoError(t, err)

		return hash
	}

	return []loggedAction{
		{
			name: "download",
			action: syncdomain.Action{
				Type: syncdomain.ActionDownload, Path: "a.txt", ItemID: "item1", DriveID: driveID,
				View: &syncdomain.PathView{Path: "a.txt", Remote: &syncdomain.RemoteState{
					ItemID: "item1", ItemType: syncdomain.ItemTypeFile, Size: 10, SizeKnown: true,
				}},
			},
			started: map[string]string{"action": "download", "planned_sides": "remote", "size": "10"},
			ended:   map[string]string{"bytes": "10", "item_id": "item1"},
			did:     "download published",
		},
		{
			name: "upload",
			action: syncdomain.Action{
				Type: syncdomain.ActionUpload, Path: "a.txt", DriveID: driveID, View: &syncdomain.PathView{Path: "a.txt"},
			},
			prepare: localFile(t, "local"),
			started: map[string]string{"action": "upload", "planned_sides": ""},
			ended:   map[string]string{"bytes": "5", "item_id": "uploaded-a.txt"},
			did:     "upload creates a new remote item",
		},
		{
			name: "local delete",
			action: syncdomain.Action{
				Type: syncdomain.ActionLocalDelete, Path: "a.txt", ItemID: "item1", DriveID: driveID,
				View: &syncdomain.PathView{Path: "a.txt", Baseline: &syncdomain.BaselineEntry{LocalHash: contentHash("synced")}},
			},
			prepare: localFile(t, "synced"),
			started: map[string]string{"action": "local_delete", "planned_sides": "baseline"},
			ended:   map[string]string{"item_id": "item1"},
			did:     "kept local file in the trash",
		},
		{
			name: "remote delete",
			action: syncdomain.Action{
				Type: syncdomain.ActionRemoteDelete, Path: "a.txt", ItemID: "item1", DriveID: driveID,
				View: &syncdomain.PathView{Path: "a.txt"},
			},
			started: map[string]string{"action": "remote_delete", "item_id": "item1"},
			ended:   map[string]string{"item_id": "item1"},
			did:     "deleted remote item",
		},
	}
}

func loggedMovesAndCreates(t *testing.T) []loggedAction {
	t.Helper()

	driveID := driveid.New(synctest.TestDriveID)

	return []loggedAction{
		{
			name: "local move",
			action: syncdomain.Action{
				Type: syncdomain.ActionLocalMove, Path: "b.txt", OldPath: "a.txt", ItemID: "item1", DriveID: driveID,
				View: &syncdomain.PathView{Path: "b.txt"},
			},
			prepare: localFile(t, "x"),
			started: map[string]string{"action": "local_move", "old_path": "a.txt"},
			ended:   map[string]string{"item_id": "item1"},
			did:     "local move complete",
		},
		{
			name: "remote move",
			action: syncdomain.Action{
				Type: syncdomain.ActionRemoteMove, Path: "b.txt", OldPath: "a.txt", ItemID: "item1", DriveID: driveID,
				View: &syncdomain.PathView{Path: "b.txt"},
			},
			started: map[string]string{"action": "remote_move", "old_path": "a.txt"},
			ended:   map[string]string{"item_id": "item1"},
			did:     "remote move complete",
		},
		{
			name: "local folder create",
			action: syncdomain.Action{
				Type: syncdomain.ActionFolderCreate, CreateSide: syncdomain.CreateLocal, Path: "dir", ItemID: "item1",
				DriveID: driveID, View: &syncdomain.PathView{Path: "dir"},
			},
			started: map[string]string{"action": "folder_create", "create_side": syncdomain.CreateLocal.String()},
			ended:   map[string]string{"item_id": "item1"},
			did:     "created local folder",
		},
		{
			name: "remote folder create",
			action: syncdomain.Action{
				Type: syncdomain.ActionFolderCreate, CreateSide: syncdomain.CreateRemote, Path: "dir",
				DriveID: driveID, View: &syncdomain.PathView{Path: "dir"},
			},
			started: map[string]string{"action": "folder_create", "create_side": syncdomain.CreateRemote.String()},
			ended:   map[string]string{"item_id": "created-dir"},
			did:     "created remote folder",
		},
		{
			name: "conflict copy",
			action: syncdomain.Action{
				Type: syncdomain.ActionConflictCopy, Path: "a.txt", ItemID: "item1", DriveID: driveID,
				View: &syncdomain.PathView{Path: "a.txt"},
			},
			prepare: localFile(t, "x"),
			started: map[string]string{"action": "conflict_copy"},
			ended:   map[string]string{"item_id": "item1"},
			did:     "saved conflict copy",
		},
	}
}

// Validates: R-6.6.42
func TestWorkerLogsStartAndOutcomeOfEveryActionType(t *testing.T) {
	t.Parallel()

	for _, tt := range append(loggedTransfersAndDeletes(t), loggedMovesAndCreates(t)...) {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			records := runLoggedAction(t, t.Context(), &actionLogStore{}, &tt.action, tt.prepare)

			started := requireOneRecord(t, records, "action started")
			ended := requireOneRecord(t, records, "action finished")
			for _, record := range []synctest.CapturedRecord{started, ended} {
				assert.Equal(t, slog.LevelDebug, record.Level)
				assert.Equal(t, "7", record.Attrs["action_id"])
				assert.Equal(t, tt.action.Path, record.Attrs["path"])
				assert.Equal(t, tt.started["action"], record.Attrs["action"])
			}
			for key, want := range tt.started {
				assert.Equal(t, want, started.Attrs[key], key)
			}
			for key, want := range tt.ended {
				assert.Equal(t, want, ended.Attrs[key], key)
			}
			assert.Equal(t, "succeeded", ended.Attrs["outcome"])
			assert.Contains(t, ended.Attrs, "duration")
			assert.NotContains(t, ended.Attrs, "error")
			requireOneRecord(t, records, tt.did)
		})
	}
}

// Validates: R-6.6.42
func TestWorkerLogsHowAnUnfinishedActionEnded(t *testing.T) {
	t.Parallel()

	errStore := errors.New("store is closed")
	folder := syncdomain.Action{
		Type: syncdomain.ActionFolderCreate, CreateSide: syncdomain.CreateLocal, Path: "dir",
		View: &syncdomain.PathView{Path: "dir"},
	}
	gone := syncdomain.Action{Type: syncdomain.ActionLocalDelete, Path: "gone.txt", View: &syncdomain.PathView{Path: "gone.txt"}}

	tests := []struct {
		name    string
		stopped bool
		store   *actionLogStore
		action  syncdomain.Action
		outcome string
		stage   string
		err     string
	}{
		{
			name: "baseline unreadable", store: &actionLogStore{loadErr: errStore}, action: folder,
			outcome: "failed", stage: "load the baseline", err: errStore.Error(),
		},
		{
			name: "outcome not recorded", store: &actionLogStore{commitErr: errStore}, action: folder,
			outcome: "failed", stage: "record the finished action", err: errStore.Error(),
		},
		{name: "superseded by the executor", store: &actionLogStore{}, action: gone, outcome: "superseded"},
		{
			name: "run ended", stopped: true, store: &actionLogStore{}, action: folder,
			outcome: "canceled", stage: "check the plan is current", err: "context canceled",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.stopped {
				cancel()
			}
			records := runLoggedAction(t, ctx, tt.store, &tt.action, nil)

			ended := requireOneRecord(t, records, "action finished")
			assert.Equal(t, tt.outcome, ended.Attrs["outcome"])
			assert.Equal(t, tt.stage, ended.Attrs["stage"])
			assert.Contains(t, ended.Attrs["error"], tt.err)
			if tt.stage == "" {
				// The executor's own record carries the error, once.
				assert.NotContains(t, ended.Attrs, "error")
				assert.Contains(t, requireOneRecord(t, records, "action failed").Attrs, "error")
			}
		})
	}
}
