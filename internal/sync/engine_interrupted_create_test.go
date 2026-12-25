package sync

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-5.6.15
func TestRunOnce_InterruptedCreateFinishesIntoItsOwnPlaceholder(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "doc.txt"), []byte("my words\n"), 0o600))

	// The process dies after the empty item exists, before any content.
	remote.mu.Lock()
	remote.interruptCreates = true
	remote.mu.Unlock()
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"doc.txt": ""}, remote.tree(), "the placeholder is a real, empty OneDrive file")

	remote.mu.Lock()
	remote.interruptCreates = false
	remote.mu.Unlock()
	expireRetryWork(t, eng)
	runScenarioPass(t, eng)

	// Before: a create_conflict. The user's file became a conflict copy and
	// the empty placeholder was downloaded as doc.txt.
	assert.Equal(t, map[string]string{"doc.txt": "my words\n"}, remote.tree())
	data, err := localpath.ReadFile(filepath.Join(syncRoot, "doc.txt"))
	require.NoError(t, err)
	assert.Equal(t, "my words\n", string(data))
	entries, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.NotContains(t, entry.Name(), "conflict", "no conflict copy")
	}
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-5.6.2, R-5.6.14, R-2.4.8
//
// A new file is on OneDrive, empty, before its content is sent. What another
// device writes into it, or does with it, in between stays: the content is
// sent under the eTag the create answered with, and both versions are kept.
func TestRunOnce_WhatAnotherDeviceDoesToANewFileBeforeItsContentIsSentStays(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		there func(t *testing.T, remote *moveScenarioRemote)
		want  []string
	}{
		{name: "written", want: []string{"my words\n", "their words\n"}, there: func(t *testing.T, remote *moveScenarioRemote) {
			t.Helper()
			remote.putFileAt(t, "doc.txt", "their words\n")
		}},
		{name: "deleted", want: []string{"my words\n"}, there: func(t *testing.T, remote *moveScenarioRemote) {
			t.Helper()
			remote.deleteAt(t, "doc.txt")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
			eng, syncRoot := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)
			require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "doc.txt"), []byte("my words\n"), 0o600))
			var once stdsync.Once
			remote.mu.Lock()
			remote.afterCreate = func() { once.Do(func() { tc.there(t, remote) }) }
			remote.mu.Unlock()

			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			expireRetryWork(t, eng)
			_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)

			want := append([]string{"keep\n"}, tc.want...)
			assert.ElementsMatch(t, want, modelContents(remote.tree()))
			here, err := readModelLocalTree(syncRoot)
			require.NoError(t, err)
			assert.ElementsMatch(t, want, modelContents(here))
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-5.6.15
//
// The live failure end to end, in upload-only mode: the create stopped after
// the empty item, whose eTag then moved without content. Every retry got 409
// "name already exists" and the next plan deferred the item as a download
// that upload-only cannot do, so the user's file never reached OneDrive.
func TestRunOnce_UploadOnlyCreateFinishesIntoItsPlaceholderAfterItsETagMoved(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "doc.txt"), []byte("version 2\n"), 0o600))
	remote.mu.Lock()
	remote.interruptCreates = true
	remote.churnInterruptedCreates = true
	remote.mu.Unlock()
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, map[string]string{"doc.txt": ""}, remote.tree())
	placeholder, ok := remote.itemAt("doc.txt")
	require.True(t, ok)

	remote.mu.Lock()
	remote.interruptCreates = false
	remote.mu.Unlock()
	expireRetryWork(t, eng)
	_, err = eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)

	assert.Equal(t, map[string]string{"doc.txt": "version 2\n"}, remote.tree())
	finished, ok := remote.itemAt("doc.txt")
	require.True(t, ok)
	assert.Equal(t, placeholder.ID, finished.ID, "the content went into our own placeholder")
	requireScenarioQuietPlan(t, eng)
}

// Validates: R-5.6.15
func TestRunOnce_PlaceholderOfACreateWhoseFileWasDeletedIsRemoved(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	// A file both sides keep, so deleting doc.txt does not empty the local
	// side, which the delete-safety hold would hold for confirmation.
	remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)

	local := filepath.Join(syncRoot, "doc.txt")
	require.NoError(t, os.WriteFile(local, []byte("draft\n"), 0o600))
	remote.mu.Lock()
	remote.interruptCreates = true
	remote.mu.Unlock()
	_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	remote.mu.Lock()
	remote.interruptCreates = false
	remote.mu.Unlock()
	expireRetryWork(t, eng)
	require.NoError(t, os.Remove(local))
	runScenarioPass(t, eng)

	assert.Equal(t, map[string]string{"keep.txt": "keep\n"}, remote.tree(), "the empty placeholder is deleted, not downloaded")
	assert.NoFileExists(t, local)
}

// Validates: R-5.6.14
func TestRunOnce_UploadOnlyCreateOntoADifferentlySpelledRemoteNameIsADurableCollision(t *testing.T) {
	t.Parallel()

	// Upload-only never downloads straße.txt, so the scanner cannot see the
	// collision; OneDrive's 409 is the first evidence.
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "remote-strasse", "root", "straße.txt", "theirs\n")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "STRASSE.txt"), []byte("mine\n"), 0o600))

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, 1, report.Failed)
	joined := ""
	for _, e := range report.Errors {
		joined += e.Error() + "\n"
	}
	assert.True(t, strings.Contains(joined, "straße.txt") && strings.Contains(joined, "STRASSE.txt"),
		"the failure names both the local and the remote name: %s", joined)

	uploads := remote.uploads
	clock.Advance(durableRecheckDelay / 2)
	report, err = eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Equal(t, uploads, remote.uploads, "held with backoff, not retried as is on the next pass")
	assert.Zero(t, report.Failed+report.Succeeded, "nothing ran while the collision stands: %+v", report)
	assert.Equal(t, "theirs\n", remote.tree()["straße.txt"])
}

// scenarioPathLimitRefusal is OneDrive's 400 for a path it counts as longer
// than its 400-character limit (live, 2026-11-02).
const scenarioPathLimitRefusal = "The specified file or folder name is too long. " +
	"The URL path for all files and folders must be 400 characters or less."

// Validates: R-2.10.71, R-2.11.7, R-5.6.15
//
// OneDrive can refuse a create with 400 invalidRequest, which live was
// retried for hours (2026-11-02). Refused through the scenario fake, with or
// without the path-limit message, the create made nothing: its intent is
// cleared, since a definite refusal says nothing was created; the work waits
// on the durable curve; and only the path-limit message names a condition.
func TestRunOnce_RefusedCreateWaitsOnTheDurableCurveAndClearsItsIntent(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name      string
		message   string
		condition syncdomain.IssueType
	}{
		{name: "path limit", message: scenarioPathLimitRefusal, condition: syncdomain.IssuePathTooLong},
		{name: "bare invalid request", message: "Invalid request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			var refusals atomic.Int32
			remote.refuseCreate = func(string, string) error {
				refusals.Add(1)
				return &graph.GraphError{
					StatusCode: http.StatusBadRequest, Code: "invalidRequest", Message: tc.message, Err: graph.ErrBadRequest,
				}
			}
			eng, syncRoot := newTestEngine(t, remote.client(t))
			clock := syncfixture.NewManualClock(time.Date(2026, 11, 2, 22, 23, 0, 0, time.UTC))
			installManualClockForTestEngine(eng, clock)
			require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "doc.txt"), []byte("my words\n"), 0o600))

			report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			require.Equal(t, 1, report.Failed, "errors: %v", report.Errors)
			assert.Equal(t, int32(1), refusals.Load())
			assert.Empty(t, remote.tree(), "a refused create makes nothing")
			_, found, err := pendingCreateAt(t.Context(), eng.store, "doc.txt")
			require.NoError(t, err)
			assert.False(t, found, "a definite refusal clears the intent")

			rows, err := eng.store.ListRetryWork(t.Context())
			require.NoError(t, err)
			require.Len(t, rows, 1)
			assert.Equal(t, syncdomain.ActionUpload, rows[0].ActionType)
			assert.Equal(t, tc.condition, rows[0].ConditionType)
			assert.GreaterOrEqual(t, rows[0].NextRetryAt-clock.Now().UnixNano(), int64(durableRecheckDelay),
				"a refusal waits on the durable curve")

			clock.Advance(durableRecheckDelay / 2)
			report, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assert.Zero(t, report.Failed+report.Succeeded, "held with backoff: %+v", report)
			assert.Equal(t, int32(1), refusals.Load(), "not retried before the row is due")
		})
	}
}

// Validates: R-2.1.7, R-2.8.7
//
// OneDrive's children route can lag behind an item (LI-20260405-09), its
// change list does not. In upload-only mode the change list names a
// differently spelled remote name before anything is sent: the upload ends as
// failed work that names both spellings, OneDrive gets no create it would
// refuse, and the other device's file is never written to.
func TestRunOnce_UploadOnlyCollisionTheListingLagsBehindIsNamedBeforeACreate(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "remote-strasse", "root", "straße.txt", "theirs\n")
	// A read of the name and a listing of the folder would miss the item.
	remote.invisibleFor = map[string]int{"straße.txt": 2}
	var creates atomic.Int32
	remote.refuseCreate = func(string, string) error {
		creates.Add(1)
		return nil // counts the create, refuses nothing
	}
	eng, syncRoot := newTestEngine(t, remote.client(t))
	installManualClockForTestEngine(eng, syncfixture.NewManualClock(time.Date(2026, 4, 5, 12, 0, 0, 0, time.UTC)))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "STRASSE.txt"), []byte("mine\n"), 0o600))

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	remote.mu.Lock()
	lagLeft := remote.invisibleFor["straße.txt"]
	remote.mu.Unlock()
	assert.Equal(t, 2, lagLeft, "no name was read directly")
	assert.Zero(t, creates.Load(), "OneDrive would refuse the create")
	assert.Zero(t, report.Superseded)
	require.Equal(t, 1, report.Failed, "errors: %v", report.Errors)
	joined := ""
	for _, e := range report.Errors {
		joined += e.Error() + "\n"
	}
	assert.True(t, strings.Contains(joined, "straße.txt") && strings.Contains(joined, "STRASSE.txt"),
		"the failure names both: %s", joined)
	rows, err := eng.store.ListRetryWork(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, syncdomain.IssueCaseCollision, rows[0].ConditionType)
	assert.Equal(t, 1, rows[0].AttemptCount, "one failure")
	assert.Equal(t, map[string]string{"straße.txt": "theirs\n"}, remote.tree())
}

// scenarioLargeFileSize is just above driveops' 4 MiB threshold for a
// recorded upload session.
const scenarioLargeFileSize = 4<<20 + 1

// Validates: R-5.2.1, R-5.2.4, R-5.6.15
//
// The large-file route, through the scenario fake's sessions: the session
// request of a new file above 4 MiB fails after its create, and the empty
// item stays on OneDrive with its eTag moved (the cleanup of 2026-11-10 was
// refused, LI-20261110-01). The item the failure names is recorded, so the
// next pass adopts it as this client's placeholder and sends the content into
// it by ID through a session on that item: no conflict copy, no download of
// the empty file.
func TestRunOnce_LargeFileWhoseSessionRequestFailedFinishesIntoItsPlaceholder(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, syncRoot := newScenarioSessionEngine(t, remote.sessionClient(t))
	runScenarioPass(t, eng)

	content := strings.Repeat("x", scenarioLargeFileSize)
	local := filepath.Join(syncRoot, "big.bin")
	require.NoError(t, os.WriteFile(local, []byte(content), 0o600))
	remote.mu.Lock()
	remote.interruptCreates = true
	remote.churnInterruptedCreates = true
	remote.mu.Unlock()
	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)
	require.Len(t, report.Errors, 1)
	assert.Contains(t, report.Errors[0].Error(), "creating upload session", "the create took the session route")

	placeholder, ok := remote.itemAt("big.bin")
	require.True(t, ok, "the empty item stayed")
	require.Zero(t, placeholder.Size)
	pending, found, err := pendingCreateAt(t.Context(), eng.store, "big.bin")
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, placeholder.ID, pending.ItemID, "the item the failure named is recorded")

	remote.mu.Lock()
	remote.interruptCreates = false
	remote.mu.Unlock()
	expireRetryWork(t, eng)
	runScenarioPass(t, eng)

	finished, ok := remote.itemAt("big.bin")
	require.True(t, ok)
	assert.Equal(t, placeholder.ID, finished.ID, "the content went into our own placeholder")
	assert.Equal(t, int64(scenarioLargeFileSize), finished.Size)
	assert.Equal(t, syncfixture.HashContentQuickXor(t, content), finished.QuickXorHash)
	remote.mu.Lock()
	sessionsOpened, sessionsOpen := remote.sessionSeq, len(remote.sessions)
	remote.mu.Unlock()
	assert.Equal(t, 1, sessionsOpened, "the content went through a session on the item")
	assert.Zero(t, sessionsOpen)
	entries, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	for _, entry := range entries {
		assert.NotContains(t, entry.Name(), "conflict", "no conflict copy")
	}
	info, err := os.Stat(local)
	require.NoError(t, err)
	assert.Equal(t, int64(scenarioLargeFileSize), info.Size(), "the local file is untouched")
	requireScenarioQuietPlan(t, eng)
}

// expireRetryWork models the retry backoff of a failed action running out.
func expireRetryWork(t *testing.T, eng *testEngine) {
	t.Helper()

	_, err := syncstoretest.RawDB(t, eng.store).ExecContext(t.Context(), `UPDATE retry_work SET last_try_at = 1, wait = 0`)
	require.NoError(t, err)
}

// Validates: R-2.12.1, R-2.12.2
//
// A folder create onto a name OneDrive holds spelled differently is the same
// durable collision as an upload's: the user renamed nothing, so retrying it
// is pointless. It was a superseded precondition instead, so every pass
// planned and refused it again (model test seed 95: OneDrive re-created
// docs as Docs while the user kept editing inside docs).
func TestRunOnce_UploadOnlyFolderCreateOntoADifferentlySpelledRemoteNameIsADurableCollision(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("remote-docs", "root", "Docs")
	eng, syncRoot := newTestEngine(t, remote.client(t))
	clock := syncfixture.NewManualClock(time.Now())
	installManualClockForTestEngine(eng, clock)
	require.NoError(t, os.Mkdir(filepath.Join(syncRoot, "docs"), 0o750))

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	require.Equal(t, 1, report.Failed)
	joined := ""
	for _, e := range report.Errors {
		joined += e.Error() + "\n"
	}
	assert.True(t, strings.Contains(joined, `"Docs"`) && strings.Contains(joined, `"docs"`),
		"the failure names both the local and the remote name: %s", joined)

	creates := len(remote.folderCreates)
	// A pass a few seconds later, however long the first one took (over a
	// second under -race, which outlasted the transient retry curve's first
	// step and retried the collision).
	clock.Advance(durableRecheckDelay / 2)
	report, err = eng.RunOnce(t.Context(), syncdomain.SyncUploadOnly, RunOptions{})
	require.NoError(t, err)
	assert.Len(t, remote.folderCreates, creates, "held with backoff, not retried as is on the next pass")
	assert.Zero(t, report.Failed+report.Succeeded, "nothing ran while the collision stands: %+v", report)
}

// Validates: R-2.4.20, R-2.4.23
//
// OneDrive is asked whether an upload whose answer was lost made its file. That
// it did not says nothing about any other item: a file made anew online at the
// name of a synced one, in a sync that OneDrive did not answer about the old
// file, still comes, though the change list names it only once.
func TestRunOnce_ALostCreateThatMadeNothingLeavesAFileMadeOnlineMeanwhile(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-old", "root", "theirs.txt", "old\n")
	client := remote.client(t)
	var loseCreates, loseReads atomic.Bool
	uploadCreating, getItem := client.UploadCreatingFn, client.GetItemFn
	client.UploadCreatingFn = func(
		ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
	) (*graph.Item, error) {
		if loseCreates.Load() {
			return nil, scenarioCreateAnswerLost(name)
		}

		return uploadCreating(ctx, parentID, name, content, size, onCreated)
	}
	client.GetItemFn = func(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error) {
		if loseReads.Load() && itemID == "item-old" {
			return nil, errors.New(scenarioConnectionReset)
		}

		return getItem(ctx, driveID, itemID)
	}
	clock := syncfixture.NewManualClock(time.Date(2026, 4, 29, 9, 0, 0, 0, time.UTC))
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), func(inputs *engineInputs) { inputs.hooks.clock = clock })
	installManualClockForTestEngine(eng, clock)
	pass := func() {
		t.Helper()
		clock.Advance(time.Minute)
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
	}
	pass()
	syncfixture.WriteLocalFile(t, syncRoot, "mine.txt", "mine\n")
	loseCreates.Store(true)
	pass()
	loseCreates.Store(false)

	remote.deleteAt(t, "theirs.txt")
	remote.addFile(t, "item-anew", "root", "theirs.txt", "made anew\n")
	loseReads.Store(true)
	pass()
	loseReads.Store(false)
	pass()
	pass()

	want := map[string]string{"mine.txt": "mine\n", "theirs.txt": "made anew\n"}
	assert.Equal(t, want, remote.tree())
	assert.Equal(t, want, harnessLocalTree(t, syncRoot))
	assert.Equal(t, 1, remote.fullDeltaCount(), "no full listing was needed")
}

// Validates: R-5.6.15
//
// The process dies after it made the empty item of a new file, and before the
// next sync somebody renames or moves that item on OneDrive, or a folder above
// it. It is still the user's file: its content goes into it at its new place,
// and no empty file is left there, nor made here.
func TestRunOnce_PlaceholderMovedOnlineBeforeItWasFilledIsStillTheFile(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		move func(remote *moveScenarioRemote, placeholder string)
		// deleted is whether the user also deleted the file here.
		deleted bool
		want    map[string]string
	}{
		{
			name: "renamed",
			move: func(remote *moveScenarioRemote, placeholder string) {
				remote.move(placeholder, "item-docs", "plan.txt")
			},
			want: map[string]string{"docs": "/", "docs/plan.txt": "my words\n", "keep.txt": "keep\n"},
		},
		{
			name: "moved to another folder",
			move: func(remote *moveScenarioRemote, placeholder string) { remote.move(placeholder, "root", "doc.txt") },
			want: map[string]string{"docs": "/", "doc.txt": "my words\n", "keep.txt": "keep\n"},
		},
		{
			name: "its folder renamed",
			move: func(remote *moveScenarioRemote, _ string) { remote.move("item-docs", "root", "papers") },
			want: map[string]string{"papers": "/", "papers/doc.txt": "my words\n", "keep.txt": "keep\n"},
		},
		{
			name:    "its folder renamed, the file deleted here",
			move:    func(remote *moveScenarioRemote, _ string) { remote.move("item-docs", "root", "papers") },
			deleted: true,
			want:    map[string]string{"papers": "/", "keep.txt": "keep\n"},
		},
		{
			// Nothing was ever in it but what sync had yet to upload, so it is
			// not a file somebody renamed: the empty leftover goes too.
			name: "renamed, the file deleted here",
			move: func(remote *moveScenarioRemote, placeholder string) {
				remote.move(placeholder, "item-docs", "plan.txt")
			},
			deleted: true,
			want:    map[string]string{"docs": "/", "keep.txt": "keep\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-docs", "root", "docs")
			remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
			eng, syncRoot := newTestEngine(t, remote.client(t))
			runScenarioPass(t, eng)

			local := filepath.Join(syncRoot, "docs", "doc.txt")
			require.NoError(t, os.WriteFile(local, []byte("my words\n"), 0o600))
			remote.mu.Lock()
			remote.interruptCreates = true
			remote.mu.Unlock()
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			placeholder, found := remote.itemAt("docs/doc.txt")
			require.True(t, found)

			remote.mu.Lock()
			remote.interruptCreates = false
			remote.mu.Unlock()
			tc.move(remote, placeholder.ID)
			if tc.deleted {
				require.NoError(t, os.Remove(local))
			}
			expireRetryWork(t, eng)
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)

			assert.Equal(t, tc.want, remote.tree())
			assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot))
			requireScenarioQuietPlan(t, eng)
		})
	}
}

// Validates: R-5.6.15, R-2.17.6
//
// A folder is deleted or renamed on OneDrive while something made in it is on
// its way there. What was made is where its folder is: gone with a deleted one,
// in the renamed one otherwise.
func TestRunOnce_ACreateWhoseFolderChangedBeforeItsResultWasSavedIsWhereItsFolderIs(t *testing.T) {
	t.Parallel()

	makeFile := func(t *testing.T, docs string) {
		t.Helper()
		require.NoError(t, os.WriteFile(filepath.Join(docs, "new"), []byte("new\n"), 0o600))
	}
	makeFolder := func(t *testing.T, docs string) {
		t.Helper()
		require.NoError(t, os.Mkdir(filepath.Join(docs, "new"), 0o700))
	}
	for _, tc := range []struct {
		name    string
		make    func(t *testing.T, docs string)
		renamed bool
		want    map[string]string
	}{
		{name: "file, folder deleted", make: makeFile, want: map[string]string{"keep.txt": "keep\n"}},
		{name: "folder, folder deleted", make: makeFolder, want: map[string]string{"keep.txt": "keep\n"}},
		{
			name: "file, folder renamed", make: makeFile, renamed: true,
			want: map[string]string{"papers": "/", "papers/new": "new\n", "keep.txt": "keep\n"},
		},
		{
			name: "folder, folder renamed", make: makeFolder, renamed: true,
			want: map[string]string{"papers": "/", "papers/new": "/", "keep.txt": "keep\n"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			driveID := driveid.New(syncfixture.EngineTestDriveID)
			remote := newMoveScenarioRemote(driveID)
			remote.addFolder("item-docs", "root", "docs")
			remote.addFile(t, "item-keep", "root", "keep.txt", "keep\n")
			client := remote.client(t)
			eng, syncRoot := newTestEngine(t, client)
			docsChanges := func() {
				if tc.renamed {
					remote.move("item-docs", "root", "papers")
				} else {
					remote.deleteRemotely("item-docs")
				}
			}
			upload, createFolder := client.UploadCreatingFn, client.CreateFolderFn
			client.UploadCreatingFn = func(
				ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
			) (*graph.Item, error) {
				defer docsChanges()
				return upload(ctx, parentID, name, content, size, onCreated)
			}
			client.CreateFolderFn = func(ctx context.Context, driveID driveid.ID, parentID, name string) (*graph.Item, error) {
				defer docsChanges()
				return createFolder(ctx, driveID, parentID, name)
			}
			runScenarioPass(t, eng)

			tc.make(t, filepath.Join(syncRoot, "docs"))
			runScenarioPass(t, eng)
			runScenarioPass(t, eng)

			assert.Equal(t, tc.want, remote.tree())
			assert.Equal(t, tc.want, harnessLocalTree(t, syncRoot))
			requireScenarioQuietPlan(t, eng)
		})
	}
}
