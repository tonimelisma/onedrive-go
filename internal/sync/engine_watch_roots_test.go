package sync

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// listedRoot is the synced root of a watch, a drive's or a shared folder's,
// whose change list answer gives.
type listedRoot struct {
	answer func(position string) ([]graph.Item, string, error)
	// asked are the positions asked for, a repeated one once.
	asked []string
	// relisted is when everything was asked for.
	relisted []time.Time
}

const (
	listedRootID = "listed-root"

	savedBefore = "p0"
	firstAfter  = "p1"
	secondAfter = "p2"
)

func (r *listedRoot) list(position string) ([]graph.Item, string, error) {
	if len(r.asked) == 0 || r.asked[len(r.asked)-1] != position {
		r.asked = append(r.asked, position)
		if position == "" {
			r.relisted = append(r.relisted, time.Now())
		}
	}

	return r.answer(position)
}

// watchedRootForTest is a run about to watch r, a shared folder or a drive,
// from the position savedBefore.
func watchedRootForTest(t *testing.T, r *listedRoot, sharedFolder bool) (*testEngine, *engineFlow) {
	t.Helper()

	eng, _ := oneShotRootForTest(t, r, sharedFolder, "")
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	noteChangesForTest(rt)

	return eng, rt
}

// oneShotRootForTest is an engine whose synced root is r, a shared folder or a
// drive, with the position savedBefore and no full check due. Every download
// gives content.
func oneShotRootForTest(t *testing.T, r *listedRoot, sharedFolder bool, content string) (eng *testEngine, syncRoot string) {
	t.Helper()

	mock := &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, driveID driveid.ID, position string) (*graph.DeltaPage, error) {
			items, next, err := r.list(position)
			if err != nil {
				return nil, err
			}
			root := graph.Item{ID: listedRootID, IsRoot: true, DriveID: driveID}

			return syncfixture.DeltaPageWithItems(append([]graph.Item{root}, items...), next), nil
		},
		FolderDeltaFn: func(_ context.Context, _ driveid.ID, _, position string) ([]graph.Item, string, error) {
			return r.list(position)
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := io.WriteString(w, content)
			return int64(n), err
		},
	}
	eng, syncRoot = newTestEngineInDirWith(t, t.Context(), mock, t.TempDir(), func(inputs *engineInputs) {
		if sharedFolder {
			inputs.RemoteRootItemID = listedRootID
			inputs.RemoteRootDeltaCapable = true
		}
	})
	require.NoError(t, syncstoretest.CommitObservation(t.Context(), eng.store, nil, savedBefore, eng.driveID))
	require.NoError(t, eng.store.UpdateObservationStateForTest(t.Context(), func(state *syncdomain.ObservationState) {
		state.NextFullRemoteRefreshAt = time.Now().Add(syncdomain.FullRemoteRefreshInterval).UnixNano()
	}))

	return eng, syncRoot
}

// watchRootForTest watches rt's root for d and saves what the polls hand over,
// as the loop does.
func watchRootForTest(t *testing.T, rt *engineFlow, d time.Duration) {
	t.Helper()

	ctx, cancel := context.WithTimeout(t.Context(), d)
	defer cancel()
	batches, errs := make(chan syncobserve.RemoteObservationBatch), make(chan error, 1)
	rt.startPrimaryRootWatch(ctx, batches, errs, 5*time.Minute)
	for batch := range batches {
		require.NoError(t, rt.applyPoll(t.Context(), &batch))
	}
	require.NoError(t, <-errs)
}

// A shared folder and a drive are watched alike: from the position that is
// saved, which moves on with every window that said something, and which is
// given up for a listing of everything once OneDrive cannot continue it.
//
// Validates: R-2.15.2, R-2.15.3, R-2.8.4
func TestWatch_VirtualTime_ADriveAndASharedFolderAreWatchedAlike(t *testing.T) {
	t.Parallel()

	file := func(id string) []graph.Item {
		return []graph.Item{{ID: id, Name: id, ParentID: listedRootID, Size: 1, ETag: `"1"`}}
	}
	refuse := func(refusal error) func(string) ([]graph.Item, string, error) {
		return func(position string) ([]graph.Item, string, error) {
			switch position {
			case savedBefore:
				return nil, "", refusal
			case "":
				return file("a.txt"), firstAfter, nil
			default:
				return nil, position, nil
			}
		}
	}
	for _, tc := range []struct {
		name   string
		answer func(string) ([]graph.Item, string, error)
		asked  []string
		saved  string
		// after is how long the position was tried before everything was listed.
		after time.Duration
	}{
		{
			name:   "nothing changes",
			answer: func(string) ([]graph.Item, string, error) { return nil, "newer", nil },
			asked:  []string{savedBefore}, saved: savedBefore,
		},
		{
			name: "items change",
			answer: func(position string) ([]graph.Item, string, error) {
				switch position {
				case savedBefore:
					return file("a.txt"), firstAfter, nil
				case firstAfter:
					return file("b.txt"), secondAfter, nil
				default:
					return nil, position, nil
				}
			},
			asked: []string{savedBefore, firstAfter, secondAfter}, saved: secondAfter,
		},
		{
			name:   "the position expired",
			answer: refuse(syncfixture.DeltaGone("resyncChangesApplyDifferences")),
			asked:  []string{savedBefore, "", firstAfter}, saved: firstAfter,
		},
		{
			name:   "the position is refused",
			answer: refuse(syncfixture.GraphStatusError(http.StatusBadRequest, graph.ErrBadRequest)),
			asked:  []string{savedBefore, "", firstAfter}, saved: firstAfter,
		},
		{
			name:   "the position fails for hours",
			answer: refuse(syncfixture.GraphStatusError(http.StatusInternalServerError, graph.ErrServerError)),
			asked:  []string{savedBefore, "", firstAfter}, saved: firstAfter, after: 6 * time.Hour,
		},
	} {
		for kind, sharedFolder := range map[string]bool{"drive": false, "shared folder": true} {
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				t.Parallel()

				syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
					start := time.Now()
					r := &listedRoot{answer: tc.answer}
					eng, rt := watchedRootForTest(t, r, sharedFolder)

					watchRootForTest(t, rt, 7*time.Hour)

					assert.Equal(t, tc.asked, r.asked)
					state, err := eng.store.ReadObservationState(t.Context())
					require.NoError(t, err)
					assert.Equal(t, tc.saved, state.Cursor)
					for _, at := range r.relisted {
						assert.InDelta(t, tc.after, at.Sub(start), float64(10*time.Minute))
						assert.Equal(t, syncdomain.StoredTimeNano(at.Add(syncdomain.FullRemoteRefreshInterval)), state.NextFullRemoteRefreshAt)
					}
				})
			})
		}
	}
}

// A root that OneDrive does not let be read is an issue the user is shown until
// it can be read again, and its saved position stays.
//
// Validates: R-2.15.2, R-2.10.4
func TestWatch_VirtualTime_ARootThatMayNotBeReadIsAnIssueUntilItMay(t *testing.T) {
	t.Parallel()

	for kind, sharedFolder := range map[string]bool{"drive": false, "shared folder": true} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()

			syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
				refusal := syncfixture.GraphStatusError(http.StatusForbidden, graph.ErrForbidden)
				r := &listedRoot{answer: func(position string) ([]graph.Item, string, error) { return nil, position, refusal }}
				eng, rt := watchedRootForTest(t, r, sharedFolder)
				issues := func() []syncdomain.IssueType {
					rows, err := eng.store.ListObservationIssues(t.Context())
					require.NoError(t, err)
					var types []syncdomain.IssueType
					for i := range rows {
						types = append(types, rows[i].IssueType)
					}

					return types
				}

				watchRootForTest(t, rt, 20*time.Minute)
				assert.Equal(t, []syncdomain.IssueType{syncdomain.IssueRemoteReadDenied}, issues())

				refusal = nil
				watchRootForTest(t, rt, 20*time.Minute)
				assert.Empty(t, issues())
				assert.Equal(t, []string{savedBefore}, r.asked)
			})
		})
	}
}

// A run that ends after it saved what changed on OneDrive has saved the position
// after it too: the next run goes on from there, and downloads what the one
// before only heard of.
//
// Validates: R-2.15.2, R-2.8.3
func TestRunOnce_ARunThatEndsAfterItsListingGoesOnFromIt(t *testing.T) {
	t.Parallel()

	for name, sharedFolder := range map[string]bool{"a drive": false, "a shared folder": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			const content = "from OneDrive"
			root := &listedRoot{}
			root.answer = func(position string) ([]graph.Item, string, error) {
				if position != savedBefore {
					return nil, secondAfter, nil
				}

				return []graph.Item{{
					ID: "new", Name: "new.txt", ParentID: listedRootID, DriveID: driveid.New(syncfixture.EngineTestDriveID),
					Size: int64(len(content)), QuickXorHash: syncfixture.HashContentQuickXor(t, content),
				}}, firstAfter, nil
			}
			eng, syncRoot := oneShotRootForTest(t, root, sharedFolder, content)
			ctx, stop := context.WithCancel(t.Context())
			eng.listeners.Progress = func(p Progress) {
				if p.Kind == ProgressCheckingLocal {
					stop()
				}
			}
			_, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
			require.ErrorIs(t, err, context.Canceled)
			require.NoFileExists(t, filepath.Join(syncRoot, "new.txt"))

			eng.listeners.Progress = nil
			_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			assert.Equal(t, []string{savedBefore, firstAfter}, root.asked)
			assert.FileExists(t, filepath.Join(syncRoot, "new.txt"))
		})
	}
}
