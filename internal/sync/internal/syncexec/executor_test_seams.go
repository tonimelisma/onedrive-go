package syncexec

import (
	"cmp"
	"context"
	"io"
	"path"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The executor's test seams: what the engine's tests reach in an executor,
// its configuration, its worker pool and its scope state. A ...ForTest
// function is used only by tests and the sync test-helper packages.

// Hooks are the test seams of the executor and of the worker pools built on
// its configuration, passed in when the configuration is built. The zero
// value is production behavior, and production code passes a Hooks value
// through without setting a field (R-6.10.29).
type Hooks struct {
	// CrashAt is called at each crash point (crash_points.go): an error
	// stops the operation there as a crash would.
	CrashAt func(point string) error
	// HashFile replaces the QuickXorHash of a file by path.
	HashFile func(ctx context.Context, filePath string) (string, error)
	// HashReader replaces the QuickXorHash of an open descriptor, which
	// destructive actions verify the exact inode they then remove or
	// replace through.
	HashReader func(ctx context.Context, r io.Reader) (string, error)
	// StoreAccessTimeout, when positive, shortens the bound of every store
	// access the executor runs detached from its action's context.
	StoreAccessTimeout time.Duration
	// OutcomeCommitTimeout, when positive, shortens the bound of a worker's
	// detached commit of a completed action's outcome.
	OutcomeCommitTimeout time.Duration
}

// hashFile hashes the file at filePath. It stops when ctx ends.
func (cfg *ExecutorConfig) hashFile(ctx context.Context, filePath string) (string, error) {
	hash := cfg.hooks.HashFile
	if hash == nil {
		hash = driveops.ComputeQuickXorHashContext
	}

	return hash(ctx, filePath)
}

// hashOpenFile hashes an open descriptor. It stops when ctx ends.
func (cfg *ExecutorConfig) hashOpenFile(ctx context.Context, r io.Reader) (string, error) {
	hash := cfg.hooks.HashReader
	if hash == nil {
		hash = driveops.ComputeQuickXorHashFromReaderContext
	}

	return hash(ctx, r)
}

// outcomeCommitBound is the bound of a worker's detached outcome commit:
// OutcomeCommitTimeout unless a test shortened it.
func (wp *WorkerPool) outcomeCommitBound() time.Duration {
	if wp.cfg.hooks.OutcomeCommitTimeout > 0 {
		return wp.cfg.hooks.OutcomeCommitTimeout
	}

	return syncdomain.OutcomeCommitTimeout
}

// NowForTest is the executor's clock reading.
func (cfg *ExecutorConfig) NowForTest() time.Time {
	return cfg.nowFunc()
}

// UploadNewFileForTest uploads localPath as a new item (uploadNewFile).
func (e *Executor) UploadNewFileForTest(
	ctx context.Context, work *StepWork, driveID driveid.ID, parentID, source, localPath string,
) (*driveops.UploadResult, error) {
	return e.uploadNewFile(ctx, work, driveID, parentID, source, localPath)
}

// FinishIntoPlaceholderForTest finishes a create into its placeholder
// (finishIntoPlaceholder).
func (e *Executor) FinishIntoPlaceholderForTest(
	ctx context.Context, work *StepWork, driveID driveid.ID, parentID, itemID, source, localPath string,
) (*driveops.UploadResult, bool, error) {
	return e.finishIntoPlaceholder(ctx, work, driveID, parentID, itemID, source, localPath)
}

// ExecuteStepForTest runs one step on the calling goroutine, as a worker
// does (safeExecuteAction).
func (wp *WorkerPool) ExecuteStepForTest(ctx context.Context, work *StepWork) {
	wp.safeExecuteAction(ctx, work)
}

// CompletionForTest is the one way a test builds a completion by hand: it
// fills in, on c, what the worker reads from the error when it builds a
// completion (NewCompletion), so a hand-built completion carries
// the server answer production would record, and returns c. The status is the
// one the test names, or else the one Err's Graph answer carries; the
// Retry-After is Err's unless the test names one. A test that does not care
// what the step was leaves it out.
func CompletionForTest(c *Completion) *Completion {
	if c.StepWork == nil {
		c.StepWork = &StepWork{}
	}
	status := c.HTTPStatus
	if status == 0 {
		status = ExtractHTTPStatus(c.Err)
	}
	retryAfter := c.RetryAfter
	recordServerAnswer(c, status)
	if retryAfter != 0 {
		c.RetryAfter = retryAfter
	}

	return c
}

// KeepRecordsForTest has the executors of cfg that no pool runs write their
// steps down in records.
func (cfg *ExecutorConfig) KeepRecordsForTest(records StepRecords) { cfg.records = records }

// NoRecordsForTest are step records that keep nothing and fail with the
// context they are given: the note itself is on the step (Step.Before.Begun).
type NoRecordsForTest struct{}

// NoteStep fails when ctx has ended.
func (NoRecordsForTest) NoteStep(ctx context.Context, _ *syncdecide.Step, _ *syncdecide.Begun) error {
	return ctx.Err() //nolint:wrapcheck // stands in for the store
}

// RecordStep fails when ctx has ended.
func (NoRecordsForTest) RecordStep(ctx context.Context, _ *StepWork) error {
	return ctx.Err() //nolint:wrapcheck // stands in for the store
}

// StepMakerForTest makes a step as a decision hands it out, of the item with
// that number; id is OneDrive's ID of the item, when it has one.
type StepMakerForTest func(item int64, id ...string) syncdecide.Step

func stepForTest(side syncdecide.Side, kind syncdecide.StepKind, of syncdomain.ItemType, item int64, id []string) syncdecide.Step {
	step := syncdecide.Step{Item: syncdecide.Key(item), Version: 1, Side: side, Kind: kind, Type: of}
	there := &step.Source
	if side == syncdecide.OneDrive {
		there = &step.Before
	}
	there.Facts.ID = strings.Join(id, "")

	return step
}

// UploadForTest makes the file on OneDrive, or writes the one with the ID.
func UploadForTest(item int64, id ...string) syncdecide.Step {
	step := stepForTest(syncdecide.OneDrive, syncdecide.Make, syncdomain.ItemTypeFile, item, id)
	if step.Before.Facts.ID != "" {
		step.Kind = syncdecide.Write
	}

	return step
}

// DownloadForTest makes the file here.
func DownloadForTest(item int64, id ...string) syncdecide.Step {
	return stepForTest(syncdecide.Here, syncdecide.Make, syncdomain.ItemTypeFile, item, id)
}

// LocalFolderForTest makes the folder here.
func LocalFolderForTest(item int64, id ...string) syncdecide.Step {
	return stepForTest(syncdecide.Here, syncdecide.Make, syncdomain.ItemTypeFolder, item, id)
}

// RemoteFolderForTest makes the folder on OneDrive.
func RemoteFolderForTest(item int64, id ...string) syncdecide.Step {
	return stepForTest(syncdecide.OneDrive, syncdecide.Make, syncdomain.ItemTypeFolder, item, id)
}

// LocalMoveForTest moves the file here.
func LocalMoveForTest(item int64, id ...string) syncdecide.Step {
	step := ConflictCopyForTest(item, id...)
	step.Source.Presence = syncdecide.Has

	return step
}

// RemoteMoveForTest moves the file on OneDrive.
func RemoteMoveForTest(item int64, id ...string) syncdecide.Step {
	return stepForTest(syncdecide.OneDrive, syncdecide.Move, syncdomain.ItemTypeFile, item, id)
}

// ConflictCopyForTest moves the file here, which OneDrive has no more, to the
// name of a conflict copy.
func ConflictCopyForTest(item int64, id ...string) syncdecide.Step {
	return stepForTest(syncdecide.Here, syncdecide.Move, syncdomain.ItemTypeFile, item, id)
}

// LocalDeleteForTest deletes the file here.
func LocalDeleteForTest(item int64, id ...string) syncdecide.Step {
	return stepForTest(syncdecide.Here, syncdecide.Delete, syncdomain.ItemTypeFile, item, id)
}

// RemoteDeleteForTest deletes the file on OneDrive.
func RemoteDeleteForTest(item int64, id ...string) syncdecide.Step {
	return stepForTest(syncdecide.OneDrive, syncdecide.Delete, syncdomain.ItemTypeFile, item, id)
}

// StepForTest is a step as a test writes it down: what it does, what the
// look saw of the item here (Local) and on OneDrive (Remote), what else it saw
// at Path here or above it (ReplacedBy), and OneDrive's IDs of the folders by path.
type StepForTest struct {
	Does       StepMakerForTest
	DriveID    driveid.ID
	ItemID     string
	Item       int64
	Path       string
	OldPath    string
	RemotePath string // where OneDrive will have it, empty when that is Path
	Local      *HereForTest
	Remote     *ThereForTest
	ReplacedBy *HereForTest
	Folders    map[string]string
	Begun      *syncdecide.Begun // the note of an earlier try
}

// NotedCreateForTest is the note of a try at a create whose answer never came.
func NotedCreateForTest(at time.Time) *syncdecide.Begun {
	return &syncdecide.Begun{Kind: syncdecide.Make, At: syncdomain.StoredTimeNano(at)}
}

// HereForTest is what a look saw of an item here.
type HereForTest struct {
	At               string // where it stands, empty when that is Path
	ItemType         syncdomain.ItemType
	Size             int64
	Hash             string
	Mtime            int64
	LocalCtime       int64 // inode change time (files only); zero means unknown
	LocalDevice      uint64
	LocalInode       uint64
	LocalBirthTime   int64 // entry birth time (Unix nanoseconds); zero means unknown
	LocalHasIdentity bool
}

// ThereForTest is what a look saw of an item on OneDrive.
type ThereForTest struct {
	ItemID    string
	DriveID   driveid.ID
	ItemType  syncdomain.ItemType
	Size      int64
	SizeKnown bool // Size is what OneDrive reported, zero included
	Hash      string
	Mtime     int64
	ETag      string
}

// Work is the step the engine would hand to a worker.
func (a *StepForTest) Work() *StepWork {
	work := &StepWork{Step: a.Does(a.Item, a.ItemID), DriveID: a.DriveID, Path: a.Path, OldPath: a.OldPath}
	step, here, there := &work.Step, work.here(), work.there()
	here.Facts = localFactsForTest(a.Local)
	if a.Local != nil {
		step.Type, here.Presence = a.Local.ItemType, syncdecide.Has
	}
	there.Facts.SizeUnknown = true
	if r := a.Remote; r != nil {
		step.Type, there.Presence = r.ItemType, syncdecide.Has
		there.Facts = syncdecide.Facts{
			ID: cmp.Or(a.ItemID, r.ItemID), ETag: r.ETag, Hash: r.Hash, Size: r.Size, SizeUnknown: !r.SizeKnown, ModTime: r.Mtime,
		}
	}
	if step.MovesContent() && step.Side == syncdecide.Here && a.Local != nil {
		step.Kind = syncdecide.Write
	}
	at := cmp.Or(a.RemotePath, a.Path)
	if step.Side == syncdecide.OneDrive && a.OldPath != "" {
		at = a.OldPath
	}
	there.Place.Name, step.To.Name = path.Base(at), path.Base(cmp.Or(a.RemotePath, a.Path))
	step.Before.Begun = a.Begun
	work.earlier = work.begunMake()
	work.In, work.Into = a.folder(at), a.folder(cmp.Or(a.RemotePath, a.Path))
	if a.ReplacedBy != nil {
		work.StandsHere = &Standing{
			Path: cmp.Or(a.ReplacedBy.At, a.Path), Type: a.ReplacedBy.ItemType, Facts: localFactsForTest(a.ReplacedBy),
		}
	}

	return work
}

func (a *StepForTest) folder(of string) string {
	if dir := path.Dir(of); dir != "." {
		return a.Folders[dir]
	}

	return cmp.Or(a.Folders[""], GraphRootID)
}

func localFactsForTest(l *HereForTest) syncdecide.Facts {
	if l == nil {
		return syncdecide.Facts{}
	}

	return syncdecide.Facts{
		Hash: l.Hash, Size: l.Size, ModTime: l.Mtime, ChangeTime: l.LocalCtime,
		Identity:    synctree.FileIdentity{Device: l.LocalDevice, Inode: l.LocalInode, BirthTime: l.LocalBirthTime},
		HasIdentity: l.LocalHasIdentity,
	}
}
