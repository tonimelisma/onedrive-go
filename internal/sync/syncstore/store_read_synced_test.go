package syncstore

import (
	"cmp"
	"fmt"
	"math/rand/v2"
	slashpath "path"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.5.2
//
// What is synced is asked of the items each time, so an answer is never older than the
// last write, whatever wrote it.
func TestSynced_SaysAtOnceWhatTheItemsSay(t *testing.T) {
	t.Parallel()
	exec := func(statement string) func(*testing.T, *SyncStore) {
		return func(t *testing.T, s *SyncStore) {
			t.Helper()
			_, err := s.db.ExecContext(t.Context(), statement)
			require.NoError(t, err)
		}
	}
	for name, tc := range map[string]struct {
		write func(*testing.T, *SyncStore)
		want  []string
	}{
		"OneDrive says that a lost item is gone": {write: func(t *testing.T, s *SyncStore) {
			t.Helper()
			drive := driveid.New(syncfixture.TestDriveID)
			_, err := s.CommitObservationWindow(t.Context(), &ObservationWindow{Covers: syncdomain.ExtentWholeAfterLoss, DriveID: drive})
			require.NoError(t, err)
			forgot, err := s.SaveAnswers(t.Context(), map[syncdecide.Read]*syncdecide.Entry{{Ref: "item-a"}: nil})
			require.NoError(t, err)
			assert.True(t, forgot)
		}},
		"an item changed": {write: exec(`UPDATE items SET l_hash = 'other' WHERE key = 1`), want: []string{"a.txt other"}},
		"an item moved":   {write: exec(`UPDATE items SET agreed_name = 'b.txt' WHERE key = 1`), want: []string{"b.txt h"}},
		"an item went":    {write: exec(`DELETE FROM items WHERE key = 1`)},
		"an item came": {write: exec(`INSERT INTO items (item_type, agreed, agreed_name, l_presence, r_presence, r_id)
			VALUES ('file', 1, 'b.txt', 1, 1, 'item-b')`), want: []string{"a.txt h", "b.txt "}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			seedOneDrive(t, s, syncdomain.ObservedItem{ItemID: "item-a", Name: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h", Size: 1})
			seedSynced(t, s, syncedItem{Path: "a.txt", ItemID: "item-a", ItemType: syncdomain.ItemTypeFile, LocalHash: "h", RemoteHash: "h"})
			before, err := s.SyncedAt(t.Context(), "a.txt")
			require.NoError(t, err)
			require.NotNil(t, before)

			tc.write(t, s)

			after, err := s.SyncedIn(t.Context(), "")
			require.NoError(t, err)
			var said []string
			for i := range after {
				said = append(said, after[i].Path+" "+after[i].LocalHash)
			}
			assert.Equal(t, tc.want, said)
		})
	}
}

// Validates: R-6.1.1, R-6.5.2
//
// However it is asked, a folder at a time, by path, by OneDrive's ID or by the number
// here, the synced state is the same: that of the whole view.
func TestSynced_EveryQuestionHasTheSameAnswer(t *testing.T) {
	t.Parallel()
	for seed := range uint64(40) {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			s, random := newTestStore(t), rand.New(rand.NewPCG(seed, 1)) //nolint:gosec // a tree that a seed names
			require.NoError(t, commitObservation(t.Context(), s, nil, "token", driveid.New(syncfixture.TestDriveID)))
			allPlaced := seed%2 == 0
			paths, inodes := seedRandomItems(t, s, random, allPlaced)

			all, err := s.Synced(t.Context())
			require.NoError(t, err)
			require.NotEmpty(t, all)
			slices.SortFunc(all, func(a, b syncdomain.SyncedEntry) int { return cmp.Compare(a.Path, b.Path) })
			byPath := make(map[string]*syncdomain.SyncedEntry, len(all))
			folders := 0
			for i := range all {
				byPath[all[i].Path] = &all[i]
				if all[i].ItemType == syncdomain.ItemTypeFolder {
					folders++
				}
				byID, byIDErr := s.SyncedByID(t.Context(), all[i].ItemID)
				require.NoError(t, byIDErr)
				assert.Equal(t, &all[i], byID)
			}
			which := func(is func(*syncdomain.SyncedEntry) bool) (some []syncdomain.SyncedEntry) {
				for i := range all {
					if is(&all[i]) {
						some = append(some, all[i])
					}
				}

				return some
			}
			for _, path := range append(paths, "", "none", "none/below") {
				in, askErr := s.SyncedIn(t.Context(), path)
				require.NoError(t, askErr)
				assert.Equal(t, which(func(e *syncdomain.SyncedEntry) bool { return slashpath.Dir(e.Path) == slashpath.Clean(path) }), in, "in %q", path)
				at, askErr := s.SyncedAt(t.Context(), path)
				require.NoError(t, askErr)
				assert.Equal(t, byPath[path], at, "at %q", path)
			}
			unsynced, err := s.UnsyncedFolders(t.Context())
			require.NoError(t, err)
			byFolder := 0
			for _, folder := range append(unsynced, "") {
				assert.NotContains(t, byPath, folder)
				byFolder += countBelowSynced(t, s, folder)
			}
			assert.Equal(t, len(all), byFolder, "from the sync folder and the unsynced folders down, each item is met once")
			for inode := range inodes {
				with, askErr := s.SyncedWithInode(t.Context(), uint64(inode))
				require.NoError(t, askErr)
				assert.ElementsMatch(t, which(func(e *syncdomain.SyncedEntry) bool { return e.LocalHasIdentity && e.LocalInode == uint64(inode) }), with)
			}
			items, inFolders, err := s.CountSynced(t.Context())
			require.NoError(t, err)
			if allPlaced {
				assert.Equal(t, []int{len(all), folders}, []int{items, inFolders})
			}
			none, err := s.SyncedByID(t.Context(), "nobody")
			require.NoError(t, err)
			assert.Nil(t, none)
		})
	}
}

// countBelowSynced counts the synced items in folder and in the synced folders below it.
func countBelowSynced(t *testing.T, s *SyncStore, folder string) (count int) {
	t.Helper()
	in, err := s.SyncedIn(t.Context(), folder)
	require.NoError(t, err)
	for i := range in {
		count++
		if in[i].ItemType == syncdomain.ItemTypeFolder {
			count += countBelowSynced(t, s, in[i].Path)
		}
	}

	return count
}

// seedRandomItems makes a tree of items in every state one can be in, those that no view
// shows and folders of that kind with something in them too, and returns the path of each
// and how many numbers it gave. With allPlaced every folder is one both sides had.
func seedRandomItems(t *testing.T, s *SyncStore, random *rand.Rand, allPlaced bool) (paths []string, inodes int) {
	t.Helper()
	const items, numbers = 60, 20
	folders := []struct {
		key  int
		path string
	}{{}}
	yes := func(percent int) int {
		if random.IntN(100) < percent {
			return 1
		}

		return 0
	}
	for key := 1; key <= items; key++ {
		in, itemType := folders[random.IntN(len(folders))], syncdomain.ItemTypeFile
		path := slashpath.Join(in.path, fmt.Sprintf("%c-%d é", 'a'+random.IntN(26), key))
		if yes(40) == 1 {
			itemType = syncdomain.ItemTypeFolder
			folders = append(folders, struct {
				key  int
				path string
			}{key, path})
		}
		id, agreed := fmt.Sprint("item-", key), yes(95)
		if allPlaced && itemType == syncdomain.ItemTypeFolder {
			agreed = 1
		}
		if yes(5) == 1 {
			id = ""
		}
		paths = append(paths, path)
		_, err := s.db.ExecContext(t.Context(), `INSERT INTO items (key, item_type, agreed, agreed_parent, agreed_name, agreed_version,
				l_presence, l_version, l_hash, l_size, l_size_unknown, l_mtime, l_ctime, l_device, l_inode, l_birth, l_has_identity,
				r_presence, r_version, r_id, r_hash)
			VALUES (?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			key, itemType.String(), agreed, in.key, slashpath.Base(path),
			yes(90)*(1+yes(10)), 1+yes(10), fmt.Sprint("here-", yes(50)), random.IntN(99), yes(10), random.IntN(3), random.IntN(99),
			random.IntN(2), random.IntN(numbers), random.IntN(3), yes(90),
			yes(90)*(1+yes(10)), 1+yes(10), id, fmt.Sprint("there-", yes(50)))
		require.NoError(t, err)
	}

	return paths, numbers
}

// Validates: R-2.8.10
//
// Of two items that were synced at one path the one that is here stands there, and one that
// is gone, or has another name here, does not.
func TestStandsAt_IsTheItemThatIsThere(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ old, want string }{
		"alone":                 {want: "new"},
		"after a deleted one":   {old: `UPDATE items SET l_presence = 2`, want: "new"},
		"a deleted one":         {old: `UPDATE items SET l_presence = 2`},
		"a renamed one":         {old: `UPDATE items SET l_name = 'b'`},
		"one in another folder": {old: `UPDATE items SET l_parent = 9`},
		"one set aside":         {old: `UPDATE items SET l_aside = '.swap-1-a'`},
		"beside one spelled A":  {old: `UPDATE items SET agreed_name = 'A', l_name = 'A'`, want: "new"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			insert := func(id string) {
				_, err := s.db.ExecContext(t.Context(), `INSERT INTO items (item_type, agreed, agreed_name, l_presence, l_name, r_presence, r_id)
					VALUES ('folder', 1, 'a', 1, 'a', 1, ?)`, id)
				require.NoError(t, err)
			}
			if tc.old != "" {
				insert("old")
				_, err := s.db.ExecContext(t.Context(), tc.old)
				require.NoError(t, err)
			}
			if tc.want != "" {
				insert(tc.want)
			}

			is, err := s.StandsAt(t.Context(), "a")

			require.NoError(t, err)
			if tc.want == "" {
				assert.Nil(t, is)
			} else {
				require.NotNil(t, is)
				assert.Equal(t, tc.want, is.ItemID)
			}
		})
	}
}

// Validates: R-2.8.10
//
// A file has nothing below it, so it stands at every path below its own, and what was synced in a
// folder that is gone, or has another name here, stands nowhere.
func TestStandsAt_GoesDownThroughWhatStands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ top, want, wantPath string }{
		"a folder above":         {want: "f", wantPath: "a/b/c"},
		"a file above":           {top: `UPDATE items SET item_type = 'file' WHERE key = 2`, want: "b", wantPath: "a/b"},
		"a file at the top":      {top: `UPDATE items SET item_type = 'file' WHERE key = 1`, want: "a", wantPath: "a"},
		"spelled A and C here":   {top: `UPDATE items SET agreed_name = upper(agreed_name), l_name = upper(l_name) WHERE key <> 2`, want: "f", wantPath: "a/b/c"},
		"a deleted folder above": {top: `UPDATE items SET l_presence = 2 WHERE key = 1`},
		"a renamed folder above": {top: `UPDATE items SET l_name = 'z' WHERE key = 2`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			_, err := s.db.ExecContext(t.Context(), `INSERT INTO items
				(key, item_type, agreed, agreed_parent, agreed_name, l_presence, l_parent, l_name, r_presence, r_id) VALUES
				(1, 'folder', 1, 0, 'a', 1, 0, 'a', 1, 'a'), (2, 'folder', 1, 1, 'b', 1, 1, 'b', 1, 'b'), (3, 'file', 1, 2, 'c', 1, 2, 'c', 1, 'f')`)
			require.NoError(t, err)
			_, err = s.db.ExecContext(t.Context(), tc.top)
			require.NoError(t, err)

			is, err := s.StandsAt(t.Context(), "a/b/c")

			require.NoError(t, err)
			if tc.want == "" {
				assert.Nil(t, is)
			} else {
				require.NotNil(t, is)
				assert.Equal(t, tc.want, is.ItemID)
				assert.Equal(t, tc.wantPath, is.Path)
			}
		})
	}
}

// Validates: R-6.2.14
//
// What only this side has is found by its number, at its path here. What OneDrive has, or is
// being given, is not among it, nor what it lost and the sync has yet to take in, nor what is not
// here, or in a folder that is not. Folders that are in each other in a damaged store have no path.
func TestOnlyHere_IsWhatOneDriveHasNoneOfByItsNumber(t *testing.T) {
	t.Parallel()
	const large, asStored = uint64(1<<63 + 5), int64(-1<<63 + 5) // the same bits
	for name, tc := range map[string]struct {
		change string
		want   []string
	}{
		"both":                     {want: []string{"a", "a/new"}},
		"one that OneDrive has":    {change: `UPDATE items SET r_presence = 1, r_id = 'f' WHERE key = 2`, want: []string{"a"}},
		"one that OneDrive lost":   {change: `UPDATE items SET r_presence = 2, r_id = 'f' WHERE key = 2`, want: []string{"a"}},
		"one that is going up":     {change: `UPDATE items SET r_begun = '{}' WHERE key = 2`, want: []string{"a"}},
		"one that both sides had":  {change: `UPDATE items SET agreed = 1, agreed_name = 'new' WHERE key = 2`, want: []string{"a", "a/new"}},
		"one that is gone":         {change: `UPDATE items SET l_presence = 2 WHERE key = 2`, want: []string{"a"}},
		"one without a number":     {change: `UPDATE items SET l_has_identity = 0 WHERE key = 2`, want: []string{"a"}},
		"folders in each other":    {change: `UPDATE items SET l_parent = 2, item_type = 'folder' WHERE key = 1`},
		"one in a folder not here": {change: `UPDATE items SET l_name = '' WHERE key = 1`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newTestStore(t)
			_, err := s.db.ExecContext(t.Context(), `INSERT INTO items
				(key, item_type, l_presence, l_parent, l_name, l_device, l_inode, l_has_identity) VALUES
				(1, 'folder', 1, 0, 'a', 1, 7, 1), (2, 'file', 1, 1, 'new', 1, ?, 1), (3, 'file', 1, 0, 'other', 1, 9, 1)`, asStored)
			require.NoError(t, err)
			if tc.change != "" {
				_, err = s.db.ExecContext(t.Context(), tc.change)
				require.NoError(t, err)
			}

			found, err := s.OnlyHere(t.Context(), []uint64{7, large, 100})

			require.NoError(t, err)
			var paths []string
			for i := range found {
				paths = append(paths, found[i].Path)
				assert.Empty(t, found[i].ItemID)
				assert.Equal(t, map[string]int64{"a": 1, "a/new": 2}[found[i].Path], found[i].Item)
				assert.Equal(t, map[string]uint64{"a": 7, "a/new": large}[found[i].Path], found[i].LocalInode)
			}
			assert.ElementsMatch(t, tc.want, paths)
			none, err := s.OnlyHere(t.Context(), nil)
			require.NoError(t, err)
			assert.Empty(t, none)
		})
	}
}

// Validates: R-6.1.1
//
// A scan asks once for each folder, and the place of a shared folder is looked for by its
// number, so neither question may read the whole table.
func TestSynced_AFolderAndANumberAreFoundByIndex(t *testing.T) {
	t.Parallel()
	s := newTestStore(t)
	for _, plan := range []string{
		queryPlan(t, s, sqlSyncedIn, `["docs"]`), queryPlan(t, s, sqlSyncedAt, `["docs"]`, "a.txt"), queryPlan(t, s, sqlOwnAt, `["docs"]`, "a.txt"),
	} { // the way down reads one item of each folder, not all that are in it
		assert.Contains(t, plan, "SEARCH i USING COVERING INDEX idx_items_agreed_place (agreed_parent=? AND agreed_name=?)")
	}
	in := queryPlan(t, s, sqlSyncedIn, `["docs"]`)
	assert.Contains(t, in, "USING INDEX idx_items_agreed_place (agreed_parent=?)")
	assert.NotContains(t, in, "SCAN items")
	at := queryPlan(t, s, sqlSyncedAt, `["docs"]`, "a.txt")
	assert.Contains(t, at, "USING INDEX idx_items_agreed_place (agreed_parent=? AND agreed_name=?)")
	standing := queryPlan(t, s, sqlStandsAt(sqlSpelledSo), `["docs","a.txt"]`)
	assert.Contains(t, standing, "USING INDEX idx_items_agreed_place (agreed_parent=? AND agreed_name=?)")
	assert.Contains(t, standing, "SEARCH items USING INTEGER PRIMARY KEY (rowid=?)")
	assert.NotContains(t, standing, "SCAN i")
	assert.Contains(t, queryPlan(t, s, sqlStandsAt(sqlSameName), `["docs","a.txt"]`), "USING INDEX idx_items_agreed_place (agreed_parent=?)")
	assert.Contains(t, queryPlan(t, s, sqlSyncedWithInode, syncdecide.MaxFolders, 7), "USING INDEX idx_items_l_inode (l_inode=?)")
	assert.Contains(t, queryPlan(t, s, sqlOnlyHere, syncdecide.MaxFolders, `[7,8]`), "SEARCH s USING INDEX idx_items_l_inode (l_inode=?)")
	assert.Contains(t, queryPlan(t, s, sqlOwnIdentities, "folder", 7), "USING INDEX idx_items_l_inode (l_inode=?)")
	assert.Contains(t, queryPlan(t, s, sqlSyncedByID, syncdecide.MaxFolders, "id"), "USING INDEX idx_items_r_id (r_id=?)")
}
