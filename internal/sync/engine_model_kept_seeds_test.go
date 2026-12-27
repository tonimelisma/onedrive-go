package sync

import (
	"strconv"
	"testing"
)

// keptSeeds is a group of model seeds that once failed for one reason.
type keptSeeds struct {
	why   string
	opts  modelOptions
	seeds []uint64
}

// engineKeptSeeds holds every engine model seed kept as a regression test.
//
// A course that runs through names differing in case only is another one where
// the filesystem folds case, and one that passes on macOS can fail on Linux: a
// seed belongs here once it passes on both.
func engineKeptSeeds() []keptSeeds {
	crashes := modelOptions{crashes: true}

	return []keptSeeds{
		{
			// A hard link was synced as a file of its own, its name removed
			// here with its folder, and OneDrive renamed the link's folders
			// in case only. The inode at the other name was read as the link
			// moved there, and the other file was deleted on OneDrive
			// (LI-20261128-01,
			// TestRunOnce_AHardLinkDeletedHereAndMovedOnOneDriveLeavesTheOtherNameInPlace).
			why:   "a hard link whose name went here",
			seeds: []uint64{328009},
		},
		{
			// 360544: the store refused the re-key of a folder below which
			// an item made again on OneDrive was already synced.
			//
			// 360174: a folder made again here in another case waited for
			// the delete of the synced one, into which OneDrive had moved a
			// file (TestRunOnce_FolderMadeAgainHereInAnotherCaseIsRenamedOnOneDrive).
			why:   "one action failed on every sync",
			seeds: []uint64{360174, 360544},
		},
		{
			// Both sides moved, deleted or renamed the same things
			// (LI-20261221-02).
			why: "a sync that never settled, or left the sides different",
			seeds: []uint64{
				700169, 700591, 700905, 700933, 700981, 701033, 701099, 701311, 701477,
				810114, 810329, 810515, 810567, 810695, 811251, 811277, 811780, 812192,
			},
		},
		{
			// 350007 lost the store's record of a swap it had written here,
			// and the synced state then named the two items the other way round
			// (TestRunOnce_ASwapAlreadyWrittenHereIsRecorded). In 360159 a
			// lost record left OneDrive's edit written here, and it was
			// downloaded over the user's hard link of the old file
			// (TestRunOnce_TheUsersNameForAFileALostRecordReplacedIsKept). In
			// the others the user linked or renamed the empty item a lost WAL
			// leaves of a create, which the run took for a stray
			// (syncHarness.allowCopiedPlaceholders) (LI-20261220-01).
			why:   "a crash lost the record of finished work",
			opts:  crashes,
			seeds: []uint64{334011, 336002, 342003, 350005, 350007, 360124, 360159, 360367, 700711, 810049, 810476, 810797, 812304},
		},
		{
			// The pass moved the folder holding a case variant the model's
			// user made to where OneDrive has it; the model looked for the
			// file only where it made it.
			why:   "the model looked for a case variant where it made it",
			seeds: []uint64{4400174},
		},
		{
			why:   "the model looked for a case variant where it made it, with crashes",
			opts:  crashes,
			seeds: []uint64{4400174},
		},
		{
			why:   "a sync that never settled after a crash",
			opts:  crashes,
			seeds: []uint64{701330, 811800, 812218},
		},
		{
			// The run's own edit named an OneDrive entry that was gone.
			why:  "the model's user edited what was no longer there",
			opts: crashes,
			seeds: []uint64{
				700384, 700461, 700812, 701002, 701165, 701390, 810453, 810675,
				810709, 810787, 810867, 810974, 811180, 811713, 812119, 812207,
			},
		},
		{
			// What the look had seen at a deleted file's path here was taken
			// on every pass for the deleted file back again, and the delete on
			// OneDrive never ran.
			why:   "a delete on OneDrive refused for what stands at its path here",
			opts:  crashes,
			seeds: []uint64{9000396},
		},
		{
			// A delete on OneDrive worked and its answer was lost. The next
			// sync read there that the item was gone and took it out of the
			// store, while the run's copy of the synced state still had it
			// (TestLoad_FollowsEveryWriteToTheItems).
			why:   "a run's copy of the synced state had an item that was gone",
			opts:  chaosRunOptions(),
			seeds: []uint64{870013},
		},
	}
}

// Validates: R-2.3.1, R-2.17.1, R-2.17.6, R-2.17.8, R-6.5.1, R-6.5.2, R-6.10.25
//
// Every kept seed converges. A kept seed is a known regression and costs a
// fraction of a second, so it runs in the short tier: a pull request that adds
// or breaks one fails on Linux before it merges (TestKeptSeedsRunInTheShortTier).
func TestModel_KeptSeedsConverge(t *testing.T) {
	t.Parallel()

	for _, group := range engineKeptSeeds() {
		t.Run(group.why, func(t *testing.T) {
			t.Parallel()
			for _, seed := range group.seeds {
				t.Run("seed="+strconv.FormatUint(seed, 10), func(t *testing.T) {
					t.Parallel()
					runModelScenarioWith(t, seed, group.opts)
				})
			}
		})
	}
}
