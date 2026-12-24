package syncexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// stepLog is the store's part in running steps: it keeps what was written
// down, and refuses a context that has ended as a store does.
type stepLog struct {
	mu    sync.Mutex
	noted []string
	// kept is what the note that stands knows, nil when none does.
	kept     *syncdecide.Facts
	recorded map[string]*syncdecide.Result
	onNote   func()
	// noteErr and recordErr are what the store answers, when set.
	noteErr, recordErr error
}

func (l *stepLog) NoteStep(ctx context.Context, step *syncdecide.Step, known *syncdecide.Facts, _ int64) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kept = known
	l.noted = append(l.noted, step.To.Name)
	if l.onNote != nil {
		l.onNote()
	}

	return errors.Join(l.noteErr, refusedBy(ctx))
}

func (l *stepLog) ForgetStep(ctx context.Context, _ *syncdecide.Step) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.kept = nil

	return refusedBy(ctx)
}

func (l *stepLog) RecordStep(ctx context.Context, work *StepWork) error {
	if err := errors.Join(l.recordErr, refusedBy(ctx)); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recorded[work.Action.Path] = work.Result

	return nil
}

func refusedBy(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write to the store: %w", err)
	}

	return nil
}

// stepsOf are the steps of actions, numbered from first, with a store that
// takes every record.
func stepsOf(first int64, actions ...syncdomain.Action) *StepBook {
	book := NewStepBook(&stepLog{recorded: map[string]*syncdecide.Result{}})
	for i := range actions {
		book.Put(first+int64(i), stepOf(&actions[i]))
	}

	return book
}

// stepOf is a step that action carries out.
func stepOf(action *syncdomain.Action) *StepWork {
	side := syncdecide.Here
	switch action.Type { //nolint:exhaustive // the rest is a make here
	case syncdomain.ActionUpload, syncdomain.ActionRemoteMove, syncdomain.ActionRemoteDelete:
		side = syncdecide.OneDrive
	case syncdomain.ActionFolderCreate:
		if action.CreateSide == syncdomain.CreateRemote {
			side = syncdecide.OneDrive
		}
	default:
	}
	work := makeStep(action, side, nil)
	switch action.Type { //nolint:exhaustive // the rest is a make here
	case syncdomain.ActionLocalMove, syncdomain.ActionRemoteMove:
		work.Step.Kind = syncdecide.Move
	case syncdomain.ActionLocalDelete, syncdomain.ActionRemoteDelete:
		work.Step.Kind = syncdecide.Delete
	default:
	}

	return work
}

// makeStep is the step that makes the item an action creates or transfers.
func makeStep(action *syncdomain.Action, side syncdecide.Side, folders map[string]string) *StepWork {
	itemType := syncdomain.ItemTypeFile
	if action.Type == syncdomain.ActionFolderCreate {
		itemType = syncdomain.ItemTypeFolder
	}

	return &StepWork{
		Step: syncdecide.Step{
			Kind: syncdecide.Make, Type: itemType, Side: side, To: syncdecide.Place{Name: filepath.Base(action.Path)}, Version: 1,
		},
		Action: *action, RemotePath: action.Path, Folders: folders,
	}
}

// Validates: R-5.1, R-5.1.1, R-6.8.9
//
// The workers run the steps they are handed, each into the folder the step
// names, record what each left, and tell the engine, which alone counts them
// and says that they are complete. A step that failed is not recorded.
//
//stress:repeat
func TestWorkerPool_RecordsTheStepsItRan(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newWorkerTestSetup(t)
	driveID := driveid.New(syncfixture.TestDriveID)
	cfg.items = &syncfixture.WorkerMockItemClient{
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			return &graph.Item{ID: itemID, IsFolder: true}, nil
		},
	}
	const failing = "fail-id"
	var parentID string
	cfg.transferMgr = driveops.NewTransferManager(&syncfixture.WorkerMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, itemID string, w io.Writer) (int64, error) {
			if itemID == failing {
				return 0, errors.New("simulated failure")
			}
			n, err := w.Write([]byte("file-content"))

			return int64(n), err
		},
	}, &syncfixture.WorkerMockUploader{
		UploadFn: func(
			_ context.Context, _ driveid.ID, parent, _ string, _ io.ReaderAt, _ int64, _ time.Time, _ graph.ProgressFunc,
		) (*graph.Item, error) {
			parentID = parent

			return &graph.Item{ID: "uploaded", ETag: "e1"}, nil
		},
	}, nil, synctest.TestLogger(t))
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "Renamed"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "Renamed", "doc.txt"), []byte("upload content"), 0o600))

	remote := &syncdomain.RemoteState{ItemID: "folder-id", DriveID: driveID, ItemType: syncdomain.ItemTypeFolder}
	actions := []syncdomain.Action{
		{
			Type: syncdomain.ActionFolderCreate, Path: "New", DriveID: driveID, ItemID: "folder-id",
			CreateSide: syncdomain.CreateLocal, Remote: remote,
		},
		{Type: syncdomain.ActionDownload, Path: "New/file.txt", DriveID: driveID, ItemID: "file-id"},
		{Type: syncdomain.ActionUpload, Path: "Renamed/doc.txt", DriveID: driveID},
		{Type: syncdomain.ActionDownload, Path: "fail.txt", DriveID: driveID, ItemID: failing},
	}
	folders := map[string]string{"New": "folder-id", "Renamed": "renamed-id"}
	log := &stepLog{recorded: map[string]*syncdecide.Result{}}
	book := NewStepBook(log)
	works := []*StepWork{
		makeStep(&actions[0], syncdecide.Here, nil), makeStep(&actions[1], syncdecide.Here, folders),
		makeStep(&actions[2], syncdecide.OneDrive, folders), makeStep(&actions[3], syncdecide.Here, nil),
	}
	// OneDrive still has the old name of the folder the upload goes into.
	works[2].RemotePath = "Old/doc.txt"

	acts := newTestActions()
	for i := range actions {
		book.Put(int64(i), works[i])
	}
	acts.Add(&actions[0], 0)
	for i := range actions[1:] {
		acts.Then(&actions[i+1], int64(i+1))
	}
	pool := NewWorkerPool(WorkerPoolInputs{
		Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 10, Steps: book,
	})
	results := runPoolWithDrain(t, t.Context(), pool, acts)

	require.Len(t, results, len(actions), "each step is told of once")
	for i := range results {
		assert.Equal(t, results[i].Path != "fail.txt", results[i].Success, results[i].Path)
		assert.Equal(t, actions[results[i].ActionID].Path, results[i].Path)
	}
	assert.FileExists(t, filepath.Join(syncRoot, "New", "file.txt"))
	assert.Equal(t, "renamed-id", parentID, "the upload goes into the folder the step names")
	assert.ElementsMatch(t, []string{"New", "New/file.txt", "Renamed/doc.txt"}, keysOf(log.recorded))
	assert.Equal(t, int64(len("file-content")), log.recorded["New/file.txt"].Facts.Size)
	assert.Equal(t, "uploaded", log.recorded["Renamed/doc.txt"].Facts.ID)
	assert.Nil(t, works[3].Result, "the step that failed left nothing")
	assert.Subset(t, log.noted, []string{"file.txt", "doc.txt"}, "a step that makes a file is written down first")
}

func keysOf(results map[string]*syncdecide.Result) (paths []string) {
	for path := range results {
		paths = append(paths, path)
	}

	return paths
}

// Validates: R-2.8.3
//
// A shutdown that comes between the change on OneDrive and its record does
// not drop the record: the change has happened.
//
//stress:repeat
func TestWorkerPool_RecordsAStepThatEndedAsTheRunWasCanceled(t *testing.T) {
	t.Parallel()

	cfg, _ := newWorkerTestSetup(t)
	runCtx, cancelRun := context.WithCancel(t.Context())
	defer cancelRun()
	cfg.items = &syncfixture.WorkerMockItemClient{
		CreateFolderFn: func(_ context.Context, _ driveid.ID, _, name string) (*graph.Item, error) {
			cancelRun()

			return &graph.Item{ID: "created-" + name, Name: name, ParentID: "root-id"}, nil
		},
	}
	log := &stepLog{recorded: map[string]*syncdecide.Result{}}
	book := NewStepBook(log)
	action := syncdomain.Action{
		Type: syncdomain.ActionFolderCreate, Path: "Projects", DriveID: driveid.New(syncfixture.TestDriveID),
		CreateSide: syncdomain.CreateRemote,
	}
	book.Put(1, makeStep(&action, syncdecide.OneDrive, nil))
	pool := NewWorkerPool(WorkerPoolInputs{
		Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Steps: book,
	})
	pool.ExecuteActionForTest(runCtx, &syncdomain.TrackedAction{ID: 1, Action: action})

	require.Error(t, runCtx.Err(), "the run is canceled before the record")
	require.Contains(t, log.recorded, "Projects")
	assert.Equal(t, "created-Projects", log.recorded["Projects"].Facts.ID)
}

// Validates: R-2.12.9
//
// A move that was cut left the file a second name, which only the note of that
// move tells from a file of the user's. A step writes its own note over it once
// the name is gone.
func TestWorkerPool_TakesASecondNameAwayBeforeItsOwnNote(t *testing.T) {
	t.Parallel()

	for _, kind := range []syncdecide.StepKind{syncdecide.SetAside, syncdecide.Move, syncdecide.Delete} {
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()

			cfg, syncRoot := newWorkerTestSetup(t)
			const content = "content\n"
			here, second := filepath.Join(syncRoot, "a.txt"), filepath.Join(syncRoot, "left.txt")
			require.NoError(t, os.WriteFile(here, []byte(content), 0o600))
			require.NoError(t, os.Link(here, second))
			info, err := os.Stat(here)
			require.NoError(t, err)
			action := syncdomain.Action{Type: syncdomain.ActionLocalMove, OldPath: "a.txt", Path: "b.txt"}
			if kind == syncdecide.Delete {
				action = syncdomain.Action{Type: syncdomain.ActionLocalDelete, Path: "a.txt"}
			}
			identity := syncfixture.EntryIdentity(t, here)
			action.Local = &syncdomain.LocalState{
				ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.TestQuickXor(content), Size: info.Size(), Mtime: info.ModTime().UnixNano(),
				LocalDevice: identity.Device, LocalInode: identity.Inode, LocalBirthTime: identity.BirthTime, LocalHasIdentity: true,
			}
			work := makeStep(&action, syncdecide.Here, nil)
			work.Step.Kind, work.SecondName = kind, "left.txt"
			work.Step.Before = syncdecide.Held{
				Presence: syncdecide.Has, Place: syncdecide.Place{Name: "a.txt"},
				Begun: &syncdecide.Begun{Kind: syncdecide.Move, To: syncdecide.Place{Name: "left.txt"}},
			}
			log := &stepLog{recorded: map[string]*syncdecide.Result{}}
			log.onNote = func() { assert.NoFileExists(t, second) }
			book := NewStepBook(log)
			book.Put(1, work)
			pool := NewWorkerPool(WorkerPoolInputs{
				Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Steps: book,
			})
			pool.ExecuteActionForTest(t.Context(), &syncdomain.TrackedAction{ID: 1, Action: action})
			assert.NotEmpty(t, log.noted)
			assert.NotNil(t, work.Result)
			assert.NoFileExists(t, second)
			assert.NoFileExists(t, here)
		})
	}
}

// The eTag a move on OneDrive gave a file is recorded only when it covers
// nothing but the move. Without a hash an eTag is all that tells of an edit
// made there, and one recorded as the move's would never be downloaded, and
// be written over by the next upload.
//
// Validates: R-2.17.1, R-2.17.3
func TestStepResult_AnETagThatMayCoverAnEditIsNotRecordedAsTheMoves(t *testing.T) {
	t.Parallel()

	driveID := driveid.New(syncfixture.TestDriveID)
	for _, tt := range []struct {
		name         string
		live         graph.Item // its eTag and hash
		planned      syncdecide.Facts
		alreadyMoved bool
		want         string
	}{
		{name: "held to the eTag planned", live: graph.Item{ETag: "e1"}, planned: syncdecide.Facts{ETag: "e1"}, want: "e2"},
		{name: "no eTag to hold the move to", live: graph.Item{}, planned: syncdecide.Facts{ETag: "e1"}, want: "e1"},
		{
			name: "already moved", live: graph.Item{ETag: "e2", QuickXorHash: "h"},
			planned: syncdecide.Facts{ETag: "e1", Hash: "h"}, alreadyMoved: true, want: "e2",
		},
		{
			name: "already moved, its hash unknown", live: graph.Item{ETag: "e2"},
			planned: syncdecide.Facts{ETag: "e1"}, alreadyMoved: true, want: "e1",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			live := tt.live
			live.ID, live.DriveID, live.Name, live.ParentPathKnown = "moved-id", driveID, "old.txt", true
			if tt.alreadyMoved {
				live.Name = "new.txt"
			}
			cfg, _ := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{
				GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) { return &live, nil },
				MoveItemIfMatchFn: func(context.Context, driveid.ID, string, string, string, string) (*graph.Item, error) {
					assert.False(t, tt.alreadyMoved, "an item already moved is not moved again")

					return &graph.Item{ID: "moved-id", ETag: "e2"}, nil
				},
			}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			work := stepOf(&syncdomain.Action{
				Type: syncdomain.ActionRemoteMove, Path: "new.txt", OldPath: "old.txt", ItemID: "moved-id", DriveID: driveID,
				RemotePath: "old.txt",
				Remote: &syncdomain.RemoteState{
					DriveID: driveID, ItemID: "moved-id", ItemType: syncdomain.ItemTypeFile, ETag: tt.planned.ETag, Hash: tt.planned.Hash,
				},
			})
			work.Step.Before.Facts = tt.planned

			o := NewExecution(cfg, syncfixture.EmptySyncedState()).ExecuteMove(t.Context(), &work.Action)

			syncfixture.RequireOutcomeSuccess(t, &o)
			assert.Equal(t, tt.want, work.resultOf(&o, 1).Facts.ETag)
		})
	}
}

// A move here changes where the file is and, on some systems, its change
// time. The rest of what is known of it stays, or the next scan would see
// another file and upload it again.
//
// Validates: R-2.8.10, R-2.17.3
func TestStepResult_AMoveHereKeepsWhatIsKnownOfTheFile(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg, syncfixture.EmptySyncedState())
	syncfixture.WriteExecTestFile(t, syncRoot, "report.txt", "hi")
	identity, err := e.syncTree.IdentityNoFollow("report.txt")
	require.NoError(t, err)
	known := syncdecide.Facts{Hash: "h", Size: 2, ModTime: 5, ChangeTime: 6, Identity: identity, HasIdentity: true}
	for _, tt := range []struct {
		name        string
		another     bool
		oldP, newP  string
		wantChanged bool
	}{
		{name: "the file", oldP: "report.txt", newP: "moved.txt", wantChanged: true},
		{name: "another took its name", another: true, oldP: "moved.txt", newP: "again.txt"},
	} {
		facts := known
		planned := &syncdomain.LocalState{
			ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.HashContentQuickXor(t, "hi"), Size: 2,
			LocalDevice: identity.Device, LocalInode: identity.Inode, LocalBirthTime: identity.BirthTime, LocalHasIdentity: true,
		}
		if tt.another {
			planned.LocalInode++
		}
		work := stepOf(&syncdomain.Action{
			Type: syncdomain.ActionLocalMove, Path: tt.newP, OldPath: tt.oldP, Local: planned,
		})
		work.Step.Before = syncdecide.Held{Facts: facts, Version: 3}

		o := e.ExecuteMove(t.Context(), &work.Action)

		syncfixture.RequireOutcomeSuccess(t, &o)
		result := work.resultOf(&o, 1)
		assert.Equal(t, syncdecide.Version(3), result.Version, tt.name)
		info, statErr := os.Stat(filepath.Join(syncRoot, tt.newP))
		require.NoError(t, statErr)
		if tt.wantChanged && syncdomain.FileChangeTime(info) != 0 {
			facts.ChangeTime = syncdomain.FileChangeTime(info)
		}
		assert.Equal(t, facts, result.Facts, tt.name)
	}
}

// Validates: R-5.6.15
//
// An empty file this client made stays its own however the next attempts end:
// the note that names it goes only with the file. Without it the file read as
// someone else's, and stayed on OneDrive, empty, beside the user's
// (TestModel_WatchModeConverges/seed=2, one run in about fifty). A note that names no file goes when another file turns out
// to hold the name.
//
//stress:repeat
func TestWorkerPool_AMadeFileStaysNotedUntilItsContentIsThere(t *testing.T) {
	t.Parallel()

	refused := &graph.GraphError{StatusCode: http.StatusBadGateway, Err: graph.ErrServerError}
	for _, tt := range []struct {
		name            string
		noted           string // the item the note of the earlier try names
		readErr, putErr error
		want            *syncdecide.Facts
	}{
		{name: "it cannot be read", noted: "made", readErr: refused, want: &syncdecide.Facts{ID: "made"}},
		{name: "its content is refused", noted: "made", putErr: refused, want: &syncdecide.Facts{ID: "made"}},
		{name: "it is gone", noted: "made", readErr: &graph.GraphError{StatusCode: http.StatusNotFound, Err: graph.ErrNotFound}},
		{name: "another file holds the name", noted: ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			driveID := driveid.New(syncfixture.TestDriveID)
			cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{
				GetItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
					return &graph.Item{ID: "made", DriveID: driveID, Name: "a.txt", ETag: "e1"}, tt.readErr
				},
				GetChildByNameFn: func(context.Context, driveid.ID, string, string) (*graph.Item, error) {
					return &graph.Item{ID: "other", DriveID: driveID, Name: "a.txt", ETag: "e2", Size: 9}, nil
				},
			}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{
				UploadFn: func(context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc) (*graph.Item, error) {
					return nil, &graph.GraphError{StatusCode: http.StatusConflict, Err: graph.ErrConflict}
				},
				UploadToItemFn: func(context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc) (*graph.Item, error) {
					return nil, tt.putErr
				},
			})
			require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "a.txt"), []byte("content"), 0o600))
			action := syncdomain.Action{Type: syncdomain.ActionUpload, Path: "a.txt", DriveID: driveID}
			work := stepOf(&action)
			work.Step.Before.Begun = &syncdecide.Begun{
				Kind: syncdecide.Make, To: work.Step.To, Version: 1, Facts: syncdecide.Facts{ID: tt.noted}, At: time.Now().UnixNano(),
			}
			log := &stepLog{recorded: map[string]*syncdecide.Result{}}
			book := NewStepBook(log)
			book.Put(1, work)
			pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Steps: book})

			pool.ExecuteActionForTest(t.Context(), &syncdomain.TrackedAction{ID: 1, Action: action})

			assert.Empty(t, log.recorded, "the upload failed")
			assert.Equal(t, tt.want, log.kept)
		})
	}
}
