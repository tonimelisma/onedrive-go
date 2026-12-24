package syncexec

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	stdsync "sync"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// StepWork is one step of a decision as the executor runs it: the operation,
// with the paths it has now, and what became of it. The engine owns it until
// it is dispatched and again from its completion on; the worker in between.
type StepWork struct {
	Step syncdecide.Step
	syncdomain.Action
	// RemotePath is where OneDrive will have what Action.Path names here. The
	// two sides can name a folder differently for a while.
	RemotePath string
	// In is OneDrive's ID of the folder that has the item there, and Into of
	// the one the step puts it into. Empty is a folder OneDrive does not have.
	In, Into string
	// StandsHere is, for a delete on OneDrive, the other item the look saw at
	// Action.Path here: it is no sign that the deleted item came back.
	StandsHere *Standing
	// SecondName is the other name a half-done move left the file here.
	SecondName string
	// Clash is why the step cannot run at all, and what its action ends with.
	Clash error

	// Result is what the step left, nil when it did not end.
	Result *syncdecide.Result
	// Kept says that the folder to delete here stayed for what sync ignores.
	Kept bool

	// earlier is the note an earlier try to make the item left. The note this
	// try writes is no evidence of an earlier one.
	earlier *syncdecide.Begun
	// oldNameLeft says that a move here could not take the old name away.
	oldNameLeft bool
}

// Standing is an entry here as the look saw it.
type Standing struct {
	Type  syncdomain.ItemType
	Facts syncdecide.Facts
}

// isStill reports whether live is that entry. A disk that numbers no files
// tells entries apart by their facts.
func (s *Standing) isStill(live os.FileInfo) bool {
	if s == nil || live.IsDir() != (s.Type == syncdomain.ItemTypeFolder) {
		return false
	}
	if identity, known := synctree.IdentityFromFileInfo(live); known && s.Facts.HasIdentity {
		return synctree.SameIdentity(identity, s.Facts.Identity)
	}

	return live.IsDir() || live.Size() == s.Facts.Size && live.ModTime().UnixNano() == s.Facts.ModTime
}

// here and there are what the look saw of the item on each side.
func (w *StepWork) here() *syncdecide.Held  { return w.on(syncdecide.Here) }
func (w *StepWork) there() *syncdecide.Held { return w.on(syncdecide.OneDrive) }

func (w *StepWork) on(side syncdecide.Side) *syncdecide.Held {
	if w.Step.Side == side {
		return &w.Step.Before
	}

	return &w.Step.Source
}

// onOneDrive is the step's path as OneDrive names it.
func (w *StepWork) onOneDrive() string { return cmp.Or(w.RemotePath, w.Path) }

// newParentID is OneDrive's ID of the folder the step puts the item into. A
// folder without one is not on OneDrive as the look saw it, so the step is
// superseded and the next look decides again.
func (w *StepWork) newParentID() (string, error) {
	if w.Into == "" {
		return "", stalePreconditionError("parent folder of %s has not been synced yet", w.onOneDrive())
	}

	return w.Into, nil
}

// StepRecords is where steps are written down before and after they run.
type StepRecords interface {
	NoteStep(ctx context.Context, step *syncdecide.Step, note *syncdecide.Begun) error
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

// note writes the step down on its item, before it runs and as more of what it
// makes is known; nil takes the note back, when nothing of the step is on the
// side.
func (e *Executor) note(ctx context.Context, work *StepWork, note *syncdecide.Begun) error {
	if note != nil {
		note.To, note.Version, note.At = work.Step.To, work.Step.Version, syncdomain.StoredTimeNano(e.nowFunc())
	}
	if err := e.records.NoteStep(ctx, &work.Step, note); err != nil {
		return fmt.Errorf("writing down the step of %s: %w", work.Path, err)
	}
	work.Step.Before.Begun = note

	return nil
}

// begunMake is the note of an earlier try, or of this one, to make the item.
func (w *StepWork) begunMake() *syncdecide.Begun {
	if b := w.Step.Before.Begun; b != nil && b.Kind == syncdecide.Make {
		return b
	}

	return nil
}

// placeholder is OneDrive's ID of the file a try to make the item left there.
func (w *StepWork) placeholder() string {
	if b := w.begunMake(); b != nil {
		return b.Facts.ID
	}

	return ""
}

// lostCreate reports whether an earlier try can have left an empty file on
// OneDrive whose ID never came: the one state in which an empty file at the
// path is taken for this client's own (resolveCreateConflict).
func (w *StepWork) lostCreate(now time.Time) bool {
	return w.placeholder() == "" && w.earlier != nil && syncdomain.CreateIsFresh(w.earlier.At, now)
}

// expected is the note of the step with what can be told beforehand of what it
// leaves.
func (w *StepWork) expected() *syncdecide.Begun {
	note := &syncdecide.Begun{Kind: w.Step.Kind, Facts: syncdecide.Facts{ID: w.Step.Before.Facts.ID}}
	if b := w.begunMake(); b != nil {
		note.Facts.ID, note.Claimed = b.Facts.ID, b.Claimed
	}
	if w.Step.Kind != syncdecide.Delete {
		note.Facts.Hash, note.Facts.Size = w.Step.Source.Facts.Hash, w.Step.Source.Facts.Size
	}

	return note
}

// executeStep runs a step and records what it left.
func (wp *WorkerPool) executeStep(ctx context.Context, work *StepWork) actionResult {
	if work.Clash != nil {
		return actionResult{err: work.Clash, stage: "give the item its name on OneDrive"}
	}
	work.Result, work.Kept, work.earlier, work.oldNameLeft = nil, false, work.begunMake(), false
	exec := NewExecution(wp.cfg)
	outcome, ended := exec.takeSecondNameAway(ctx, work)
	if !ended {
		if work.Step.Kind.NeedsNote() {
			if err := exec.note(ctx, work, work.expected()); err != nil {
				return actionResult{err: err, stage: "write the step down"}
			}
		}
		outcome = dispatchStep(ctx, exec, work)
	}
	if !outcome.Success {
		return actionResult{outcome: &outcome, err: outcome.Error}
	}
	work.Kept = outcome.KeptLocally
	result := work.resultOf(&outcome, syncdomain.StoredTimeNano(exec.nowFunc()))
	if work.oldNameLeft {
		left := work.Step.Before.On()
		result.NameLeft = &left
	}
	if !work.Kept {
		work.Result = result
	}
	if err := RunDetachedStoreAccess(ctx, wp.outcomeCommitBound(), func(commitCtx context.Context) error {
		return exec.records.RecordStep(commitCtx, work)
	}); err != nil {
		work.Result = nil

		return actionResult{err: err, stage: "record the finished step"}
	}

	return actionResult{outcome: &outcome}
}

// takeSecondNameAway comes before the step's own note: until that name is gone,
// only the note of the move that left it tells it from a file of the user's. It
// reports whether the step has ended with that.
func (e *Executor) takeSecondNameAway(ctx context.Context, work *StepWork) (outcome syncdomain.ActionOutcome, ended bool) {
	if work.SecondName == "" {
		return outcome, false
	}
	finished, err := e.finishHalfMove(ctx, work)
	if err != nil {
		return e.failedOutcomeWithFailure(work, work.Type, err, work.Path, syncdomain.PermissionCapabilityLocalWrite), true
	}
	if finished {
		outcome = e.moveOutcome(work)
		outcome.LocalCtime = e.movedLocalChangeTime(work, e.syncTree.Spelling(work.Path))
	}

	return outcome, finished
}

// finishHalfMove takes away the name that is one too many of a file whose
// move here was cut between giving it the new name and taking the old one
// away: the old name when the file belongs at the second, else the second.
// It reports whether the file stands where the step moves it.
func (e *Executor) finishHalfMove(ctx context.Context, work *StepWork) (finished bool, err error) {
	first, second := e.syncTree.Spelling(localMoveSourcePath(work)), e.syncTree.Spelling(work.SecondName)
	if !e.namesOneLocalEntry(first, second) {
		return false, nil // one of the names is gone, or is another file now
	}
	remove := second
	if finished = work.OldPath != "" && work.SecondName == work.Path; finished {
		remove = first
	}
	err = e.removeVerifiedLocalFile(remove, func(f *os.File, info os.FileInfo) error {
		return e.verifyLocalDeleteContent(ctx, work, f, info)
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
	parent := item.ParentID
	if parent == rootID {
		parent = ""
	}

	return &syncdecide.Entry{
		Ref: item.ID, Parent: parent, Name: item.Name, Type: liveType(item), Facts: liveFacts(item),
	}
}
