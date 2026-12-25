package syncexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// StepWork is one step of a decision as it is scheduled and run: the paths it
// has now, what holds it, and what became of it. The engine owns it until
// it is dispatched and again from its completion on; the worker in between.
type StepWork struct {
	// ID numbers the steps a run took up (syncsched.Scheduler.Track).
	ID   int64
	Step syncdecide.Step
	// DriveID is the drive its requests go to.
	DriveID driveid.ID
	// Path is where the item is, or goes, as the user knows it, and OldPath
	// where a move takes it from.
	Path, OldPath string

	// Trial is the block scope the step is let through to test (R-2.10.5),
	// zero for a step that is no trial, and TrialGeneration that scope's
	// Generation then. A success from an earlier generation (the scope
	// blocked again while it ran) is an ordinary success and releases nothing.
	Trial           syncdomain.ScopeKey
	TrialGeneration uint64
	// AdmitAt is the engine-clock instant before which the dispatch loops
	// keep the admitted step in the outbox: a member of a released ramp
	// batch is spread over ReleaseBatchAdmissionWindow rather than sent in
	// the instant of the release (R-6.8.24). Zero means now. Cleared when
	// the step is dispatched or held.
	AdmitAt time.Time

	// In is OneDrive's ID of the folder that has the item there, and Into of
	// the one the step puts it into. Empty is a folder OneDrive does not have.
	In, Into string
	// IntoIsNew says that sync made that folder so lately that OneDrive may
	// still answer that it is not there.
	IntoIsNew bool
	// StandsHere is, for a delete on OneDrive, what is known to stand at
	// Path here, or the file at a folder above it. Nil is nothing.
	StandsHere *Standing
	// SecondName is the other name a half-done move left the file here.
	SecondName string
	// Clash is why the step cannot run at all, and what it ends with.
	Clash error

	// Result is what the step left, nil when it did not end.
	Result *syncdecide.Result
	// Kept says that the folder to delete here stayed for what sync ignores.
	Kept bool

	// earlier is the note an earlier try to make the item left. The note this
	// try writes is no evidence of an earlier one.
	earlier *syncdecide.Begun
	// nameLeft is a name a move here could not take away.
	nameLeft *syncdecide.Place
}

// Standing is an entry here as the look saw it.
type Standing struct {
	Path  string
	Type  syncdomain.ItemType
	Facts syncdecide.Facts
}

// isStill reports whether live is that entry. A disk that numbers no files
// tells entries apart by their facts.
func (s *Standing) isStill(live os.FileInfo) bool {
	if live.IsDir() != (s.Type == syncdomain.ItemTypeFolder) {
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

// creating is the context of a create in the folder Into.
func (w *StepWork) creating(ctx context.Context) context.Context {
	if w.IntoIsNew {
		return ctx
	}

	return graph.WithParentNotNew(ctx)
}

// newParentID is OneDrive's ID of the folder the step puts the item into. A
// folder without one is not on OneDrive as the look saw it, so the step is
// superseded and the next look decides again.
func (w *StepWork) newParentID() (string, error) {
	if w.Into == "" {
		return "", stalePreconditionError("parent folder of %s has not been synced yet", w.Path)
	}

	return w.Into, nil
}

// StepRecords is where steps are written down before and after they run.
type StepRecords interface {
	NoteStep(ctx context.Context, step *syncdecide.Step, note *syncdecide.Begun) error
	RecordStep(ctx context.Context, work *StepWork) error
}

// ItemID is OneDrive's ID of the item, empty for one the step makes there.
func (w *StepWork) ItemID() string {
	if w.Step.Kind == syncdecide.Make && w.Step.Side == syncdecide.OneDrive {
		return ""
	}

	return w.there().Facts.ID
}

// ThrottleTarget is the narrowest remote boundary a 429 to the step blocks,
// empty for a step that names no drive.
func (w *StepWork) ThrottleTarget() string {
	if w.DriveID.IsZero() {
		return ""
	}

	return syncdomain.SKThrottleDrive(w.DriveID).Param
}

// RetryWork is the step as the retry records know it.
func (w *StepWork) RetryWork() syncdomain.RetryWork {
	return syncdomain.RetryWork{Item: int64(w.Step.Item), Path: w.Path, OldPath: w.OldPath, ActionType: retryType(&w.Step)}
}

func retryType(step *syncdecide.Step) syncdomain.ActionType {
	here := step.Side == syncdecide.Here
	switch {
	case step.MovesContent() && here:
		return syncdomain.ActionDownload
	case step.MovesContent():
		return syncdomain.ActionUpload
	case step.Kind == syncdecide.Make:
		return syncdomain.ActionFolderCreate
	case step.Kind == syncdecide.Delete && here:
		return syncdomain.ActionLocalDelete
	case step.Kind == syncdecide.Delete:
		return syncdomain.ActionRemoteDelete
	case step.IsConflictCopy():
		return syncdomain.ActionConflictCopy
	case here:
		return syncdomain.ActionLocalMove
	default:
		return syncdomain.ActionRemoteMove
	}
}

// BlockedBy reports whether the scope stops the step.
func (w *StepWork) BlockedBy(scope syncdomain.ScopeKey) bool {
	paths := []string{w.Path}
	if w.OldPath != "" {
		paths = append(paths, w.OldPath)
	}

	return scope.Blocks(&syncdomain.Touch{
		Target: w.ThrottleTarget(), OneDrive: w.Step.Side == syncdecide.OneDrive, Content: w.Step.MovesContent(), Paths: paths,
	})
}

// note writes the step down on its item, before it runs and as more of what it
// makes is known; nil takes the note back, when nothing of the step is on the
// side.
func (e *Executor) note(ctx context.Context, work *StepWork, note *syncdecide.Begun) error {
	return e.noteAt(ctx, work, note, work.Step.To)
}

// noteAt is note for a step that takes the item to another place than its own.
func (e *Executor) noteAt(ctx context.Context, work *StepWork, note *syncdecide.Begun, to syncdecide.Place) error {
	if note != nil {
		note.To, note.Version, note.At = to, work.Step.Version, syncdomain.StoredTimeNano(e.nowFunc())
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
	work.Result, work.Kept, work.earlier, work.nameLeft = nil, false, work.begunMake(), nil
	exec := NewExecution(wp.cfg)
	outcome, ended := exec.takeSecondNameAway(ctx, work)
	if !ended {
		// A move writes its note once its checks have passed.
		if work.Step.Kind != syncdecide.Move && work.Step.Kind != syncdecide.SetAside {
			if err := exec.note(ctx, work, work.expected()); err != nil {
				return actionResult{err: err, stage: "write the step down"}
			}
		}
		outcome = dispatchStep(ctx, exec, work)
	}
	if outcome.Err != nil {
		return actionResult{outcome: &outcome, err: outcome.Err}
	}
	result := work.result(outcome.Facts, syncdomain.StoredTimeNano(exec.nowFunc()))
	result.NameLeft = work.nameLeft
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
func (e *Executor) takeSecondNameAway(ctx context.Context, work *StepWork) (outcome Outcome, ended bool) {
	if work.SecondName == "" {
		return outcome, false
	}
	finished, err := e.finishHalfMove(ctx, work)
	if err != nil {
		return e.failed(work, err, syncdomain.PermissionCapabilityLocalWrite), true
	}
	if finished {
		outcome = e.movedHere(work, e.syncTree.Spelling(work.Path))
	}

	return outcome, finished
}

// finishHalfMove takes away the name that is one too many of a file whose
// move here was cut between giving it the new name and taking the old one
// away: the old name when the file belongs at the second, else the second.
// It reports whether the file stands where the step moves it. When one of the names no
// longer is the file's, the step ends: the next look finds what is left by the note.
func (e *Executor) finishHalfMove(ctx context.Context, work *StepWork) (finished bool, err error) {
	first, second := e.syncTree.Spelling(localMoveSourcePath(work)), e.syncTree.Spelling(work.SecondName)
	if !e.namesOneLocalEntry(first, second) {
		return false, stalePreconditionError("%s and %s are no longer two names of one file", first, second)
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

// RemoteEntry is an item of OneDrive as a look sees it, under the name a listing
// of it is stored by, and left alone as the listing has it. rootID is the synced
// folder's own ID.
func RemoteEntry(item *graph.Item, rootID string) *syncdecide.Entry {
	parent := item.ParentID
	if parent == rootID {
		parent = ""
	}

	name, unusable := namekey.Recorded(item.Name, item.ID)

	return &syncdecide.Entry{
		Ref: item.ID, Parent: parent, Name: name, Type: liveType(item), Facts: liveFacts(item),
		LeftAlone: unusable != "" || item.SpecialKind() != "",
	}
}

// result is what the store records of a step that left facts on its side.
func (w *StepWork) result(facts syncdecide.Facts, at int64) *syncdecide.Result {
	result := &syncdecide.Result{Facts: facts, Version: w.Step.Version, At: at}
	if w.Step.Kind == syncdecide.Move || w.Step.Kind == syncdecide.SetAside {
		result.Version = w.Step.Before.Version // a move says nothing about content
	}

	return result
}
