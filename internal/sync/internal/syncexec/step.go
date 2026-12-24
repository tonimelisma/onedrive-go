package syncexec

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	stdsync "sync"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// StepWork is one step of a decision as the executor runs it: the operation,
// with the paths it has now, and what became of it. The engine owns it until
// it is dispatched and again from its completion on; the worker in between.
type StepWork struct {
	Step   syncdecide.Step
	Action syncdomain.Action
	// RemotePath is where OneDrive has, or will have, what Action.Path names
	// here. The two sides can name a folder differently for a while.
	RemotePath string
	// Folders are OneDrive's IDs of the folders the step names by path.
	Folders map[string]string
	// SecondName is the other name a half-done move left the file here.
	SecondName string
	// Clash is why the step cannot run at all, and what its action ends with.
	Clash error

	// Result is what the step left, nil when it did not end.
	Result *syncdecide.Result
	// Kept says that the folder to delete here stayed for what sync ignores.
	Kept bool
}

// StepRecords is where steps are written down before and after they run.
type StepRecords interface {
	NoteStep(ctx context.Context, step *syncdecide.Step, known *syncdecide.Facts, at int64) error
	ForgetStep(ctx context.Context, step *syncdecide.Step) error
	RecordStep(ctx context.Context, work *StepWork) error
}

// StepBook holds the steps that are with a worker, by action ID.
type StepBook struct {
	records StepRecords

	// mu guards works.
	mu    stdsync.Mutex
	works map[int64]*StepWork
}

// NewStepBook is an empty book over the store's records.
func NewStepBook(records StepRecords) *StepBook {
	return &StepBook{records: records, works: map[int64]*StepWork{}}
}

// Put hands the step of an action to the workers.
func (b *StepBook) Put(actionID int64, work *StepWork) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.works[actionID] = work
}

func (b *StepBook) work(actionID int64) (*StepWork, bool) {
	if b == nil {
		return nil, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	work, found := b.works[actionID]

	return work, found
}

// Drop forgets the step of an action that ended.
func (b *StepBook) Drop(actionID int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.works, actionID)
}

// stepFolders is all an operation of one step may look up by path: OneDrive's
// IDs of the folders it names. Nothing is known by ID, so an item met inside
// a folder that is about to be deleted there keeps the folder.
type stepFolders map[string]string

func (f stepFolders) GetByPath(path string) (syncdomain.SyncedEntry, bool) {
	id, found := f[path]

	return syncdomain.SyncedEntry{Path: path, ItemID: id, ItemType: syncdomain.ItemTypeFolder}, found
}

func (f stepFolders) GetByID(string) (syncdomain.SyncedEntry, bool) {
	return syncdomain.SyncedEntry{}, false
}

func (f stepFolders) Len() int { return len(f) }

func (f stepFolders) ForEachPath(fn func(path string, entry syncdomain.SyncedEntry)) {
	for path := range maps.Keys(f) {
		entry, _ := f.GetByPath(path)
		fn(path, entry)
	}
}

// stepRun is one try of a step: the records the executor keeps of creates and
// of moves here are the step's own note.
type stepRun struct {
	*StepWork

	records StepRecords
	clock   syncdomain.SyncClock
	// moving says that a move here is written down, and moved that its old
	// name is gone.
	moving, moved bool
}

func (r *stepRun) note(ctx context.Context, kind syncdecide.StepKind, known *syncdecide.Facts) error {
	at := syncdomain.StoredTimeNano(r.clock.Now())
	step := r.Step
	step.Kind = kind
	claimed := r.begunMake() != nil && r.begunMake().Claimed
	if err := r.records.NoteStep(ctx, &step, known, at); err != nil {
		return fmt.Errorf("writing down %s of %s: %w", kind, r.Action.Path, err)
	}
	r.Step.Before.Begun = &syncdecide.Begun{Kind: kind, To: step.To, Version: step.Version, Facts: *known, At: at, Claimed: claimed}

	return nil
}

// begunMake is the note of an earlier try, or of this one, to make the item.
func (r *stepRun) begunMake() *syncdecide.Begun {
	if b := r.Step.Before.Begun; b != nil && b.Kind == syncdecide.Make {
		return b
	}

	return nil
}

// known is what can be told beforehand of what the step leaves.
func (r *stepRun) known() *syncdecide.Facts {
	facts := &syncdecide.Facts{ID: r.Step.Before.Facts.ID}
	if b := r.begunMake(); b != nil {
		facts.ID = b.Facts.ID
	}
	if r.Step.Kind != syncdecide.Delete {
		facts.Hash, facts.Size = r.Step.Source.Facts.Hash, r.Step.Source.Facts.Size
	}

	return facts
}

// forget takes the note back: nothing of the step is on the side.
func (r *stepRun) forget(ctx context.Context) error {
	r.Step.Before.Begun = nil
	if err := r.records.ForgetStep(ctx, &r.Step); err != nil {
		return fmt.Errorf("taking back the note of %s: %w", r.Action.Path, err)
	}

	return nil
}

// RecordPendingCreateIntent has nothing to add: the step is written down
// before it runs.
func (r *stepRun) RecordPendingCreateIntent(context.Context, *syncdomain.PendingCreate) error {
	return nil
}

func (r *stepRun) RecordPendingCreate(ctx context.Context, pending *syncdomain.PendingCreate) error {
	known := r.known()
	known.ID = pending.ItemID
	if b := r.begunMake(); b != nil {
		found := *b
		found.Facts.ID, found.Claimed = pending.ItemID, pending.Claimed
		r.Step.Before.Begun = &found
	}

	return r.note(ctx, r.Step.Kind, known)
}

// ClearPendingCreateIntent keeps a note that names the file an earlier try made:
// that try's file is still this client's, whatever this one came to.
func (r *stepRun) ClearPendingCreateIntent(ctx context.Context, _ string) error {
	if b := r.begunMake(); b != nil && b.Facts.ID != "" {
		return nil
	}

	return r.forget(ctx)
}

func (r *stepRun) ForgetRemovedPlaceholder(ctx context.Context, _, _ string) error {
	return r.forget(ctx)
}

// RecordLocalMoveIntent writes any move here down as one, which is what a file
// with two names is recognized by, and a temporary name by its own kind.
func (r *stepRun) RecordLocalMoveIntent(ctx context.Context, _, _ string) error {
	r.moving = true

	kind := syncdecide.Move
	if r.Step.Kind == syncdecide.SetAside {
		kind = r.Step.Kind
	}

	return r.note(ctx, kind, &syncdecide.Facts{})
}

// ClearLocalMoveIntent waits for the end of the step, which records the move
// and with it that nothing of it is left to do.
func (r *stepRun) ClearLocalMoveIntent(context.Context, string) error {
	r.moved = true

	return nil
}

// firstTry is the earlier try's note as the executor reads it; the note this
// try has just written is no evidence of an earlier one.
type firstTry struct {
	*stepRun

	earlier *syncdecide.Begun
}

func (r *firstTry) PendingCreateAt(context.Context, string) (syncdomain.PendingCreate, bool, error) {
	b := r.begunMake()
	switch {
	case b != nil && b.Facts.ID != "":
		return syncdomain.PendingCreate{ItemID: b.Facts.ID, IntendedAt: b.At}, true, nil
	case r.earlier != nil:
		return syncdomain.PendingCreate{IntendedAt: r.earlier.At}, true, nil
	default:
		return syncdomain.PendingCreate{}, false, nil
	}
}

// executeStep runs a step and records what it left.
func (wp *WorkerPool) executeStep(ctx context.Context, ta *syncdomain.TrackedAction, work *StepWork) actionResult {
	if work.Clash != nil {
		return actionResult{err: work.Clash, stage: "give the item its name on OneDrive"}
	}
	run := &firstTry{stepRun: &stepRun{StepWork: work, records: wp.steps.records, clock: wp.clock}}
	run.earlier = run.begunMake()
	work.Result, work.Kept = nil, false
	cfg := *wp.cfg
	cfg.notes = run
	exec := NewExecution(&cfg, stepFolders(work.Folders))
	exec.remotePath = work.RemotePath
	exec.publishing = func(identity synctree.FileIdentity) error {
		known := run.known()
		known.Identity, known.HasIdentity = identity, true

		return run.note(ctx, work.Step.Kind, known)
	}
	outcome, ended := exec.takeSecondNameAway(ctx, run.stepRun)
	if !ended {
		if work.Step.Kind.NeedsNote() {
			if err := run.note(ctx, work.Step.Kind, run.known()); err != nil {
				return actionResult{err: err, stage: "write the step down"}
			}
		}
		outcome = wp.runStep(ctx, exec, ta, run)
	}
	if !outcome.Success {
		return actionResult{outcome: &outcome, err: outcome.Error}
	}
	work.Kept = outcome.KeptLocally
	result := work.resultOf(&outcome, syncdomain.StoredTimeNano(wp.clock.Now()))
	if run.moving && !run.moved {
		left := work.Step.Before.On()
		result.NameLeft = &left
	}
	if !work.Kept {
		work.Result = result
	}
	if err := RunDetachedStoreAccess(ctx, wp.outcomeCommitBound(), func(commitCtx context.Context) error {
		return wp.steps.records.RecordStep(commitCtx, work)
	}); err != nil {
		work.Result = nil

		return actionResult{err: err, stage: "record the finished step"}
	}

	return actionResult{outcome: &outcome}
}

// takeSecondNameAway comes before the step's own note: until that name is gone,
// only the note of the move that left it tells it from a file of the user's. It
// reports whether the step has ended with that.
func (e *Executor) takeSecondNameAway(ctx context.Context, run *stepRun) (outcome syncdomain.ActionOutcome, ended bool) {
	if run.SecondName == "" {
		return outcome, false
	}
	finished, err := e.finishHalfMove(ctx, run.StepWork)
	if err != nil {
		return e.failedOutcomeWithFailure(&run.Action, run.Action.Type, err, run.Action.Path, syncdomain.PermissionCapabilityLocalWrite), true
	}
	if finished {
		run.moved = true
		outcome = e.moveOutcome(&run.Action)
		outcome.LocalCtime = e.movedLocalChangeTime(&run.Action, e.syncTree.Spelling(run.Action.Path))
	}

	return outcome, finished
}

func (wp *WorkerPool) runStep(
	ctx context.Context, exec *Executor, ta *syncdomain.TrackedAction, run *firstTry,
) syncdomain.ActionOutcome {
	outcome := wp.dispatchAction(ctx, exec, ta)
	if !outcome.Success && run.moved {
		if err := RunDetachedStoreAccess(ctx, wp.outcomeCommitBound(), run.forget); err != nil {
			wp.logger.Warn("Could not take back the note of a move that did not happen",
				slog.String("path", run.Action.Path), slog.Any("error", err))
		}
	}

	return outcome
}

// finishHalfMove takes away the name that is one too many of a file whose
// move here was cut between giving it the new name and taking the old one
// away: the old name when the file belongs at the second, else the second.
// It reports whether the file stands where the step moves it.
func (e *Executor) finishHalfMove(ctx context.Context, work *StepWork) (finished bool, err error) {
	action := &work.Action
	first, second := e.syncTree.Spelling(localMoveSourcePath(action)), e.syncTree.Spelling(work.SecondName)
	if !e.namesOneLocalEntry(first, second) {
		return false, nil // one of the names is gone, or is another file now
	}
	remove := second
	if finished = action.OldPath != "" && work.SecondName == action.Path; finished {
		remove = first
	}
	err = e.removeVerifiedLocalFile(remove, func(f *os.File, info os.FileInfo) error {
		return e.verifyLocalDeleteContent(ctx, action, f, info)
	}, syncdomain.CrashPointLocalMoveDone)
	if errors.Is(err, synctree.ErrDetachRaced) || errors.Is(err, os.ErrNotExist) {
		err = stalePreconditionError("%s changed while its second name was taken away", remove)
	}

	return finished, err
}

// resultOf is what the side the step changed holds of the item now.
func (w *StepWork) resultOf(o *syncdomain.ActionOutcome, at int64) *syncdecide.Result {
	result := &syncdecide.Result{Facts: w.Step.Before.Facts, Version: w.Step.Version, At: at}
	facts := &result.Facts
	switch {
	case w.Step.Kind == syncdecide.Delete:
		result.Facts = syncdecide.Facts{}
	case w.Step.Kind == syncdecide.Move || w.Step.Kind == syncdecide.SetAside:
		result.Version = w.Step.Before.Version
		if w.Step.Side == syncdecide.OneDrive {
			facts.ETag = cmp.Or(o.ETag, facts.ETag)
		} else if o.LocalCtime != 0 {
			facts.ChangeTime = o.LocalCtime
		}
	case w.Step.Side == syncdecide.OneDrive:
		result.Facts = syncdecide.Facts{
			ID: o.ItemID, ETag: o.ETag, Hash: o.RemoteHash, Size: o.RemoteSize,
			SizeUnknown: w.Step.Type == syncdomain.ItemTypeFile && !o.RemoteSizeKnown, ModTime: o.RemoteMtime,
		}
	default:
		result.Facts = syncdecide.Facts{
			Hash: o.LocalHash, Size: o.LocalSize, ModTime: o.LocalMtime, ChangeTime: o.LocalCtime,
			Identity:    synctree.FileIdentity{Device: o.LocalDevice, Inode: o.LocalInode, BirthTime: o.LocalBirthTime},
			HasIdentity: o.LocalHasIdentity,
		}
	}

	return result
}

// RemoteEntry is an item of OneDrive as a look sees it. rootID is the synced
// folder's own ID.
func RemoteEntry(item *graph.Item, rootID string) *syncdecide.Entry {
	row := remoteStateRowFromGraphItem(item)
	parent := item.ParentID
	if parent == rootID {
		parent = ""
	}

	return &syncdecide.Entry{
		Ref: item.ID, Parent: parent, Name: item.Name, Type: row.ItemType,
		Facts: syncdecide.Facts{
			ID: item.ID, ETag: row.ETag, Hash: row.Hash, Size: row.Size, SizeUnknown: !row.SizeKnown, ModTime: row.Mtime,
		},
	}
}
