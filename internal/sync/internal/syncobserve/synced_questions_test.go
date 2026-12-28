package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// askedState is a synced state that has something happen before each answer, which can be
// that there is none.
type askedState struct {
	SyncedState

	onAsk func(question string) error
}

func (s *askedState) SyncedIn(ctx context.Context, path string) ([]syncdomain.SyncedEntry, error) {
	if err := s.onAsk("in " + path); err != nil {
		return nil, err
	}

	return s.SyncedState.SyncedIn(ctx, path) //nolint:wrapcheck // the state's own answer
}

func (s *askedState) SyncedAt(ctx context.Context, path string) (*syncdomain.SyncedEntry, error) {
	if err := s.onAsk("at " + path); err != nil {
		return nil, err
	}

	return s.SyncedState.SyncedAt(ctx, path) //nolint:wrapcheck // the state's own answer
}

func (s *askedState) UnsyncedFolders(ctx context.Context) ([]string, error) {
	if err := s.onAsk("unsynced folders"); err != nil {
		return nil, err
	}

	return s.SyncedState.UnsyncedFolders(ctx) //nolint:wrapcheck // the state's own answer
}

func (s *askedState) SyncedWithInode(ctx context.Context, inode uint64) ([]syncdomain.SyncedEntry, error) {
	if err := s.onAsk("with inode"); err != nil {
		return nil, err
	}

	return s.SyncedState.SyncedWithInode(ctx, inode) //nolint:wrapcheck // the state's own answer
}

func (s *askedState) CountSynced(ctx context.Context) (items, folders int, err error) {
	if err := s.onAsk("count"); err != nil {
		return 0, 0, err
	}

	return s.SyncedState.CountSynced(ctx) //nolint:wrapcheck // the state's own answer
}

// asked has the tree observed by one whose questions onAsk hears first.
func (r *racedTree) asked(onAsk func(question string) error) *askedState {
	state := &askedState{SyncedState: syncfixture.NewSyncedSnapshot(r.entries), onAsk: onAsk}
	r.obs = NewLocalObserver(&LocalObserverInputs{Synced: state, Logger: synctest.TestLogger(r.t)})

	return state
}

// Validates: R-2.4.17
//
// A question about the synced state that gets no answer ends the scan, whichever it is:
// taken for "nothing is synced", it would have the scan say of an item that it is new, or
// nothing of one that is missing.
func TestFullScan_AQuestionWithoutAnAnswerEndsIt(t *testing.T) {
	t.Parallel()

	// Here a synced folder is gone with what was in it, and a synced file has a name that
	// sync leaves out, so that a scan has every question, and all but the first twice: once
	// for each time it reads the tree.
	walk := []string{"in ", "in k", "with inode", "unsynced folders", "in gone"}
	questions := slices.Concat([]string{"count"}, walk, walk)
	for i := range len(questions) + 1 {
		t.Run(fmt.Sprint(i, append(questions, "none")[i]), func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a", "gone/f", "k/b")
			r.move("a", "~$a")
			require.NoError(t, os.RemoveAll(filepath.Join(r.root, "gone")))
			var asked []string
			noAnswer := errors.New("the store does not answer")
			r.asked(func(question string) error {
				asked = append(asked, question)
				if len(asked) == i+1 {
					return noAnswer
				}

				return nil
			})

			result, err := r.obs.FullScan(t.Context(), r.tree)

			if i == len(questions) {
				require.NoError(t, err)
				assert.Equal(t, questions, asked, "or a question has no case here")
				return
			}
			require.ErrorIs(t, err, noAnswer)
			assert.Equal(t, questions[:i+1], asked)
			assert.Empty(t, result.Rows)
		})
	}
}

// Validates: R-2.4.17
//
// Sync downloads a file into a folder while a scan is at it, on a disk whose folder times
// are too coarse to show that. The scan asks what is synced in the folder before it reads
// the folder, so it finds the file, and does not take it for one deleted here.
func TestFullScan_WhatSyncAddsWhileAFolderIsReadIsNotGone(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "k/b")
	folder := filepath.Join(r.root, "k")
	var state *askedState
	state = r.asked(func(question string) error {
		if question != "in k" {
			return nil
		}
		was, err := os.Stat(folder)
		require.NoError(t, err)
		syncfixture.WriteTestFile(t, r.root, "k/new", "new")
		require.NoError(t, os.Chtimes(folder, was.ModTime(), was.ModTime()))
		state.SyncedState = syncfixture.NewSyncedSnapshot(append(r.entries,
			&syncdomain.SyncedEntry{Path: "k/new", ItemID: "id new", ItemType: syncdomain.ItemTypeFile}))

		return nil
	})

	result, err := r.obs.FullScan(t.Context(), r.tree)

	require.NoError(t, err)
	assert.NotNil(t, findRow(result.Rows, "k/new"))
}

// Validates: R-2.8.15
//
// A folder can be made beside a hundred thousand items. Its event asks what is synced at
// its path, and not what is in the folder that holds it.
func TestHandleFsEvent_ANewFolderAsksForNothingBesideIt(t *testing.T) {
	t.Parallel()

	r := newRacedTree(t, "k/b", "k/new/f")
	var asked []string
	r.asked(func(question string) error {
		asked = append(asked, question)

		return nil
	})

	handleEvent(t, r.obs, newMockFsWatcher(), r.tree, filepath.Join(r.root, "k", "new"), fsnotify.Create)

	assert.Equal(t, []string{"at k/new", "in k/new"}, asked)
}

// A stop can come while a watch that starts asks how much is synced. That is no reason
// why it cannot watch; a store that does not answer is one.
func TestWatch_AStopWhileItAsksWhatIsSyncedIsNoFailure(t *testing.T) {
	t.Parallel()

	for name, stops := range map[string]bool{"a stop": true, "no answer": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			r := newRacedTree(t, "a")
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			noAnswer := errors.New("the store does not answer")
			r.asked(func(string) error {
				if stops {
					cancel()
				}

				return noAnswer
			})
			r.obs.hooks.WatcherFactory = func() (FsWatcher, error) { return newMockFsWatcher(), nil }

			err := r.obs.Watch(ctx, r.tree)

			if stops {
				assert.NoError(t, err)
			} else {
				assert.ErrorIs(t, err, noAnswer)
			}
		})
	}
}
