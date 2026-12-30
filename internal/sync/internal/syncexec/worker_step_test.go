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
	"syscall"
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
	onRecord func()
	// noteErr and recordErr are what the store answers, when set.
	noteErr, recordErr error
}

func (l *stepLog) NoteStep(ctx context.Context, step *syncdecide.Step, note *syncdecide.Begun) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kept = nil; note == nil {
		return refusedBy(ctx)
	}
	l.kept = &note.Facts
	l.noted = append(l.noted, step.To.Name)
	if l.onNote != nil {
		l.onNote()
	}

	return errors.Join(l.noteErr, refusedBy(ctx))
}

func (l *stepLog) RecordStep(ctx context.Context, work *StepWork) error {
	if err := errors.Join(l.recordErr, refusedBy(ctx)); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recorded[work.Path] = work.Result
	if l.onRecord != nil {
		l.onRecord()
	}

	return nil
}

func refusedBy(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("write to the store: %w", err)
	}

	return nil
}

// anyRecords is a store that takes every record.
func anyRecords() *stepLog { return &stepLog{recorded: map[string]*syncdecide.Result{}} }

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
			return &graph.Item{ID: itemID, IsFolder: itemID == "renamed-id"}, nil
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

	remote := &ThereForTest{ItemID: "folder-id", ItemType: syncdomain.ItemTypeFolder}
	actions := []StepForTest{
		{
			Does: LocalFolderForTest, Path: "New", DriveID: driveID, ItemID: "folder-id",
			Remote: remote,
		},
		{Does: DownloadForTest, Path: "New/file.txt", DriveID: driveID, ItemID: "file-id"},
		{
			// OneDrive still has the old name of the folder the upload goes into.
			Does: UploadForTest, Path: "Renamed/doc.txt", DriveID: driveID,
			RemotePath: "Old/doc.txt", Folders: map[string]string{"Old": "renamed-id"},
		},
		{Does: DownloadForTest, Path: "fail.txt", DriveID: driveID, ItemID: failing},
	}
	log := &stepLog{recorded: map[string]*syncdecide.Result{}}
	acts := newTestActions()
	acts.Add(&actions[0], 0)
	for i := range actions[1:] {
		acts.Then(&actions[i+1], int64(i+1))
	}
	pool := NewWorkerPool(WorkerPoolInputs{
		Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 10, Records: log,
	})
	results := runPoolWithDrain(t, t.Context(), pool, acts)

	require.Len(t, results, len(actions), "each step is told of once")
	for i := range results {
		assert.Equal(t, results[i].Path != "fail.txt", results[i].Success, results[i].Path)
		assert.Equal(t, results[i].Success, results[i].Result != nil, "only a step that succeeded left something: %s", results[i].Path)
		assert.Equal(t, actions[results[i].ID].Path, results[i].Path)
	}
	assert.FileExists(t, filepath.Join(syncRoot, "New", "file.txt"))
	assert.Equal(t, "renamed-id", parentID, "the upload goes into the folder the step names")
	assert.ElementsMatch(t, []string{"New", "New/file.txt", "Renamed/doc.txt"}, keysOf(log.recorded))
	assert.Equal(t, int64(len("file-content")), log.recorded["New/file.txt"].Facts.Size)
	assert.Equal(t, "uploaded", log.recorded["Renamed/doc.txt"].Facts.ID)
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
	action := StepForTest{
		Does:    RemoteFolderForTest,
		Path:    "Projects",
		DriveID: driveid.New(syncfixture.TestDriveID),
	}
	work := action.Work()
	pool := NewWorkerPool(WorkerPoolInputs{
		Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Records: log,
	})
	pool.ExecuteStepForTest(runCtx, work)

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
			action := StepForTest{Does: LocalMoveForTest, OldPath: "a.txt", Path: "b.txt"}
			if kind == syncdecide.Delete {
				action = StepForTest{Does: LocalDeleteForTest, Path: "a.txt"}
			}
			identity := syncfixture.EntryIdentity(t, here)
			action.Local = &HereForTest{
				ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.TestQuickXor(content), Size: info.Size(), Mtime: info.ModTime().UnixNano(),
				LocalDevice: identity.Device, LocalInode: identity.Inode, LocalBirthTime: identity.BirthTime, LocalHasIdentity: true,
			}
			work := action.Work()
			work.Step.Kind, work.SecondName = kind, "left.txt"
			work.Step.Before.Place = syncdecide.Place{Name: "a.txt"}
			work.Step.Before.Begun = &syncdecide.Begun{Kind: syncdecide.Move, To: syncdecide.Place{Name: "left.txt"}}
			log := &stepLog{recorded: map[string]*syncdecide.Result{}}
			log.onNote = func() { assert.NoFileExists(t, second) }
			pool := NewWorkerPool(WorkerPoolInputs{
				Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Records: log,
			})
			pool.ExecuteStepForTest(t.Context(), work)
			assert.NotEmpty(t, log.noted)
			assert.NotNil(t, work.Result)
			assert.NoFileExists(t, second)
			assert.NoFileExists(t, here)
		})
	}
}

// Validates: R-6.5.2
//
// What a step changed here is on the disk before the step is recorded as done. A
// power loss that undid the change and kept the record would leave the old name as
// one the user gave, or a folder just made as one the user deleted.
func TestWorkerPool_AChangeHereIsOnTheDiskBeforeItIsRecorded(t *testing.T) {
	t.Parallel()

	const content = "content\n"
	file := func(at string) *HereForTest {
		return &HereForTest{At: at, ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.TestQuickXor(content), Size: int64(len(content))}
	}
	folder := func(at string) *HereForTest { return &HereForTest{At: at, ItemType: syncdomain.ItemTypeFolder} }
	for _, c := range []struct {
		name    string
		action  StepForTest
		folders []string
	}{
		{"make a folder", StepForTest{Does: LocalFolderForTest, Path: "to/new"}, []string{"to"}},
		{"download a file", StepForTest{Does: DownloadForTest, Path: "to/c.txt", ItemID: "c"}, []string{"to"}},
		{"move a file", StepForTest{Does: LocalMoveForTest, OldPath: "from/a.txt", Path: "to/b.txt", Local: file("from/a.txt")}, []string{"from", "to"}},
		{"move a folder", StepForTest{Does: LocalMoveForTest, OldPath: "from/d", Path: "d", Local: folder("from/d")}, []string{"from", "."}},
		{"rename a file", StepForTest{Does: LocalMoveForTest, OldPath: "from/a.txt", Path: "from/b.txt", Local: file("from/a.txt")}, []string{"from"}},
		{"delete a file", StepForTest{Does: LocalDeleteForTest, Path: "from/a.txt", Local: file("")}, []string{"from"}},
		{"delete a folder", StepForTest{Does: LocalDeleteForTest, Path: "from/d", Local: folder("")}, []string{"from"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()

			cfg, syncRoot := newWorkerTestSetup(t)
			var synced []string
			cfg.syncTree = cfg.syncTree.WithDirSyncForTest(func(dir string) error {
				rel, err := filepath.Rel(syncRoot, dir)
				synced = append(synced, rel)

				return err //nolint:wrapcheck // the test's own
			})
			require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "from", "d"), 0o700))
			require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "to"), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "from", "a.txt"), []byte(content), 0o600))
			log := &stepLog{recorded: map[string]*syncdecide.Result{}}
			log.onRecord = func() { assert.ElementsMatch(t, c.folders, synced) }
			work := c.action.Work()
			pool := NewWorkerPool(WorkerPoolInputs{
				Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Records: log,
			})
			pool.ExecuteStepForTest(t.Context(), work)
			assert.Len(t, log.recorded, 1, "the step is recorded")
		})
	}
}

// Validates: R-6.5.2
//
// A change that may not be on the disk is not recorded as done: the step's note
// stands, and the next look finds what it left. A filesystem that cannot flush a
// folder at all does not hold sync up.
func TestWorkerPool_AChangeHereThatCannotBeFlushedIsNotRecorded(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		answer   error
		recorded bool
	}{{syscall.EIO, false}, {syscall.EINVAL, true}} {
		t.Run(c.answer.Error(), func(t *testing.T) {
			t.Parallel()

			cfg, syncRoot := newWorkerTestSetup(t)
			cfg.syncTree = cfg.syncTree.WithDirSyncForTest(func(string) error { return c.answer })
			log := &stepLog{recorded: map[string]*syncdecide.Result{}}
			require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "a.txt"), nil, 0o600))
			work := (&StepForTest{
				Does: LocalMoveForTest, OldPath: "a.txt", Path: "b.txt",
				Local: &HereForTest{At: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: syncfixture.TestQuickXor("")},
			}).Work()
			pool := NewWorkerPool(WorkerPoolInputs{
				Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Records: log,
			})
			pool.ExecuteStepForTest(t.Context(), work)
			assert.FileExists(t, filepath.Join(syncRoot, "b.txt"))
			assert.Equal(t, c.recorded, len(log.recorded) == 1)
			result := <-pool.completions
			assert.Equal(t, c.recorded, result.Success)
			if !c.recorded {
				require.ErrorIs(t, result.Err, c.answer)
				assert.NotNil(t, log.kept, "the note by which the next look knows the move")
			}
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
			work := (&StepForTest{
				Does:    RemoteMoveForTest,
				Path:    "new.txt",
				OldPath: "old.txt",
				ItemID:  "moved-id",
				DriveID: driveID,
				Remote: &ThereForTest{
					ItemID: "moved-id", ItemType: syncdomain.ItemTypeFile, ETag: tt.planned.ETag, Hash: tt.planned.Hash,
				},
			}).Work()
			work.Step.Before.Facts = tt.planned

			o := NewExecution(cfg).ExecuteMove(t.Context(), work)

			require.NoError(t, o.Err)
			assert.Equal(t, tt.want, work.result(&o.Facts, 1).Facts.ETag)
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
	e := NewExecution(cfg)
	syncfixture.WriteExecTestFile(t, syncRoot, "report.txt", "hi")
	identity, err := e.syncTree.IdentityNoFollow("report.txt")
	require.NoError(t, err)
	known := syncdecide.Facts{Hash: syncfixture.HashContentQuickXor(t, "hi"), Size: 2, ModTime: 5, Identity: identity, HasIdentity: true}
	for _, tt := range []struct {
		name        string
		another     bool
		edited      bool
		oldP, newP  string
		wantChanged bool
	}{
		{name: "the file", oldP: "report.txt", newP: "moved.txt", wantChanged: true},
		{name: "another took its name", another: true, oldP: "moved.txt", newP: "again.txt"},
		{name: "it was edited since the look", edited: true, oldP: "again.txt", newP: "last.txt"},
	} {
		facts := known
		looked, lookErr := os.Stat(filepath.Join(syncRoot, tt.oldP))
		require.NoError(t, lookErr)
		facts.ChangeTime = syncdomain.FileChangeTime(looked)
		if tt.another {
			facts.Identity.Inode++
		}
		if tt.edited {
			facts.ChangeTime--
		}
		work := (&StepForTest{Does: LocalMoveForTest, Path: tt.newP, OldPath: tt.oldP}).Work()
		work.Step.Before = syncdecide.Held{Facts: facts, Version: 3}

		o := e.ExecuteMove(t.Context(), work)

		require.NoError(t, o.Err)
		result := work.result(&o.Facts, 1)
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
			action := StepForTest{Does: UploadForTest, Path: "a.txt", DriveID: driveID}
			work := action.Work()
			work.Step.Before.Begun = &syncdecide.Begun{
				Kind: syncdecide.Make, To: work.Step.To, Version: 1, Facts: syncdecide.Facts{ID: tt.noted}, At: time.Now().UnixNano(),
			}
			log := &stepLog{recorded: map[string]*syncdecide.Result{}}
			pool := NewWorkerPool(WorkerPoolInputs{Config: cfg, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Records: log})

			pool.ExecuteStepForTest(t.Context(), work)

			assert.Empty(t, log.recorded, "the upload failed")
			assert.Equal(t, tt.want, log.kept)
		})
	}
}

// Validates: R-2.12.9
//
// A move that was cut left a file under a second name, a temporary one, and since the
// look the user has moved one of the two away. The next step of the file ends before it
// writes its own note over the one that knows the temporary name: without that note the
// file there would be taken for a new one of the user's.
func TestWorkerPool_AStepKeepsTheNoteOfASecondNameItCannotTakeAway(t *testing.T) {
	t.Parallel()

	const temporary = ".swap-1-doc.txt"
	for _, tt := range []struct {
		name    string
		changed func(t *testing.T, path, second string)
	}{
		{"the first name is gone", func(t *testing.T, path, _ string) {
			t.Helper()
			require.NoError(t, os.Remove(path))
		}},
		{"another file has the first name", func(t *testing.T, path, _ string) {
			t.Helper()
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.WriteFile(path, []byte("another"), 0o600))
		}},
		{"the temporary name is elsewhere", func(t *testing.T, _, second string) {
			t.Helper()
			require.NoError(t, os.Rename(second, second+".moved"))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			cfg, syncRoot := newWorkerTestSetup(t)
			path, second := filepath.Join(syncRoot, "doc.txt"), filepath.Join(syncRoot, temporary)
			require.NoError(t, os.WriteFile(path, []byte("synced"), 0o600))
			require.NoError(t, os.Link(path, second))
			tt.changed(t, path, second)
			log := &stepLog{recorded: map[string]*syncdecide.Result{}}
			action := StepForTest{
				Does: DownloadForTest, Path: "doc.txt", DriveID: driveid.New(syncfixture.TestDriveID), ItemID: "file-id",
			}
			work := action.Work()
			work.SecondName = temporary
			acts := newTestActions()
			acts.dispatchCh <- work
			pool := NewWorkerPool(WorkerPoolInputs{
				Config: cfg, Dispatch: acts.dispatchCh, Logger: synctest.TestLogger(t), CompletionBuffer: 1, Records: log,
			})
			results := runPoolWithDrain(t, t.Context(), pool, acts)

			require.Len(t, results, 1)
			require.ErrorIs(t, results[0].Err, syncdomain.ErrActionPreconditionChanged)
			assert.Empty(t, log.noted, "the note that knows the temporary name stands")
		})
	}
}

// Validates: R-2.10.11, R-6.8.4, R-6.8.12, R-6.8.13
func TestStepWork_ThrottleTargetIsItsDrive(t *testing.T) {
	t.Parallel()

	driveID := driveid.New("0000000000000001")
	assert.Equal(t, syncdomain.SKThrottleDrive(driveID).Param, (&StepWork{DriveID: driveID}).ThrottleTarget())
	assert.Empty(t, (&StepWork{}).ThrottleTarget())
}

// A folder is made on one side, and a write refused on the other is nothing to
// it. A move is held up by either end.
//
// Validates: R-2.10.9, R-2.14.1
func TestStepWork_AScopeBlocksTheStepsOfItsSide(t *testing.T) {
	t.Parallel()

	readOnlyThere, readOnlyHere := syncdomain.SKPermRemoteWrite("Team"), syncdomain.SKPermLocalWrite("Team")
	there := &StepWork{Step: RemoteFolderForTest(1), Path: "Team/new"}
	here := &StepWork{Step: LocalFolderForTest(1), Path: "Team/new"}
	assert.True(t, there.BlockedBy(readOnlyThere))
	assert.False(t, there.BlockedBy(readOnlyHere))
	assert.True(t, here.BlockedBy(readOnlyHere))
	assert.False(t, here.BlockedBy(readOnlyThere))

	for _, move := range []*StepWork{
		{Step: RemoteMoveForTest(1), OldPath: "Team/a", Path: "a"},
		{Step: RemoteMoveForTest(1), OldPath: "a", Path: "Team/a"},
	} {
		assert.True(t, move.BlockedBy(readOnlyThere))
	}
}
