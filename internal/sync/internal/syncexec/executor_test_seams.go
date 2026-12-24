package syncexec

import (
	"cmp"
	"context"
	"io"
	"path"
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

// PathConvergenceForTest is the path convergence the executor checks
// remote paths with.
func (cfg *ExecutorConfig) PathConvergenceForTest() driveops.PathConvergence {
	return cfg.pathConvergence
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

// ExecuteActionForTest runs one action on the calling goroutine, as a worker
// does (safeExecuteAction).
func (wp *WorkerPool) ExecuteActionForTest(ctx context.Context, ta *syncdomain.TrackedAction) {
	wp.safeExecuteAction(ctx, ta)
}

// CompletionForTest is the one way a test builds a completion by hand: it
// fills in, on c, what the worker reads from the error when it builds a
// completion (CompletionFromTrackedAction), so a hand-built completion carries
// the server answer production would record, and returns c. The status is the
// one the test names, or else the one Err's Graph answer carries; the
// Retry-After is Err's unless the test names one.
func CompletionForTest(c *syncdomain.ActionCompletion) *syncdomain.ActionCompletion {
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

// KeepNotesForTest has the executors of cfg that run no step write to notes.
func (cfg *ExecutorConfig) KeepNotesForTest(notes Notes) { cfg.notes = notes }

// ActionForTest is a step as a test writes it down: the operation, what the
// look saw of the item here (Local) and on OneDrive (Remote), what else it saw
// at Path here (ReplacedBy), and OneDrive's IDs of the folders by path.
type ActionForTest struct {
	Type       syncdomain.ActionType
	DriveID    driveid.ID
	ItemID     string
	Item       int64
	Path       string
	OldPath    string
	RemotePath string // where OneDrive has it, empty when that is Path
	CreateSide syncdomain.FolderCreateSide
	Local      *syncdomain.LocalState
	Remote     *syncdomain.RemoteState
	ReplacedBy *syncdomain.LocalState
	Folders    map[string]string
}

// Work is the step the engine would hand to a worker.
func (a *ActionForTest) Work() *StepWork {
	here, there := syncdecide.Held{Facts: localFactsForTest(a.Local)}, syncdecide.Held{Facts: syncdecide.Facts{SizeUnknown: true}}
	itemType := syncdomain.ItemTypeFile
	if a.Local != nil {
		itemType, here.Presence = a.Local.ItemType, syncdecide.Has
	}
	if r := a.Remote; r != nil {
		itemType, there.Presence = r.ItemType, syncdecide.Has
		there.Facts = syncdecide.Facts{
			ID: r.ItemID, ETag: r.ETag, Hash: r.Hash, Size: r.Size, SizeUnknown: !r.SizeKnown, ModTime: r.Mtime,
		}
	}
	at := cmp.Or(a.RemotePath, a.Path)
	work := &StepWork{RemotePath: a.RemotePath}
	step := &work.Step
	step.Version, step.Side, step.Kind = 1, syncdecide.Here, syncdecide.Move
	switch a.Type {
	case syncdomain.ActionDownload:
		step.Kind = syncdecide.Write
		if a.Local == nil {
			step.Kind = syncdecide.Make
		}
	case syncdomain.ActionUpload:
		step.Side, step.Kind = syncdecide.OneDrive, syncdecide.Write
		if a.ItemID == "" {
			step.Kind = syncdecide.Make
		}
	case syncdomain.ActionFolderCreate:
		itemType, step.Kind = syncdomain.ItemTypeFolder, syncdecide.Make
		if a.CreateSide == syncdomain.CreateRemote {
			step.Side = syncdecide.OneDrive
		}
	case syncdomain.ActionRemoteMove:
		step.Side, at = syncdecide.OneDrive, cmp.Or(a.OldPath, at)
	case syncdomain.ActionRemoteDelete:
		step.Side, step.Kind = syncdecide.OneDrive, syncdecide.Delete
	case syncdomain.ActionLocalDelete:
		step.Kind = syncdecide.Delete
	case syncdomain.ActionLocalMove, syncdomain.ActionConflictCopy:
	}
	there.Place.Name, step.To.Name = path.Base(at), path.Base(cmp.Or(a.RemotePath, a.Path))
	step.Type, step.Before, step.Source = itemType, here, there
	if step.Side == syncdecide.OneDrive {
		step.Before, step.Source = there, here
	}
	work.In, work.Into = a.folder(at), a.folder(cmp.Or(a.RemotePath, a.Path))
	if a.ReplacedBy != nil {
		work.StandsHere = &Standing{Type: a.ReplacedBy.ItemType, Facts: localFactsForTest(a.ReplacedBy)}
	}
	work.Action = syncdomain.Action{
		Type: a.Type, Item: a.Item, ItemType: itemType, DriveID: a.DriveID, ItemID: a.ItemID,
		Path: a.Path, OldPath: a.OldPath, CreateSide: a.CreateSide,
	}

	return work
}

func (a *ActionForTest) folder(of string) string {
	if dir := path.Dir(of); dir != "." {
		return a.Folders[dir]
	}

	return cmp.Or(a.Folders[""], GraphRootID)
}

func localFactsForTest(l *syncdomain.LocalState) syncdecide.Facts {
	if l == nil {
		return syncdecide.Facts{}
	}

	return syncdecide.Facts{
		Hash: l.Hash, Size: l.Size, ModTime: l.Mtime, ChangeTime: l.LocalCtime,
		Identity:    synctree.FileIdentity{Device: l.LocalDevice, Inode: l.LocalInode, BirthTime: l.LocalBirthTime},
		HasIdentity: l.LocalHasIdentity,
	}
}
