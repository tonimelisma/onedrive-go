package multisync

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// everything is all that a preview must leave as it is: each entry of the sync folder and
// of the data directory, and each item on OneDrive. A folder's own time is left out: every
// start of an engine tries out in its sync folder what the disk does with names.
func (s *sharedFolders) everything() []string {
	s.t.Helper()
	var all []string
	for name, dir := range map[string]string{"here": s.at(""), "data": s.cfg.DataDir} {
		root := os.DirFS(dir)
		require.NoError(s.t, fs.WalkDir(root, ".", func(at string, entry fs.DirEntry, err error) error {
			require.NoError(s.t, err)
			info, err := entry.Info()
			require.NoError(s.t, err)
			line := fmt.Sprintf("%s %s %s", name, at, info.Mode())
			if entry.Type().IsRegular() {
				content, readErr := fs.ReadFile(root, at)
				require.NoError(s.t, readErr)
				line += fmt.Sprintf(" %x", sha256.Sum256(content))
				if name == "here" {
					line += fmt.Sprintf(" %d", info.ModTime().UnixNano())
				}
			}
			all = append(all, line)

			return nil
		}))
	}
	s.cloud.edit(func() {
		for id, item := range s.cloud.items {
			all = append(all, fmt.Sprintf("OneDrive %s %+v", id, *item))
		}
	})
	slices.Sort(all)

	return all
}

// preview is a preview of the next sync, which must change nothing: what it says that the
// sync does, and the report of each drive, by name.
func (s *sharedFolders) preview() (told []string, reports map[string]*syncengine.Report) {
	s.t.Helper()
	before := s.everything()
	planned, reports := s.syncTold(syncengine.RunOptions{DryRun: true})
	s.isAsBefore(before)
	for _, line := range planned {
		does, isPlanned := strings.CutSuffix(line, " (planned)")
		assert.True(s.t, isPlanned, "said as done: %s", line)
		told = append(told, does)
	}

	return told, reports
}

// isAsBefore asserts that everything is as it was, and names what is not.
func (s *sharedFolders) isAsBefore(before []string) {
	s.t.Helper()
	now := s.everything()
	was := slices.DeleteFunc(slices.Clone(before), func(line string) bool { return slices.Contains(now, line) })
	is := slices.DeleteFunc(now, func(line string) bool { return slices.Contains(before, line) })
	assert.Empty(s.t, was, "changed or gone")
	assert.Empty(s.t, is, "changed or new")
}

// counted is what a report counts of each kind of file action, and of the deletes it holds.
func counted(r *syncengine.Report) map[string]int {
	counts := map[string]int{
		"folders made": r.FolderCreates, "moves": r.Moves, "downloads": r.Downloads, "uploads": r.Uploads,
		"deletes here": r.LocalDeletes, "deletes on OneDrive": r.RemoteDeletes, "conflict copies": r.ConflictCopies,
		"held here": r.HeldLocalDeletes, "held on OneDrive": r.HeldRemoteDeletes,
	}
	maps.DeleteFunc(counts, func(_ string, n int) bool { return n == 0 })

	return counts
}

func countedByDrive(reports map[string]*syncengine.Report) map[string]map[string]int {
	counts := map[string]map[string]int{}
	for name, report := range reports {
		counts[name] = counted(report)
	}

	return counts
}

// A preview syncs what the sync after it does, the shared folders too, and says of each the
// same as that sync.
//
// Validates: R-2.1.5, R-2.4.8, R-6.6.18, R-6.6.19
func TestRunOnce_APreviewSaysOfTheSharedFoldersWhatTheSyncDoes(t *testing.T) {
	for name, tc := range map[string]struct {
		isNew  bool
		change func(s *sharedFolders)
		told   []string
	}{
		"nothing to do": {change: func(*sharedFolders) {}},
		"a new drive": {
			isNew: true, change: func(*sharedFolders) {},
			told: []string{
				"Own: create_folder Red/", "Own: create_folder Blue/", "Own: create_folder docs/", "Own: download docs/a.txt",
				"Red: download red.txt", "Blue: download blue.txt",
			},
		},
		"changes on both sides": {
			change: func(s *sharedFolders) {
				s.write("Red/new.txt", "red-new")
				s.write("Red/sub/deep.txt", "red-deep")
				s.cloud.edit(func() {
					s.cloud.put(&friendsItem{drive: blueDrive, parent: "blue", name: "more.txt", content: "blue-more"})
				})
				require.NoError(s.t, os.Remove(s.at("Red/red.txt")))
			},
			told: []string{
				"Red: upload new.txt", "Red: create_folder sub/", "Red: upload sub/deep.txt",
				"Red: delete_remote red.txt", "Blue: download more.txt",
			},
		},
		"a new shortcut": {
			change: func(s *sharedFolders) {
				s.cloud.edit(func() {
					s.cloud.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
					s.cloud.put(&friendsItem{id: "green-in", drive: redDrive, parent: "green", name: "in", folder: true})
					s.cloud.put(&friendsItem{drive: redDrive, parent: "green-in", name: "green.txt", content: "of-green"})
					s.cloud.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownFolder, name: "Green", target: "green"})
				})
			},
			told: []string{"Own: create_folder docs/Green/", "Green: create_folder in/", "Green: download in/green.txt"},
		},
		"the shortcut was deleted here": {
			change: func(s *sharedFolders) { require.NoError(s.t, os.RemoveAll(s.at("Red"))) },
			told:   []string{"Own: delete_remote Red/"},
		},
		"the folder was moved here": {
			change: func(s *sharedFolders) {
				s.move("Red", "Team")
				s.write("Team/new.txt", "red-new")
				s.write("Red", "own-file")
			},
			told: []string{"Own: upload Red", "Team: upload new.txt"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			if tc.isNew {
				// A first look makes the drive's own store, and nothing else.
				s.syncTold(syncengine.RunOptions{DryRun: true})
				require.Empty(t, s.here())
			} else {
				s.sync()
			}
			tc.change(s)
			s.previewSaysWhatTheSyncDoes(tc.told)
		})
	}
}

// previewSaysWhatTheSyncDoes asserts that a preview and the sync after it both tell told, count
// the same and leave nothing out.
func (s *sharedFolders) previewSaysWhatTheSyncDoes(told []string) {
	s.t.Helper()
	planned, preview := s.preview()
	assert.ElementsMatch(s.t, told, planned, "the preview")
	done, reports := s.syncTold(syncengine.RunOptions{})
	assert.ElementsMatch(s.t, told, done, "the sync")
	assert.Equal(s.t, countedByDrive(reports), countedByDrive(preview))
	for name, report := range preview {
		assert.Empty(s.t, report.NotPreviewed, name)
	}
}

// The preview of a removed shared folder tells all that leaves with it, what is alike on both
// sides and not recorded yet included.
//
// Validates: R-2.1.5, R-2.4.8, R-6.6.18, R-6.6.19
func TestRunOnce_APreviewSaysWhatLeavesWithARemovedSharedFolder(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(s *sharedFolders)
		told   []string
	}{
		"nothing else": {
			change: func(s *sharedFolders) { s.cloud.edit(func() { s.cloud.remove(redLink) }) },
			told:   []string{"Red: delete_local red.txt", "Own: delete_local Red/"},
		},
		"something is alike on both sides": {
			change: func(s *sharedFolders) {
				s.write("Red/same.txt", "red-same")
				s.write("Red/sub/same.txt", "red-same")
				s.cloud.edit(func() {
					s.cloud.put(&friendsItem{id: "red-sub", drive: redDrive, parent: "red", name: "sub", folder: true})
					s.cloud.put(&friendsItem{drive: redDrive, parent: "red-sub", name: "same.txt", content: "red-same"})
					s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "same.txt", content: "red-same"})
					s.cloud.remove(redLink)
				})
			},
			told: []string{
				"Red: delete_local sub/same.txt", "Red: delete_local sub/", "Red: delete_local same.txt",
				"Red: delete_local red.txt", "Own: delete_local Red/",
			},
		},
		"the stores are lost": {
			change: func(s *sharedFolders) {
				s.loseStores()
				s.syncTold(syncengine.RunOptions{DryRun: true}) // a first look makes the stores
				s.cloud.edit(func() { s.cloud.remove(redLink) })
			},
			told: []string{"Red: delete_local red.txt", "Own: delete_local Red/"},
		},
		"junk is in it": {
			change: func(s *sharedFolders) {
				s.write("Red/.DS_Store", "junk")
				s.cloud.edit(func() { s.cloud.remove(redLink) })
			},
			told: []string{"Red: delete_local red.txt", "Own: delete_local Red/"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			tc.change(s)
			s.previewSaysWhatTheSyncDoes(tc.told)
		})
	}
}

// Deletes that a shared folder's sync holds for the user are held in the preview too.
//
// Validates: R-2.1.5, R-6.2.5
func TestRunOnce_APreviewHoldsTheDeletesInASharedFolder(t *testing.T) {
	s := newSharedFolders(t)
	s.cloud.edit(func() {
		for i := range 30 {
			s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: fmt.Sprintf("%d.txt", i), content: fmt.Sprint("red-", i)})
		}
	})
	s.sync()
	entries, err := os.ReadDir(s.at("Red"))
	require.NoError(t, err)
	for _, entry := range entries {
		require.NoError(t, os.Remove(s.at("Red/"+entry.Name())))
	}

	told, preview := s.preview()
	assert.Empty(t, told)
	_, reports := s.syncTold(syncengine.RunOptions{})
	assert.Equal(t, 31, preview["Red"].HeldRemoteDeletes)
	assert.Equal(t, countedByDrive(reports), countedByDrive(preview))
}

// A shared folder whose folder moves here is told as moving and previewed in the folder it
// has, and what only the rest of the sync decides is said not to be in the preview, with
// the reason.
//
// Validates: R-2.1.5, R-2.4.8
func TestRunOnce_APreviewSaysWhatItLeavesOut(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(s *sharedFolders)
		told   []string
		drive  string
		left   syncengine.NotPreviewed
	}{
		"moved, and nothing is left out": {
			change: func(s *sharedFolders) {
				s.write("Red/new.txt", "red-new")
				s.cloud.edit(func() { s.cloud.move(redLink, ownRoot, "Team") })
			},
			told: []string{"Own: move_local Red -> Team/", "Red: upload new.txt"},
		},
		"it goes into a folder that is new": {
			change: func(s *sharedFolders) {
				s.write("Red/new.txt", "red-new")
				s.cloud.edit(func() {
					s.cloud.put(&friendsItem{id: "own-new", drive: ownDrive, parent: ownRoot, name: "new", folder: true})
					s.cloud.move(redLink, "own-new", "Red")
				})
			},
			told: []string{"Own: create_folder new/", "Red: upload new.txt"}, drive: "Own",
			left: syncengine.NotPreviewed{Path: "Red", Why: "The folder its shortcut is in is not at its place here yet."},
		},
		"it goes where a removed one is": {
			change: func(s *sharedFolders) {
				s.cloud.edit(func() {
					s.cloud.remove(redLink)
					s.cloud.move("link-blue", ownRoot, "Red")
				})
			},
			told: []string{"Red: delete_local red.txt", "Own: delete_local Red/"}, drive: "Own",
			left: syncengine.NotPreviewed{Path: "Blue", Why: "Another shared folder is still at its place."},
		},
		"something of the drive takes its place": {
			change: func(s *sharedFolders) {
				s.cloud.edit(func() {
					s.cloud.move(redLink, ownRoot, "Team")
					s.cloud.put(&friendsItem{id: "own-red", drive: ownDrive, parent: ownRoot, name: "Red", folder: true})
				})
			},
			told: []string{"Own: move_local Red -> Team/"}, drive: "Own",
			left: syncengine.NotPreviewed{Path: "Red", Why: "bringing it here waits: Red has the name"},
		},
		"removed, with something to upload": {
			change: func(s *sharedFolders) {
				s.write("Red/new.txt", "red-new")
				s.cloud.edit(func() { s.cloud.remove(redLink) })
			},
			told: []string{"Red: upload new.txt"}, drive: "Red",
			left: syncengine.NotPreviewed{Why: "The shared folder was removed; its local copy is deleted once its last changes have synced."},
		},
		"removed, with something that never syncs": {
			change: func(s *sharedFolders) {
				require.NoError(s.t, os.Symlink("nowhere", s.at("Red/link")))
				s.cloud.edit(func() { s.cloud.remove(redLink) })
			},
			drive: "Red",
			left:  syncengine.NotPreviewed{Why: "The shared folder was removed; its local copy stays: "},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			tc.change(s)
			told, reports := s.preview()
			assert.ElementsMatch(t, tc.told, told)
			for drive, report := range reports {
				if drive != tc.drive {
					assert.Empty(t, report.NotPreviewed, drive)
					continue
				}
				require.Len(t, report.NotPreviewed, 1)
				assert.Equal(t, tc.left.Path, report.NotPreviewed[0].Path)
				assert.Contains(t, report.NotPreviewed[0].Why, tc.left.Why)
			}
		})
	}
}

// What cannot sync as it is, such as a name that OneDrive refuses, is no step, so the preview
// of the drive or shared folder that has it says how much of that there is: as much as the
// sync leaves.
//
// Validates: R-2.1.5, R-6.6.28
func TestRunOnce_APreviewSaysHowMuchCannotSync(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("Red/new.txt", "red-new")
	s.write("Red/c:d.txt", "red-refused")
	s.write("Red/a|b.txt", "red-refused")

	told, preview := s.preview()
	assert.Equal(t, []string{"Red: upload new.txt"}, told)
	require.Len(t, preview["Red"].NotPreviewed, 1)
	assert.Contains(t, preview["Red"].NotPreviewed[0].Why, "2 of its files or folders cannot sync as they are")
	assert.Empty(t, preview["Own"].NotPreviewed)
	assert.False(t, preview["Red"].LeftWork().Any(), "a preview leaves nothing")
	_, reports := s.syncTold(syncengine.RunOptions{})
	assert.Equal(t, 2, reports["Red"].LeftWork().StillOpen)
	assert.False(t, reports["Own"].LeftWork().Any())
}

// A folder of the user's own that swaps names with a shared folder moves only once the sync
// has moved the other. The preview tells neither move, and names both.
//
// Validates: R-2.1.5, R-2.4.8
func TestRunOnce_APreviewNamesBothOfTwoThatSwapNames(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("docs/n.txt", "own-n")
	s.cloud.edit(func() {
		s.cloud.move(redLink, ownRoot, "Between")
		s.cloud.move(ownFolder, ownRoot, "Red")
		s.cloud.move(redLink, ownRoot, "docs")
	})

	told, preview := s.preview()
	assert.Equal(t, []string{"Own: upload docs/n.txt"}, told)
	left := map[string]string{}
	for _, unsaid := range preview["Own"].NotPreviewed {
		left[unsaid.Path] = unsaid.Why
	}
	assert.Len(t, left, 2)
	assert.Contains(t, left["docs"], "moving it to Red here waits: Red has the name")
	assert.Contains(t, left["Red"], "Something of this drive is still at its place")
	done, _ := s.syncTold(syncengine.RunOptions{})
	assert.ElementsMatch(t, []string{"Own: move_local docs -> Red/", "Own: upload Red/n.txt", "Own: move_local Red -> docs/"}, done)
}

// Whatever happened before, a preview changes nothing here, on OneDrive or in what is
// recorded. The sync after it does what the preview says, and nothing else unless that says
// that it leaves something out; then each thing it says is done by one of the next syncs.
//
// Validates: R-2.1.5
func TestRunOnce_APreviewChangesNothingInRandomHistories(t *testing.T) {
	seeds := uint64(40)
	if testing.Short() {
		seeds = 6
	}
	for seed := range seeds {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			random := rand.New(rand.NewPCG(seed, 0)) //nolint:gosec // a test's own choice, to be repeated
			for round := range 4 {
				for range 1 + random.IntN(3) {
					s.randomChange(random, round)
				}
				told, preview := s.preview()
				done, _ := s.syncTold(syncengine.RunOptions{})
				saysAll := true
				for _, report := range preview {
					saysAll = saysAll && len(report.NotPreviewed) == 0
				}
				if saysAll {
					assert.ElementsMatch(t, withoutDrives(done), withoutDrives(told), "round %d", round)
					continue
				}
				for range 3 {
					now, _ := s.syncTold(syncengine.RunOptions{})
					done = append(done, now...)
				}
				for _, line := range told {
					assert.Contains(t, withoutDrives(done), withoutDrive(line), "round %d: said and not done", round)
				}
			}
		})
	}
}

// withoutDrive is a line of tellAll without its drive, whose name is the folder's, which a
// sync may have moved before it.
func withoutDrive(line string) string {
	_, does, _ := strings.Cut(line, ": ")

	return does
}

func withoutDrives(lines []string) []string {
	without := make([]string, len(lines))
	for i, line := range lines {
		without[i] = withoutDrive(line)
	}

	return without
}

// randomChange has the user, or a friend, change one thing.
func (s *sharedFolders) randomChange(random *rand.Rand, round int) {
	s.t.Helper()
	word := fmt.Sprintf("%d-%d", round, random.IntN(1000))
	var folders []string
	for _, entry := range strings.Fields(s.here()) {
		if name, isFolder := strings.CutSuffix(entry, "/"); isFolder {
			folders = append(folders, name)
		}
	}
	links := []string{redLink, "link-blue"}
	link := links[random.IntN(len(links))]
	switch kind := random.IntN(9); {
	case kind < 2 && len(folders) > 0:
		s.write(folders[random.IntN(len(folders))]+"/n"+word+".txt", word)
	case kind == 2 && len(folders) > 0:
		require.NoError(s.t, os.RemoveAll(s.at(folders[random.IntN(len(folders))])))
	case kind == 3 && len(folders) > 0:
		s.move(folders[random.IntN(len(folders))], "moved"+word)
	default:
		s.cloud.edit(func() {
			shared := map[string]string{redDrive: "red", blueDrive: "blue"}
			switch _, isThere := s.cloud.items[link]; {
			case kind < 6:
				drive := []string{redDrive, blueDrive}[random.IntN(2)]
				s.cloud.put(&friendsItem{drive: drive, parent: shared[drive], name: "o" + word + ".txt", content: word})
			case !isThere:
				s.cloud.put(&friendsItem{
					id: link, drive: ownDrive, parent: ownRoot, name: "again" + word, target: strings.TrimPrefix(link, "link-"),
				})
			case kind == 6:
				s.cloud.remove(link)
			default:
				s.cloud.move(link, ownRoot, "Link"+word)
			}
		})
	}
}

// A preview in one direction says of the shared folders what a sync in that direction does.
//
// Validates: R-2.1.5
func TestRunOnce_APreviewInOneDirectionChangesNoSharedFolder(t *testing.T) {
	for _, mode := range []syncdomain.SyncMode{syncdomain.SyncDownloadOnly, syncdomain.SyncUploadOnly} {
		t.Run(mode.String(), func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.write("Red/new.txt", "red-new")
			s.cloud.edit(func() {
				s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "more.txt", content: "red-more"})
				s.cloud.move("link-blue", ownRoot, "Team")
			})
			before := s.everything()
			planned := s.tellAll()
			s.syncOnce(mode, syncengine.RunOptions{DryRun: true})
			s.isAsBefore(before)
			done := s.tellAll()
			s.syncOnce(mode, syncengine.RunOptions{})
			assert.NotEmpty(t, *done)
			for i := range *planned {
				(*planned)[i] = strings.TrimSuffix((*planned)[i], " (planned)")
			}
			assert.ElementsMatch(t, withoutDrives(*done), withoutDrives(*planned))
		})
	}
}
