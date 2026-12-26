package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// assertNothingGoneOnOneDrive is what every release has to keep, whatever cuts
// it and whatever follows: no request deletes or moves an item there, and what
// was there still is.
func assertNothingGoneOnOneDrive(t *testing.T, remote *moveScenarioRemote) {
	t.Helper()

	assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
	assert.Empty(t, remote.moves, "nothing is moved on OneDrive")
	tree := remote.tree()
	for _, path := range []string{releaseSyncedFolder, "Docs/sub", releaseFileA, releaseFileB, releaseFileTop} {
		assert.Contains(t, tree, path)
	}
}

// newPartlyReleased is a removed shared folder whose release removed
// Docs/sub/b.txt and stopped at Docs/a.txt, whose content changed unseen.
func newPartlyReleased(t *testing.T) (*moveScenarioRemote, *testEngine, string) {
	t.Helper()

	remote, eng, syncRoot := newReleaseScenario(t, nil)
	settleReleaseScenario(t, eng)
	changeContentUnseen(t, eng, syncRoot, releaseFileA, "A\n")
	require.True(t, runReleaseDrain(t, eng).LocalTreeHolds().Any())
	require.Equal(t, []string{releaseFileA, releaseFileTop}, releaseLocalFiles(t, syncRoot))

	return remote, eng, syncRoot
}

// Validates: R-2.4.8
//
// Once a release has begun, a synced file that is missing here was let go,
// whoever removed it: the next drain does not delete it on OneDrive. What was
// changed here still goes up.
func TestRunOnce_ADeleteHereAfterAReleaseBeganIsNotSentToOneDrive(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := newPartlyReleased(t)
	require.NoError(t, os.Remove(filepath.Join(syncRoot, releaseFileTop)))

	report := runReleaseDrain(t, eng)

	assertNothingGoneOnOneDrive(t, remote)
	assert.Equal(t, "A\n", remote.tree()[releaseFileA], "the change here goes up")
	assert.Zero(t, report.Downloads)
	assert.False(t, report.LocalTreeHolds().Any(), "%+v", report.LocalTreeHolds())
	assert.Empty(t, releaseRootEntries(t, syncRoot))
}

// Validates: R-2.4.8
//
// A shared folder that is shared again after its release began gets back what is
// missing here, whoever removed it, in a one-shot sync and in a watch. From then
// on a delete here is a delete again.
func TestSync_ASharedFolderSharedAgainAfterItsReleaseBeganGetsItsFilesBack(t *testing.T) {
	t.Parallel()

	for _, watch := range []bool{false, true} {
		t.Run(fmt.Sprintf("watch=%t", watch), func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := newPartlyReleased(t)
			require.NoError(t, os.Remove(filepath.Join(syncRoot, releaseFileTop)))

			if watch {
				cancel, done := runWatchInBackground(t, eng, syncdomain.SyncBidirectional, quietWatchOptions())
				require.Eventually(t, func() bool {
					_, topErr := os.Stat(filepath.Join(syncRoot, releaseFileTop))
					_, subErr := os.Stat(filepath.Join(syncRoot, filepath.FromSlash(releaseFileB)))
					return topErr == nil && subErr == nil && remote.tree()[releaseFileA] == "A\n" || len(remoteDeletes(remote)) > 0
				}, synctest.EventWait, time.Millisecond)
				cancel()
				require.NoError(t, <-done)
			} else {
				runScenarioPass(t, eng)
			}

			assertNothingGoneOnOneDrive(t, remote)
			assert.Equal(t, []string{releaseFileA, releaseFileB, releaseFileTop}, releaseLocalFiles(t, syncRoot))
			assert.Equal(t, "A\n", remote.tree()[releaseFileA], "the change here goes up")

			require.NoError(t, os.Remove(filepath.Join(syncRoot, releaseFileTop)))
			runScenarioPass(t, eng)
			assert.Equal(t, []string{"item-top"}, remoteDeletes(remote), "the user's delete of a shared file")
		})
	}
}

func remoteDeletes(remote *moveScenarioRemote) []string {
	remote.mu.Lock()
	defer remote.mu.Unlock()

	return slices.Clone(remote.deletes)
}

// Validates: R-2.4.8, R-6.5.2
//
// Killed after any single removal, or as the removal is recorded, with the last
// log pages of the store kept or lost, a release never deletes or moves anything
// on OneDrive: not when the drain resumes, not when the user deletes the rest
// before it does, not when there are files sync never saw, and not when the folder
// is shared again instead, which brings every file back. The first record is not
// committed yet when it is cut: that kill is between the mark and the first removal.
func TestRunOnce_AReleaseKilledAtAnyRemovalTakesNothingFromOneDrive(t *testing.T) {
	t.Parallel()

	for point, removals := range map[string]int{
		syncdomain.CrashPointLocalDeleteDone: 3, // a folder's removal has none
		syncdomain.CrashPointCommitOutcome:   releaseSyncedRows,
	} {
		for occurrence := 1; occurrence <= removals; occurrence++ {
			for _, lostWAL := range []bool{false, true} {
				for _, then := range []string{"resumed", "rest deleted", "unseen files", "shared again"} {
					t.Run(fmt.Sprintf("%s/%d/%s", crashCaseName(point, lostWAL), occurrence, then), func(t *testing.T) {
						t.Parallel()

						capture, recovered := crashDuringRelease(t, point, occurrence, lostWAL)
						assertNothingGoneOnOneDrive(t, capture.remote)

						assertReleaseKilledTakesNothing(t, recovered, then)
					})
				}
			}
		}
	}
}

func assertReleaseKilledTakesNothing(t *testing.T, recovered *syncHarness, then string) {
	t.Helper()

	files := []string{releaseFileA, releaseFileB, releaseFileTop}
	if then == "shared again" {
		runScenarioPass(t, recovered.eng)
		assertNothingGoneOnOneDrive(t, recovered.remote)
		assert.Equal(t, files, releaseLocalFiles(t, recovered.syncRoot))

		return
	}
	if then == "rest deleted" {
		for _, file := range releaseLocalFiles(t, recovered.syncRoot) {
			require.NoError(t, os.Remove(filepath.Join(recovered.syncRoot, filepath.FromSlash(file))))
		}
	}
	link := filepath.Join(recovered.syncRoot, "link")
	unseen := then == "unseen files"
	if unseen {
		syncfixture.WriteLocalFile(t, recovered.syncRoot, "Docs/unseen.txt", "unseen\n")
		require.NoError(t, os.Symlink("nowhere", link))
	}
	report := runReleaseDrain(t, recovered.eng)
	assertNothingGoneOnOneDrive(t, recovered.remote)
	assert.Zero(t, report.Downloads, "nothing let go is downloaded back")
	if unseen {
		assert.Equal(t, "unseen\n", recovered.remote.tree()["Docs/unseen.txt"], "a new file goes up")
		assert.True(t, report.LocalTreeHolds().Any(), "what sync does not sync holds the tree")
		require.NoError(t, os.Remove(link), "it is still here")
		report = runReleaseDrain(t, recovered.eng)
		assertNothingGoneOnOneDrive(t, recovered.remote)
	}
	assert.False(t, report.LocalTreeHolds().Any(), "%+v", report.LocalTreeHolds())
	assert.Empty(t, releaseRootEntries(t, recovered.syncRoot))
	assert.Empty(t, releaseSyncedPaths(t, recovered.eng))
}

// Validates: R-2.4.8, R-6.5.2
//
// A file the user puts at the name of one that a killed release had removed is a
// new file, not an edit of the shared one, which sync removed here and not the
// user: both are kept, also when the last log pages of the store are lost.
func TestRunOnce_AFilePutWhereAKilledReleaseRemovedOneDoesNotReplaceTheSharedOne(t *testing.T) {
	t.Parallel()

	const put = "another file of the user\n"
	removed := []string{releaseFileB, releaseFileA, releaseFileTop} // in the order of the release
	for i := range removed {
		for _, lostWAL := range []bool{false, true} {
			for _, sharedAgain := range []bool{false, true} {
				name := crashCaseName(syncdomain.CrashPointLocalDeleteDone, lostWAL)
				t.Run(fmt.Sprintf("%s/%d/shared again=%t", name, i+1, sharedAgain), func(t *testing.T) {
					t.Parallel()

					_, recovered := crashDuringRelease(t, syncdomain.CrashPointLocalDeleteDone, i+1, lostWAL)
					shared := recovered.remote.tree()
					for _, file := range removed[:i+1] {
						require.NoFileExists(t, filepath.Join(recovered.syncRoot, filepath.FromSlash(file)))
						syncfixture.WriteLocalFile(t, recovered.syncRoot, file, put)
					}

					if sharedAgain {
						runScenarioPass(t, recovered.eng)
					} else {
						runReleaseDrain(t, recovered.eng)
					}

					assertNothingGoneOnOneDrive(t, recovered.remote)
					after := recovered.remote.tree()
					for path, content := range shared {
						assert.Equal(t, content, after[path], "%s is as it was", path)
						delete(after, path)
					}
					assert.Len(t, after, i+1, "each file the user put there goes up beside the shared one")
					for path, content := range after {
						assert.Equal(t, put, content, path)
					}
				})
			}
		}
	}
}

// Validates: R-2.4.8
//
// What the user does here between two removals of a release is not lost and takes
// nothing from OneDrive: a changed file and a new one go up in a later drain, or
// stay here when the shared folder can no longer be read, and a deleted file
// stays on OneDrive.
func TestRunOnce_WhatTheUserDoesDuringAReleaseIsNeitherLostNorSentAsADelete(t *testing.T) {
	t.Parallel()

	const edited, added = "edited during the release\n", "new during the release\n"
	for _, unreadable := range []bool{false, true} {
		for removal := range int32(2) {
			t.Run(fmt.Sprintf("unreadable=%t/after removal %d", unreadable, removal+1), func(t *testing.T) {
				t.Parallel()

				remote := newReleaseRemote(t)
				var denied atomic.Bool
				eng, syncRoot := newTestEngine(t, releaseDeniedClient(t, remote, &denied))
				runScenarioPass(t, eng)
				denied.Store(unreadable)
				var seen atomic.Int32
				eng.armCrash(func(point string) error {
					if point == syncdomain.CrashPointLocalDeleteDone && seen.Add(1) == removal+1 {
						syncfixture.WriteLocalFile(t, syncRoot, "Docs/new.txt", added)
						syncfixture.WriteLocalFile(t, syncRoot, releaseFileTop, edited)
						if removal == 0 {
							assert.NoError(t, os.Remove(filepath.Join(syncRoot, filepath.FromSlash(releaseFileA))))
						}
					}
					return nil
				})

				report := runReleaseDrain(t, eng)
				require.Greater(t, seen.Load(), removal, "the user acts during the release")
				assertNothingGoneOnOneDrive(t, remote)
				assert.True(t, report.LocalTreeHolds().Any(), "what the user did holds the tree")
				report = runReleaseDrain(t, eng)
				assertNothingGoneOnOneDrive(t, remote)

				if unreadable {
					assert.Equal(t, []string{"Docs/new.txt", releaseFileTop}, releaseLocalFiles(t, syncRoot), "they stay here")
					assert.Equal(t, 2, report.LocalTreeHolds().KeptNotUploaded.Count)

					return
				}
				assert.Equal(t, edited, remote.tree()[releaseFileTop])
				assert.Equal(t, added, remote.tree()["Docs/new.txt"])
				assert.False(t, report.LocalTreeHolds().Any(), "%+v", report.LocalTreeHolds())
				assert.Empty(t, releaseRootEntries(t, syncRoot))
			})
		}
	}
}

// Validates: R-2.4.8, R-2.5.9
//
// Once a final drain came to its release, what the user deletes here is not
// deleted on OneDrive, also when the release found something it keeps and so
// removed nothing. Nor does an older version's store that was cut in the middle of
// a release, which is rebuilt, plan such a delete: neither for what was deleted
// before the first drain after the upgrade nor for what is after it.
func TestRunOnce_ADeleteHereAfterAReleaseKeptTheTreeIsNotSentToOneDrive(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name                    string
		upgraded, deletedBefore bool
	}{
		{name: "same version"},
		{name: "upgraded", upgraded: true},
		{name: "upgraded, a file deleted before the first drain", upgraded: true, deletedBefore: true},
	} {
		for _, sharedAgain := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/shared again=%t", tc.name, sharedAgain), func(t *testing.T) {
				t.Parallel()

				remote, eng, syncRoot := newReleaseScenario(t, nil)
				remove := func(path string) {
					require.NoError(t, os.Remove(filepath.Join(syncRoot, filepath.FromSlash(path))))
				}
				if tc.upgraded {
					settleReleaseScenario(t, eng)
					changeContentUnseen(t, eng, syncRoot, releaseFileA, "A\n")
					runReleaseDrain(t, eng)
					syncfixture.WriteLocalFile(t, syncRoot, releaseFileA, "a\n") // as it is on OneDrive
					require.NoError(t, eng.Close(t.Context()))
					stampStoreGeneration(t, filepath.Join(filepath.Dir(syncRoot), crashTestDBName), 43)
					eng, _ = newTestEngineInDir(t, t.Context(), remote.client(t), filepath.Dir(syncRoot))
				}
				if tc.deletedBefore {
					remove(releaseFileA)
				}
				link := filepath.Join(syncRoot, "link") // which sync does not sync
				require.NoError(t, os.Symlink("nowhere", link))
				require.True(t, runReleaseDrain(t, eng).LocalTreeHolds().Any())
				remove(releaseFileTop)
				if !tc.deletedBefore {
					remove(releaseFileA)
				}

				if sharedAgain {
					runScenarioPass(t, eng)
					assertNothingGoneOnOneDrive(t, remote)
					assert.Equal(t, []string{releaseFileA, releaseFileB, releaseFileTop}, releaseLocalFiles(t, syncRoot))

					return
				}
				require.True(t, runReleaseDrain(t, eng).LocalTreeHolds().Any())
				assertNothingGoneOnOneDrive(t, remote)
				require.NoError(t, os.Remove(link))
				assert.False(t, runReleaseDrain(t, eng).LocalTreeHolds().Any())
				assertNothingGoneOnOneDrive(t, remote)
				assert.Empty(t, releaseRootEntries(t, syncRoot))
			})
		}
	}
}

// Validates: R-2.4.8
//
// Where the user puts things here once a release began changes nothing on
// OneDrive: a file or folder moved is new there and the one it was stays. No
// content is lost, and the tree leaves.
func TestRunOnce_AMoveHereAfterAReleaseBeganMovesNothingOnOneDrive(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct{ name, from, to, uploaded string }{
		{name: "file", from: releaseFileTop, to: "elsewhere.txt", uploaded: "elsewhere.txt"},
		{name: "folder", from: releaseSyncedFolder, to: "Papers", uploaded: "Papers/a.txt"},
		{name: "into another folder", from: releaseFileTop, to: "Docs/moved.txt", uploaded: "Docs/moved.txt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := newPartlyReleased(t)
			at := func(path string) string { return filepath.Join(syncRoot, filepath.FromSlash(path)) }
			require.NoError(t, os.Rename(at(tc.from), at(tc.to)))

			runReleaseDrain(t, eng)
			report := runReleaseDrain(t, eng)

			assertNothingGoneOnOneDrive(t, remote)
			assert.Contains(t, remote.tree(), tc.uploaded)
			assert.False(t, report.LocalTreeHolds().Any(), "%+v", report.LocalTreeHolds())
			assert.Empty(t, releaseRootEntries(t, syncRoot))
		})
	}
}
