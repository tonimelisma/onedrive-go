package sync

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.1.7, R-6.6.28
//
// What follows a pass, for a one-shot run and a watch alike. Another look is
// taken at once only for what it can finish: not without progress, not after a
// failure (it waits in retry backoff), not while steps run, and not past the
// pass bound.
func TestWhatNext(t *testing.T) {
	t.Parallel()

	missed, covered := lookGaps{missed: map[syncdecide.Read]bool{{Ref: "item"}: true}}, lookGaps{covered: true}
	blocked := lookGaps{blocked: true}
	pause := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for _, tt := range []struct {
		name  string
		state passState
		want  nextStep
	}{
		{"nothing left", passState{succeeded: 1}, nextDone},
		{"nothing to do", passState{}, nextDone},
		{"a look that missed something, after progress", passState{gaps: missed, succeeded: 1}, nextLookNow},
		{"a look that missed something, without progress", passState{gaps: missed}, nextLookLater},
		{"a look that missed something, and a failure", passState{gaps: missed, succeeded: 3, left: leftSteps{kept: 1}}, nextLookLater},
		{"a look that missed something, steps running", passState{gaps: missed, succeeded: 1, running: true}, nextLookLater},
		{"a shared folder's place taken", passState{gaps: covered}, nextLookNow},
		{"a file gone when it was hashed", passState{gaps: lookGaps{lost: true}}, nextLookNow},
		{"a file gone when it was hashed, at the pass bound", passState{gaps: lookGaps{lost: true}, pass: oneShotMaxPasses}, nextLookLater},
		{"a shared folder's place taken, and a failure", passState{gaps: covered, left: leftSteps{failed: 1}}, nextLookNow},
		{"a shared folder's place taken, steps running", passState{gaps: covered, running: true}, nextLookLater},
		{"a name taken by a folder no pass moves", passState{gaps: blocked, succeeded: 1}, nextLookLater},
		{"superseded without progress", passState{superseded: 1, left: leftSteps{undone: 1}}, nextLookNow},
		{"superseded beside a failure", passState{superseded: 1, left: leftSteps{undone: 1, kept: 1}}, nextLookNow},
		{"last allowed pass", passState{gaps: missed, succeeded: 1, pass: oneShotMaxPasses - 1}, nextLookNow},
		{"pass bound", passState{gaps: missed, succeeded: 1, pass: oneShotMaxPasses}, nextLookLater},
		{"covered at the pass bound", passState{gaps: covered, pass: oneShotMaxPasses}, nextLookLater},
		{"superseded at the pass bound", passState{superseded: 1, left: leftSteps{undone: 1}, pass: oneShotMaxPasses}, nextRetry},
		{"paused", passState{left: leftSteps{kept: 1, undone: 9}, pauseEnds: pause}, nextLookAt},
		{"paused, and the look missed something", passState{gaps: missed, left: leftSteps{kept: 1}, pauseEnds: pause}, nextLookAt},
		{"paused at the pass bound", passState{left: leftSteps{kept: 1}, pauseEnds: pause, pass: oneShotMaxPasses}, nextRetry},
		{"a failure kept for retry", passState{succeeded: 3, left: leftSteps{kept: 1}}, nextRetry},
		{"a failure nothing retries", passState{left: leftSteps{failed: 1}}, nextRetry},
		{"held until a retry is due", passState{left: leftSteps{undone: 1}}, nextRetry},
		{"refused until the user acts", passState{succeeded: 1, left: leftSteps{awaitsUser: 1}}, nextUser},
	} {
		tt.state.maxPasses = oneShotMaxPasses
		tt.state.pass = max(tt.state.pass, 1)
		assert.Equal(t, tt.want, tt.state.whatNext(), tt.name)
	}
}

// Validates: R-6.6.28
//
// What a plan left is counted by item, whatever steps it lacks: an item whose
// try failed is not counted again as undone, and one that waits for the user,
// for the other direction or for something sync leaves alone is not undone.
func TestLeftSteps_CountsEachItemOnce(t *testing.T) {
	t.Parallel()

	look := &syncdecide.Look{}
	for i, entry := range []syncdecide.Entry{
		{Ref: "docs", Name: "docs", Type: syncdomain.ItemTypeFolder},
		{Ref: "in", Parent: "docs", Name: "in-docs.txt", Type: syncdomain.ItemTypeFile},
		{Ref: "other", Name: "other.txt", Type: syncdomain.ItemTypeFile},
	} {
		entry.Facts = syncdecide.Facts{ID: fmt.Sprintf("1:%d", i+1)}
		if entry.Type == syncdomain.ItemTypeFile {
			entry.Facts.Hash, entry.Facts.Size = "h-"+entry.Name, 1
		}
		look[syncdecide.Here].Entries = append(look[syncdecide.Here].Entries, entry)
	}
	eng, _ := newTestEngine(t, &syncfixture.EngineMockClient{})
	flow := testEngineFlow(t, eng)
	seen, reads, err := syncdecide.Recognize(syncdecide.Known{NextKey: 1}, look)
	require.NoError(t, err)
	require.Empty(t, reads)
	decision, err := syncdecide.Decide(seen, &syncdecide.Policy{})
	require.NoError(t, err)
	open := func(mode syncdomain.SyncMode) []syncdecide.Step {
		flow.resetResultStats()
		flow.steps = newStepWork(syncdecide.OpenWork(decision, mode), flow, nil)

		return flow.steps.ready()
	}

	steps := open(syncdomain.SyncBidirectional)
	require.Len(t, steps, 2, "the folder and the file beside it")
	assert.Equal(t, leftSteps{undone: 3}, flow.leftSteps(), "nothing has ended")

	folder := slices.IndexFunc(steps, func(s syncdecide.Step) bool { return s.Type == syncdomain.ItemTypeFolder })
	flow.steps.Done(&steps[folder], nil)
	flow.results.open = map[int64]openFailure{7: {item: steps[folder].Item, awaitsUser: true}}
	assert.Equal(t, leftSteps{awaitsUser: 1, undone: 2}, flow.leftSteps(), "the folder, what waits for it, and the other")

	steps = open(syncdomain.SyncDownloadOnly)
	assert.Empty(t, steps)
	assert.Equal(t, leftSteps{}, flow.leftSteps(), "the mode leaves it")
}

// Validates: R-2.1.7, R-2.8.7
//
// A watch whose first look got no answer from OneDrive about an item, and had
// nothing else to do, looks again by itself.
//
//stress:repeat
func TestRunWatch_LooksAgainAfterAnUnansweredFirstLookWithNothingToDo(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	const gone = "item-gone"
	remote.addFile(t, gone, "root", "gone.txt", "gone\n")
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	client := remote.client(t)
	answer := client.GetItemFn
	var silent atomic.Int32
	client.GetItemFn = func(ctx context.Context, drive driveid.ID, id string) (*graph.Item, error) {
		if id == gone && silent.Add(-1) >= 0 {
			return nil, graph.ErrServerError
		}

		return answer(ctx, drive, id)
	}
	eng, syncRoot := newTestEngine(t, client)
	runScenarioPass(t, eng)
	remote.deleteAt(t, "gone.txt")
	silent.Store(1)

	cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, quietWatchOptions())
	require.Eventually(t, func() bool {
		_, err := os.Lstat(filepath.Join(syncRoot, "gone.txt"))
		return errors.Is(err, os.ErrNotExist)
	}, synctest.EventWait, 10*time.Millisecond, "the delete arrives with no further event")
	synctest.StopWatch(t, cancel, done)
}
