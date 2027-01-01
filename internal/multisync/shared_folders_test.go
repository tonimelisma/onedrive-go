package multisync

import (
	"fmt"
	"io/fs"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// The tests in this file run the orchestrator with the real engines and stores
// against friendsCloud. The user's drive holds docs/a.txt and the shortcuts Red and
// Blue, each to a folder that a friend shares, with one file in it. The content of a
// file says whose it is, so what each folder holds in the end says who got what.

const (
	ownDrive  = "0000000000000001"
	redDrive  = "0000000000000002"
	blueDrive = "0000000000000003"

	ownRoot = "root-" + ownDrive
	redLink = "link-red"
	// ownFolder is the user's own folder docs.
	ownFolder = "own-docs"
)

type sharedFolders struct {
	t     *testing.T
	cloud *friendsCloud
	cfg   *OrchestratorConfig
}

// newSharedFolders is the drive before its first sync. private is a folder that the
// user's filters exclude. The test goes on in parallel with the others: all it works
// on is its own, the data directory included, and what it takes is computing.
func newSharedFolders(t *testing.T) *sharedFolders {
	t.Helper()
	t.Parallel()

	cloud := newFriendsCloud(t, ownDrive, redDrive, blueDrive)
	server := httptest.NewServer(cloud)
	t.Cleanup(server.Close)
	cloud.url = server.URL
	cloud.put(&friendsItem{id: ownFolder, drive: ownDrive, parent: ownRoot, name: "docs", folder: true})
	cloud.put(&friendsItem{drive: ownDrive, parent: ownFolder, name: "a.txt", content: "own"})
	for name, drive := range map[string]string{"red": redDrive, "blue": blueDrive} {
		cloud.put(&friendsItem{id: name, drive: drive, parent: friendsRoot(drive), name: name, folder: true})
		cloud.put(&friendsItem{drive: drive, parent: name, name: name + ".txt", content: "of-" + name})
	}
	cloud.put(&friendsItem{id: redLink, drive: ownDrive, parent: ownRoot, name: "Red", target: "red"})
	cloud.put(&friendsItem{id: "link-blue", drive: ownDrive, parent: ownRoot, name: "Blue", target: "blue"})

	mount := testStandaloneMount(t, "personal:owner-example-com", "Own")
	dataDir := t.TempDir()
	mount.RemoteDriveID = driveid.New(ownDrive)
	mount.RemoteRootDeltaCapable = true
	mount.ContentFilter.IgnoredDirs = []string{"private"}
	cfg := testOrchestratorConfig(t, mount)
	cfg.DataDir = dataDir
	cfg.Logger = slog.New(slog.DiscardHandler)
	logger := synctest.TestLogger(t)
	cfg.StartWarning = func(warning StartupWarning) {
		skipped := warning.Summary.SkippedResults()
		for i := range skipped {
			logger.Warn("the watch did not start a drive", slog.Any("error", skipped[i].Err))
		}
	}
	cfg.Runtime.TokenSourceFn = stubTokenSourceFn
	cfg.Runtime.GraphBaseURL = server.URL
	cfg.Runtime.Visibility = retry.Policy{MaxAttempts: 2, Base: time.Millisecond, Max: time.Millisecond}
	require.NoError(t, config.UpdateCatalogForDataDir(t.Context(), cfg.DataDir, func(catalog *config.Catalog) error {
		catalog.UpsertAccount(&config.CatalogAccount{
			CanonicalID: mount.TokenOwnerCanonical.String(), Email: mount.AccountEmail,
		})

		return nil
	}))

	s := &sharedFolders{t: t, cloud: cloud, cfg: cfg}
	t.Cleanup(func() { synctest.RequireNoTwins(t, s.at("")) })

	return s
}

// newSyncedSharedFolders is the drive once it is synced, which one sync does.
func newSyncedSharedFolders(t *testing.T) *sharedFolders {
	t.Helper()
	s := newSharedFolders(t)
	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
	require.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())

	return s
}

// sync syncs until there is nothing left: a shared folder that a sync of the
// user's drive moved or found syncs in the next.
func (s *sharedFolders) sync() {
	s.t.Helper()
	leftWork := false
	for range 3 {
		leftWork = s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
	}
	if !leftWork {
		s.allHereIsOnline()
	}
}

// allHereIsOnline asserts what a sync that left no work says: every file here that the
// settings do not leave out is on OneDrive too.
func (s *sharedFolders) allHereIsOnline() {
	s.t.Helper()
	var online []string
	s.cloud.edit(func() {
		for _, item := range s.cloud.items {
			online = append(online, item.content)
		}
	})
	for _, word := range strings.Fields(s.here()) {
		at, content, isFile := strings.Cut(word, "=")
		if isFile && !strings.HasPrefix(at, "private/") && !strings.Contains(at, "/private/") {
			assert.Contains(s.t, online, content, "%s is not on OneDrive, and the sync said nothing", at)
		}
	}
}

// orchestrator is a new orchestrator for what the test has put in the sync folder. It makes its
// engines itself, so the folder is read here for the names that a Mac cannot hold side by side.
func (s *sharedFolders) orchestrator() *Orchestrator {
	s.t.Helper()
	synctest.RequireNoTwins(s.t, s.at(""))

	return NewOrchestrator(s.cfg)
}

// syncOnce syncs once and says whether that left work. Why a drive did not start or
// ended is in the test's log: a test that fails after that shows only what is missing.
func (s *sharedFolders) syncOnce(mode syncdomain.SyncMode, opts syncengine.RunOptions) (leftWork bool) {
	s.t.Helper()
	result := s.orchestrator().RunOnce(s.t.Context(), mode, opts)
	require.NoError(s.t, result.Stuck)
	for _, drive := range result.Reports {
		if drive.Err != nil {
			s.t.Logf("a drive's sync ended with: %v", drive.Err)
		}
		leftWork = leftWork || drive.Err != nil || drive.Report.LeftWork().Any()
	}
	skipped := result.Startup.SkippedResults()
	for i := range skipped {
		s.t.Logf("a drive did not start: %v", skipped[i].Err)
		leftWork = true
	}

	return leftWork
}

func (s *sharedFolders) at(rel string) string {
	return filepath.Join(s.cfg.StandaloneMounts[0].SyncRoot, filepath.FromSlash(rel))
}

func (s *sharedFolders) write(rel, content string) {
	s.t.Helper()
	require.NoError(s.t, os.MkdirAll(filepath.Dir(s.at(rel)), 0o700))
	require.NoError(s.t, os.WriteFile(s.at(rel), []byte(content), 0o600))
}

func (s *sharedFolders) move(from, to string) {
	s.t.Helper()
	require.NoError(s.t, os.MkdirAll(filepath.Dir(s.at(to)), 0o700))
	require.NoError(s.t, os.Rename(s.at(from), s.at(to)))
}

// here is the sync folder, written as friendsCloud.tree writes a folder.
func (s *sharedFolders) here() string {
	s.t.Helper()
	var words []string
	root := os.DirFS(s.at(""))
	require.NoError(s.t, fs.WalkDir(root, ".", func(at string, entry fs.DirEntry, err error) error {
		require.NoError(s.t, err)
		if entry.IsDir() {
			if at != "." {
				words = append(words, at+"/")
			}

			return nil
		}
		if entry.Type().IsRegular() {
			content, err := fs.ReadFile(root, at)
			require.NoError(s.t, err)
			words = append(words, at+"="+string(content))
		}

		return nil
	}))

	return strings.Join(words, " ")
}

// driveStatePath is the drive's sync state database.
func (s *sharedFolders) driveStatePath() string {
	return config.DriveStatePathForDataDir(s.cfg.DataDir, s.cfg.StandaloneMounts[0].CanonicalID)
}

// told is what status says of the shared folder whose shortcut has that name.
func (s *sharedFolders) told(name string) string {
	s.t.Helper()

	return s.view(name).Reason
}

// view is what status has of the shared folder name.
func (s *sharedFolders) view(name string) syncshortcut.ShortcutRootStatusView {
	s.t.Helper()
	mount := s.cfg.StandaloneMounts[0]
	views, err := syncstore.ReadShortcutRootStatusSnapshot(
		s.driveStatePath(), mount.CanonicalID.String(), mount.SyncRoot)
	require.NoError(s.t, err)
	for i := range views {
		if views[i].DisplayName == name {
			return views[i]
		}
	}
	require.Failf(s.t, "no shared folder", "%s", name)

	return syncshortcut.ShortcutRootStatusView{}
}

// loseStores has every engine start with a new store. What is recorded of the shared
// folders stays.
func (s *sharedFolders) loseStores() {
	s.t.Helper()
	require.NoError(s.t, syncstore.RemoveStateDBFiles(s.driveStatePath()))
	children, err := filepath.Glob(filepath.Join(s.cfg.DataDir, "*.db*"))
	require.NoError(s.t, err)
	for _, store := range children {
		require.NoError(s.t, os.RemoveAll(store))
	}
}

// loseDataDir has nothing left of what sync recorded.
func (s *sharedFolders) loseDataDir() {
	s.t.Helper()
	s.loseStores()
	require.NoError(s.t, os.Remove(config.SharedFoldersPath(s.driveStatePath())))
}

// moveSyncFolder copies the sync folder, as to another disk, and says so to sync.
func (s *sharedFolders) moveSyncFolder() {
	s.t.Helper()
	root := s.at("")
	require.NoError(s.t, os.RemoveAll(root+"-old"))
	require.NoError(s.t, os.Rename(root, root+"-old"))
	require.NoError(s.t, os.CopyFS(root, os.DirFS(root+"-old")))
	require.NoError(s.t, syncstore.RebindSyncRoot(s.t.Context(), s.driveStatePath(), s.cfg.Logger))
}

// Validates: R-2.4.22, R-2.5.5
//
// Every store is made anew. Which folder here is the shared one is no part of them,
// so its folder is known wherever it is and whatever is in it.
func TestRunOnce_AStoreMadeAnewLosesNoSharedFolder(t *testing.T) {
	for name, tc := range map[string]struct {
		before               func(s *sharedFolders)
		here, own, red, told string
	}{
		"nothing changed": {
			before: func(*sharedFolders) {},
			here:   "Red/ Red/red.txt=of-red", own: "Red->", red: "red.txt=of-red",
		},
		"its shortcut was renamed": {
			before: func(s *sharedFolders) { s.cloud.edit(func() { s.cloud.move(redLink, ownRoot, "Crew") }) },
			here:   "Crew/ Crew/red.txt=of-red", own: "Crew->", red: "red.txt=of-red",
		},
		"its folder was renamed": {
			before: func(s *sharedFolders) { s.move("Red", "Crew") },
			here:   "Crew/ Crew/red.txt=of-red", own: "Crew->", red: "red.txt=of-red",
		},
		"it was renamed and has a file that is only here": {
			before: func(s *sharedFolders) { s.move("Red", "Crew"); s.write("Crew/new.txt", "red-new") },
			here:   "Crew/ Crew/new.txt=red-new Crew/red.txt=of-red", own: "Crew->", red: "new.txt=red-new red.txt=of-red",
		},
		"it was deleted": {
			before: func(s *sharedFolders) { require.NoError(s.t, os.RemoveAll(s.at("Red"))) },
			own:    "Red->", red: "red.txt=of-red", told: "Its folder was at Red",
		},
		"a folder of the user's is at its place": {
			before: func(s *sharedFolders) {
				s.move("Red", "../old")
				s.write("Red/secret.txt", "own-secret")
			},
			here: "Red/ Red/secret.txt=own-secret", own: "Red->", red: "red.txt=of-red", told: "If it is not, move it out of the sync folder",
		},
		"its shortcut was removed": {
			before: func(s *sharedFolders) {
				s.write("Red/new.txt", "red-new")
				s.cloud.edit(func() { s.cloud.remove(redLink) })
			},
			red: "new.txt=red-new red.txt=of-red",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			tc.before(s)
			s.loseStores()

			s.sync()

			join := func(words ...string) string {
				return strings.Join(slices.DeleteFunc(words, func(w string) bool { return w == "" }), " ")
			}
			assert.Equal(t, join("Blue/ Blue/blue.txt=of-blue", tc.here, "docs/ docs/a.txt=own"), s.here())
			assert.Equal(t, join("Blue->", tc.own, "docs/ docs/a.txt=own"), s.cloud.tree(ownRoot))
			assert.Equal(t, tc.red, s.cloud.tree("red"))
			if tc.own != "" {
				assert.Contains(t, s.told(strings.TrimSuffix(tc.own, "->")), tc.told)
			}
		})
	}
}

// Validates: R-2.4.22
//
// The user answers that a shared folder that is asked for is to go, or is to be
// downloaded again and then goes. Neither changes anything for the friend.
func TestRunOnce_ASharedFolderThatIsAskedForMayGo(t *testing.T) {
	for name, answer := range map[string]func(s *sharedFolders){
		"the shortcut is removed": func(s *sharedFolders) { s.cloud.edit(func() { s.cloud.remove(redLink) }) },
		"an empty folder is put there, and deleted later": func(s *sharedFolders) {
			require.NoError(s.t, os.Mkdir(s.at("Red"), 0o700))
			s.sync()
			require.Equal(s.t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
			require.NoError(s.t, os.RemoveAll(s.at("Red")))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			require.NoError(t, os.RemoveAll(s.at("Red")))
			s.loseStores()
			s.sync()
			require.Contains(t, s.told("Red"), "Its folder was at Red")

			answer(s)
			s.write("mine.txt", "own-new")
			s.sync()

			assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own mine.txt=own-new", s.here())
			assert.Equal(t, "Blue-> docs/ docs/a.txt=own mine.txt=own-new", s.cloud.tree(ownRoot))
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
		})
	}
}

// Validates: R-2.4.22
//
// The user leaves a shared folder that is asked for out of the sync: nothing waits for
// it, until it is to be synced again.
func TestRunOnce_ASharedFolderThatIsLeftOutIsNotAskedFor(t *testing.T) {
	s := newSyncedSharedFolders(t)
	require.NoError(t, os.RemoveAll(s.at("Red")))
	s.loseStores()
	s.sync()
	require.Contains(t, s.told("Red"), "Its folder was at Red")

	ignored := s.cfg.StandaloneMounts[0].ContentFilter.IgnoredDirs
	s.cfg.StandaloneMounts[0].ContentFilter.IgnoredDirs = []string{"Red"}
	s.write("mine.txt", "own-new")
	s.sync()

	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own mine.txt=own-new", s.cloud.tree(ownRoot))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own mine.txt=own-new", s.here())

	s.cfg.StandaloneMounts[0].ContentFilter.IgnoredDirs = ignored
	s.sync()

	assert.Contains(t, s.told("Red"), "Its folder was at Red")
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
}

// Validates: R-2.4.22, R-2.5.5
//
// Nothing is left of what sync recorded, as on a new computer with the files brought
// along. A folder at a shortcut's place is the shared one if all that is in it is.
func TestRunOnce_WithNoRecordTheFolderAtItsPlaceIsKnownByWhatIsInIt(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(s *sharedFolders)
		red    string
		told   string
	}{
		"it is as it was":    {before: func(*sharedFolders) {}, red: "Red/ Red/red.txt=of-red"},
		"it lacks a file":    {before: func(s *sharedFolders) { require.NoError(s.t, os.Remove(s.at("Red/red.txt"))) }, red: "Red/ Red/red.txt=of-red"},
		"it is not there":    {before: func(s *sharedFolders) { require.NoError(s.t, os.RemoveAll(s.at("Red"))) }, red: "Red/ Red/red.txt=of-red"},
		"a file more":        {before: func(s *sharedFolders) { s.write("Red/new.txt", "red-new") }, red: "Red/ Red/new.txt=red-new Red/red.txt=of-red", told: "Red/new.txt"},
		"a folder more":      {before: func(s *sharedFolders) { s.write("Red/in/new.txt", "red-new") }, red: "Red/ Red/in/ Red/in/new.txt=red-new Red/red.txt=of-red", told: "Red/in"},
		"another size":       {before: func(s *sharedFolders) { s.write("Red/red.txt", "red-edited") }, red: "Red/ Red/red.txt=red-edited", told: "Red/red.txt"},
		"only other content": {before: func(s *sharedFolders) { s.write("Red/red.txt", "my-red") }, red: "Red/ Red/red.txt=my-red", told: "Red/red.txt"},
		"OneDrive does not say what is in it": {
			before: func(s *sharedFolders) { s.cloud.edit(func() { s.cloud.silent["red"] = true }) },
			red:    "Red/ Red/red.txt=of-red", told: "could not be read",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			tc.before(s)
			s.loseDataDir()

			s.sync()

			assert.Equal(t, "Blue/ Blue/blue.txt=of-blue "+tc.red+" docs/ docs/a.txt=own", s.here())
			assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot), "nothing of a friend's, or of the user's, goes anywhere new")
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
			assert.Contains(t, s.told("Red"), tc.told)
			if tc.told == "" {
				assert.Empty(t, s.told("Red"))
			}
		})
	}
}

// Validates: R-2.4.22, R-2.5.5
//
// A file that cannot be read may hold anything, also what no friend may see.
func TestRunOnce_WithNoRecordAFolderWithAFileNobodyCanReadIsNotTaken(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads every file")
	}
	s := newSyncedSharedFolders(t)
	require.NoError(t, os.Chmod(s.at("Red/red.txt"), 0))
	s.loseDataDir()

	s.sync()

	assert.Contains(t, s.told("Red"), "Red/red.txt")
	require.NoError(t, os.Chmod(s.at("Red/red.txt"), 0o600))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
}

// Validates: R-2.4.22
//
// A damaged record says nothing, and least of all that there are no shared folders.
func TestRunOnce_ADamagedRecordIsMadeAnew(t *testing.T) {
	for name, damage := range map[string]func(record string) string{
		"cut off":                  func(record string) string { return record[:len(record)/2] },
		"empty":                    func(string) string { return "" },
		"no value":                 func(string) string { return "null" },
		"a list of nothing":        func(string) string { return "[]" },
		"a field has another name": func(r string) string { return strings.ReplaceAll(r, `"BindingItemID"`, `"Binding"`) },
		"a field is not there":     func(r string) string { return strings.ReplaceAll(r, `"RemoteIsFolder":true,`, "") },
		"it has no version":        func(r string) string { return strings.Replace(r, `"Version":1,`, "", 1) },
		"a letter is another one":  func(r string) string { return strings.Replace(r, `"LocalPath":"Red"`, `"LocalPath":"Rod"`, 1) },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			file := config.SharedFoldersPath(s.driveStatePath())
			record, err := os.ReadFile(file) //nolint:gosec // a file in the test's own data folder
			require.NoError(t, err)
			damaged := damage(string(record))
			require.NotEqual(t, string(record), damaged)
			require.NoError(t, os.WriteFile(file, []byte(damaged), 0o600))

			s.sync()
			s.write("Red/new.txt", "red-new")
			s.sync()

			assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
			assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
		})
	}
}

// Validates: R-2.4.19, R-2.4.22, R-2.5.5
//
// Two folders have each other's names when what is recorded is lost, or the user
// moves the sync folder. The names say the opposite of what is in them,
// and the two sync side by side.
//
//stress:repeat
func TestRunOnce_NoFriendsFilesGoToAnother(t *testing.T) {
	for name, tc := range map[string]struct {
		lose            func(s *sharedFolders)
		here, redFolder string
	}{
		"the stores are lost": {
			lose: (*sharedFolders).loseStores, redFolder: "Blue",
			here: "Blue/ Blue/red.txt=of-red Red/ Red/blue.txt=of-blue docs/ docs/a.txt=own",
		},
		"the sync folder was renamed": {
			lose: func(s *sharedFolders) {
				require.NoError(s.t, os.Rename(s.at(""), s.at("")+"-new"))
				s.cfg.StandaloneMounts[0].SyncRoot += "-new"
				require.NoError(s.t, syncstore.RebindSyncRoot(s.t.Context(), s.driveStatePath(), s.cfg.Logger))
			},
			redFolder: "Blue",
			here:      "Blue/ Blue/red.txt=of-red Red/ Red/blue.txt=of-blue docs/ docs/a.txt=own",
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.move("Red", "x")
			s.move("Blue", "Red")
			s.move("x", "Blue")
			tc.lose(s)

			s.sync()

			assert.Equal(t, tc.here, s.here())

			s.write(tc.redFolder+"/new.txt", "red-new")
			s.sync()

			assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
			assert.Equal(t, "blue.txt=of-blue", s.cloud.tree("blue"))
			assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
		})
	}
}

// Validates: R-2.4.22
//
// The same, but the sync folder was copied, so no folder is known. Each is at
// another's place, and the drive waits until the user puts something else there.
func TestRunOnce_CopiedFoldersUnderEachOthersNamesWait(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "x")
	s.move("Blue", "Red")
	s.move("x", "Blue")
	s.moveSyncFolder()

	s.sync()

	assert.Contains(t, s.told("Red"), "Its folder was at Red")
	assert.Contains(t, s.told("Blue"), "Its folder was at Blue")
	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))

	require.NoError(t, os.Rename(s.at("Red"), filepath.Join(t.TempDir(), "Red")))
	require.NoError(t, os.Rename(s.at("Blue"), filepath.Join(t.TempDir(), "Blue")))
	require.NoError(t, os.Mkdir(s.at("Red"), 0o700))
	require.NoError(t, os.Mkdir(s.at("Blue"), 0o700))
	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
}

// Validates: R-2.4.22
//
// The user moved the shared folder, put a folder with files of their own where it
// was, and then copied the whole sync folder. Nothing of the drive syncs until they
// say which folder is the shared one, so its files do not go into their own drive.
func TestRunOnce_AMovedSyncFolderTakesNoFolderByItsPath(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "docs/Red")
	s.write("Red/secret.txt", "own-secret")
	s.moveSyncFolder()

	s.sync()

	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/secret.txt=own-secret docs/ docs/Red/ docs/Red/red.txt=of-red docs/a.txt=own",
		s.here())
	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Contains(t, s.told("Red"), "Its folder was at Red")

	require.NoError(t, os.Rename(s.at("Red"), filepath.Join(t.TempDir(), "Red")))
	s.move("docs/Red", "Red")
	s.write("mine.txt", "own-new")
	s.sync()

	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own mine.txt=own-new", s.cloud.tree(ownRoot))
	assert.Empty(t, s.told("Red"))
}

// Validates: R-2.4.22
//
// The store is lost while the shortcut has a temporary name of sync's own.
func TestRunOnce_ATemporaryNameIsNoPlaceOnceTheStoreIsLost(t *testing.T) {
	s := newSyncedSharedFolders(t)
	aside := (&syncshortcut.ShortcutRootRecord{BindingItemID: redLink}).TemporaryPlace(0)
	s.cloud.edit(func() { s.cloud.move(redLink, ownRoot, aside.Name) })
	s.loseStores()

	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
	assert.NotContains(t, s.cloud.tree(ownRoot), "red.txt", "a friend's file is not the user's own")
}

// Validates: R-2.4.19, R-2.4.22
//
// The user gives a shared folder a name like the temporary ones, on either side, or has a
// folder of their own with one: it is a name like any other.
func TestRunOnce_ANameLikeATemporaryOneIsTheUsers(t *testing.T) {
	const name = ".shared-folder-set-aside-0"
	const online = name + "-> Blue-> docs/ docs/a.txt=own"
	for side, tc := range map[string]struct {
		rename func(s *sharedFolders)
		online string
	}{
		"renamed here":        {rename: func(s *sharedFolders) { s.move("Red", name) }, online: online},
		"renamed on OneDrive": {rename: func(s *sharedFolders) { s.cloud.edit(func() { s.cloud.move(redLink, ownRoot, name) }) }, online: online},
		"renamed here, and a folder of the user's own is where it was": {
			rename: func(s *sharedFolders) {
				s.move("Red", name)
				s.write("Red/mine.txt", "own-new")
			},
			online: name + "-> Blue-> Red/ Red/mine.txt=own-new docs/ docs/a.txt=own",
		},
	} {
		t.Run(side, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			tc.rename(s)

			s.sync()
			s.sync()

			assert.Equal(t, tc.online, s.cloud.tree(ownRoot))
			assert.Contains(t, s.here(), name+"/red.txt=of-red")
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
			assert.Empty(t, s.told(name))
		})
	}
}

// Validates: R-2.4.19
//
// The user moved Red's folder to docs/New here, and somebody added a shortcut to
// another folder there on OneDrive before the next sync.
func TestRunOnce_AShortcutAddedWhereASharedFolderGoesKeepsItsName(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
		s.cloud.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
		s.cloud.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownFolder, name: "New", target: "green"})
	})
	s.move("Red", "docs/New")

	s.sync()

	assert.Equal(t, "Blue-> Red-> docs/ docs/New-> docs/a.txt=own", s.cloud.tree(ownRoot), "no shortcut is left under a temporary name")
	assert.Equal(t, "docs/New", strings.TrimPrefix(s.placeOf("link-green"), "/"))
	for _, told := range []string{s.told("Red"), s.told("New")} {
		if told != "" {
			assert.Contains(t, told, "docs/New", "what waits says for what")
		}
	}
	assert.NotContains(t, s.cloud.tree("green")+s.cloud.tree("red"), "own")
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "green.txt=of-green", s.cloud.tree("green"))
}

// placeOf is the path of an item on the user's drive.
func (s *sharedFolders) placeOf(id string) string {
	s.cloud.mu.Lock()
	defer s.cloud.mu.Unlock()
	at := ""
	for item := s.cloud.items[id]; item.parent != ""; item = s.cloud.items[item.parent] {
		at = "/" + item.name + at
	}

	return at
}

// Validates: R-2.4.23
//
// The shortcut was removed on OneDrive and came back before sync found the folder
// here, which was where it does not look. It is still the shared folder's.
func TestRunOnce_ASharedFolderNotFoundWhileItsShortcutWasAwayIsStillKnown(t *testing.T) {
	for name, tc := range map[string]struct {
		hide, show func(s *sharedFolders)
	}{
		"moved to an ignored folder": {
			hide: func(s *sharedFolders) { s.move("docs/Red", "private/Red") },
			show: func(s *sharedFolders) { s.move("private/Red", "Old") },
		},
		"in a folder that cannot be read": {
			hide: func(s *sharedFolders) {
				require.NoError(s.t, os.Chmod(s.at("docs"), 0))
			},
			show: func(s *sharedFolders) { require.NoError(s.t, os.Chmod(s.at("docs"), 0o700)) }, //nolint:gosec // a folder
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cloud.edit(func() { s.cloud.move(redLink, ownFolder, "Red") })
			s.sync()
			s.write("docs/Red/new.txt", "red-new")
			tc.hide(s)
			t.Cleanup(func() { assert.NoError(t, os.Chmod(s.at("docs"), 0o700)) }) //nolint:gosec // a folder

			var link friendsItem
			s.cloud.edit(func() { link = s.cloud.remove(redLink) })
			s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
			s.cloud.edit(func() { s.cloud.put(&link) })
			s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
			assert.NotContains(t, s.told("Red"), "move or rename that one", "nothing says that the folder is another's")

			tc.show(s)
			s.sync()

			assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
			assert.NotContains(t, s.cloud.tree(ownRoot), "red.txt")
			assert.Empty(t, s.told(filepath.Base(s.placeOf(redLink))))
		})
	}
}

// Validates: R-2.4.19
//
// In one step here, docs, which holds Red, took the name of Blue, Red the name of
// docs, and Blue the place that Red had: a ring through a folder of the user's own.
func TestRunOnce_ARingThroughTheUsersOwnFolderComesApart(t *testing.T) {
	s := newSharedFolders(t)
	s.cloud.edit(func() { s.cloud.move(redLink, ownFolder, "Red") })
	s.sync()
	s.move("docs/Red", "x")
	s.move("Blue", "y")
	s.move("docs", "Blue")
	s.move("x", "docs")
	s.move("y", "Blue/Red")
	want := s.here()

	s.sync()

	assert.Equal(t, want, s.here())
	assert.Equal(t, "Blue/ Blue/Red-> Blue/a.txt=own docs->", s.cloud.tree(ownRoot))
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "blue.txt=of-blue", s.cloud.tree("blue"))
	assert.Empty(t, s.told("Red")+s.told("docs"))
}

// Validates: R-2.4.19, R-2.4.23
//
// The user deleted Red and moved Blue to its place: what is there is not a folder
// that came back.
func TestRunOnce_ASharedFolderGoesWhereADeletedOneWas(t *testing.T) {
	s := newSyncedSharedFolders(t)
	require.NoError(t, os.RemoveAll(s.at("Red")))
	s.move("Blue", "Red")

	s.sync()

	assert.Equal(t, "Red/ Red/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
	assert.Empty(t, s.told("Red"))
}

// Validates: R-2.4.21
//
// The place that the shared folder got here went to a folder of the user's own on
// OneDrive, which stays there: the shared folder goes back.
func TestRunOnce_ASharedFolderGivesWayToAFolderRenamedOnOneDrive(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "pics")
	s.cloud.edit(func() { s.cloud.move(ownFolder, ownRoot, "pics") })

	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red pics/ pics/a.txt=own", s.here())
	assert.Equal(t, "Blue-> Red-> pics/ pics/a.txt=own", s.cloud.tree(ownRoot))
	assert.Empty(t, s.told("Red"))
}

// Validates: R-2.4.19
//
// Blue went into a folder that is new here, and Red to the place of Blue. The
// shortcut of Blue waits for that folder, and Red's for the place it leaves.
func TestRunOnce_ASharedFolderWaitsForOneThatGoesIntoANewFolder(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Blue", "new/Blue")
	s.move("Red", "Blue")
	want := s.here()

	s.sync()

	assert.Equal(t, want, s.here())
	assert.Equal(t, "Blue-> docs/ docs/a.txt=own new/ new/Blue->", s.cloud.tree(ownRoot))
	assert.Empty(t, s.told("Blue"))
}

// Validates: R-2.4.18
//
// The shared folder keeps its place on OneDrive and goes on syncing while its folder
// here has a name that OneDrive refuses, and status says that it is the name.
func TestRunOnce_ANameThatOneDriveRefusesIsSaid(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.move("Red", "Red:1")
	s.write("Red:1/new.txt", "red-new")

	s.sync()

	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Contains(t, s.told("Red"), "Red:1")
	assert.Contains(t, s.told("Red"), "name")
}

// Validates: R-2.4.10, R-2.4.21
//
// The folder of one friend's went into that of another, alone or with a folder of
// the user's around it: the other friend's sync leaves it out.
func TestRunOnce_ASharedFolderInAnotherIsNotUploadedThere(t *testing.T) {
	for name, tc := range map[string]struct {
		in, from, to string
		blue         string
	}{
		"alone":                          {from: "Red", to: "Blue/Red", blue: "blue.txt=of-blue"},
		"in a folder that is the user's": {in: ownFolder, from: "docs", to: "Blue/docs", blue: "blue.txt=of-blue docs/ docs/a.txt=own"},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			if tc.in != "" {
				s.cloud.edit(func() { s.cloud.move(redLink, tc.in, "Red") })
			}
			s.sync()
			s.move(tc.from, tc.to)

			s.sync()

			assert.Equal(t, tc.blue, s.cloud.tree("blue"))
			assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
			assert.Contains(t, s.cloud.tree(ownRoot), "Red->")
			assert.Contains(t, s.told("Red"), "Blue/")
		})
	}
}

// Validates: R-2.4.8, R-2.4.26
//
// The user's filters exclude the folder that the shortcut went to, and then the
// shortcut is removed: what is here of the friend's is not the user's own.
func TestRunOnce_ASharedFolderMovedWhereSyncDoesNotLookThenRemoved(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "private", drive: ownDrive, parent: ownRoot, name: "private", folder: true})
		s.cloud.move(redLink, "private", "Red")
	})
	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})
	assert.Contains(t, s.told("Red"), "private", "status says why it is not at its shortcut's place")
	s.write("Red/new.txt", "red-new")
	s.cloud.edit(func() { s.cloud.remove(redLink) })

	s.sync()

	assert.Equal(t, "Blue-> docs/ docs/a.txt=own private/", s.cloud.tree(ownRoot))
	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"), "its last change is synced")
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
}

// Validates: R-2.4.26
//
// A new shortcut in a folder that is not synced gets no folder here, and status
// says so.
func TestRunOnce_AShortcutInAnExcludedFolderSaysWhyItHasNoFolder(t *testing.T) {
	s := newSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "private", drive: ownDrive, parent: ownRoot, name: "private", folder: true})
		s.cloud.move(redLink, "private", "Red")
	})

	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
	assert.Contains(t, s.told("Red"), "private")
}

// Validates: R-2.4.8
//
// The shortcut went into a folder that was then deleted, all before one sync:
// OneDrive's change list tells of that folder alone.
func TestRunOnce_AShortcutDeletedWithTheFolderItWentInto(t *testing.T) {
	s := newSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "own-pics", drive: ownDrive, parent: ownRoot, name: "pics", folder: true})
	})
	s.sync()
	s.cloud.edit(func() { s.cloud.move(redLink, "own-pics", "Red"); s.cloud.remove("own-pics") })

	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
}

// Validates: R-2.4.23
//
// Sync follows a link to a folder on another disk, the shared folder went there, and
// the disk is unplugged. It was not looked for there, so it is not gone.
func TestRunOnce_ASharedFolderBehindALinkThatLeadsNowhereIsNotGone(t *testing.T) {
	s := newSharedFolders(t)
	s.cfg.StandaloneMounts[0].ContentFilter.FollowSymlinks = true
	disk := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(disk, "data"), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(disk, "data"), s.at("ext")))
	s.sync()
	require.NoError(t, os.Rename(s.at("Red"), filepath.Join(disk, "data", "Red")))
	require.NoError(t, os.Rename(filepath.Join(disk, "data"), filepath.Join(disk, "unplugged")))

	s.sync()

	assert.Contains(t, s.cloud.tree(ownRoot), "Red->")
	assert.NotEmpty(t, s.told("Red"))
}

// Validates: R-2.4.10
//
// A second shortcut to a shared folder waits and says which one syncs it. It takes over
// once that one is removed, though nothing changed of itself.
func TestRunOnce_ASecondShortcutToASharedFolderWaitsForTheFirst(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "link-again", drive: ownDrive, parent: ownRoot, name: "Again", target: "red"})
	})
	s.sync()

	require.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
	require.Contains(t, s.told("Again"), "Another shortcut to the same shared folder already syncs at Red")
	require.Empty(t, s.told("Red"))

	s.cloud.edit(func() { s.cloud.remove(redLink) })
	s.sync()

	assert.Equal(t, "Again/ Again/red.txt=of-red Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
	assert.Empty(t, s.told("Again"))
}

// Validates: R-2.4.19
//
// The two shortcuts were made to lead to each other's folder. Each folder here
// belongs to what it was synced with.
func TestRunOnce_ShortcutsThatLeadElsewhereGetFoldersOfTheirOwn(t *testing.T) {
	for name, drive := range map[string]string{"on two drives": blueDrive, "on one drive": redDrive} {
		t.Run(name, func(t *testing.T) {
			s := newSharedFolders(t)
			s.cloud.edit(func() {
				s.cloud.items["blue"].drive, s.cloud.items["blue"].parent = drive, friendsRoot(drive)
				s.cloud.in("blue")[0].drive = drive
			})
			s.sync()
			s.write("Red/new.txt", "red-new")
			s.write("Blue/new.txt", "blue-new")
			s.cloud.edit(func() {
				red, blue := s.cloud.items[redLink], s.cloud.items["link-blue"]
				red.target, blue.target = blue.target, red.target
				s.cloud.changed(red)
				s.cloud.changed(blue)
			})

			s.sync()
			s.sync()

			assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
			assert.Equal(t, "blue.txt=of-blue new.txt=blue-new", s.cloud.tree("blue"))
			assert.Equal(t, "Blue/ Blue/new.txt=red-new Blue/red.txt=of-red Red/ Red/blue.txt=of-blue Red/new.txt=blue-new docs/ docs/a.txt=own",
				s.here())
		})
	}
}

// Validates: R-2.4.23, R-6.2.5
//
// Everything in the sync folder is gone, as when a disk is swapped. The shortcuts are
// held with the drive's own deletes, and one confirmation lets all of them go.
func TestRunOnce_ShortcutsAreHeldWithTheDeletesOfAnEmptiedFolder(t *testing.T) {
	s := newSyncedSharedFolders(t)
	for _, name := range []string{"Red", "Blue", "docs"} {
		require.NoError(t, os.RemoveAll(s.at(name)))
	}

	s.sync()

	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Contains(t, s.told("Red"), "confirm")

	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{ConfirmDeletes: true})

	assert.Empty(t, s.cloud.tree(ownRoot))
	assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"), "the friend loses nothing")
}

// Validates: R-2.4.18
//
// A one-way sync does not run a removed folder's last sync, so status does not say
// that its changes are syncing.
func TestRunOnce_ARemovedFolderWaitsForATwoWaySync(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("Red/new.txt", "red-new")
	s.cloud.edit(func() { s.cloud.remove(redLink) })

	s.syncOnce(syncdomain.SyncDownloadOnly, syncengine.RunOptions{})

	assert.NotContains(t, s.told("Red"), "are syncing")
	assert.Contains(t, s.told("Red"), "until a two-way sync")
	assert.Equal(t, "Blue-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))

	s.sync()

	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
}

// Validates: R-2.4.22
//
// A shortcut that is new says nothing about folders elsewhere: a copy of its files
// that the user has is the user's own, and stays where it is.
func TestRunOnce_ANewShortcutLeavesTheUsersFoldersAlone(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("mine/green.txt", "of-green")
	s.write("mine/diary.txt", "own-diary")
	s.write("copy/green.txt", "of-green")
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
		s.cloud.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
		s.cloud.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownRoot, name: "Green", target: "green"})
	})

	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

	s.sync()
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Green/ Green/green.txt=of-green Red/ Red/red.txt=of-red "+
		"copy/ copy/green.txt=of-green docs/ docs/a.txt=own mine/ mine/diary.txt=own-diary mine/green.txt=of-green", s.here())
	assert.Equal(t, "Blue-> Green-> Red-> copy/ copy/green.txt=of-green docs/ docs/a.txt=own "+
		"mine/ mine/diary.txt=own-diary mine/green.txt=of-green", s.cloud.tree(ownRoot))
	assert.Equal(t, "green.txt=of-green", s.cloud.tree("green"))
}

// Validates: R-2.4.22
//
// The user has a folder of their own where a new shared folder is to go. It waits for
// that place, and takes no copy of its files elsewhere instead.
func TestRunOnce_ANewShortcutWhosePlaceIsTakenTakesNoOtherFolder(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("Green/plan.txt", "own-plan")
	s.write("copy/green.txt", "of-green")
	s.cloud.edit(func() {
		s.cloud.put(&friendsItem{id: "green", drive: redDrive, parent: friendsRoot(redDrive), name: "green", folder: true})
		s.cloud.put(&friendsItem{drive: redDrive, parent: "green", name: "green.txt", content: "of-green"})
		s.cloud.put(&friendsItem{id: "link-green", drive: ownDrive, parent: ownRoot, name: "Green", target: "green"})
	})

	s.sync()

	assert.NotEmpty(t, s.told("Green"))
	assert.Equal(t, "Blue-> Green-> Red-> copy/ copy/green.txt=of-green docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Equal(t, "green.txt=of-green", s.cloud.tree("green"))
	assert.Contains(t, s.here(), "Green/plan.txt=own-plan")
}

// Validates: R-2.4.22, R-2.4.8
//
// OneDrive no longer lets the user at the shared folder when the record is lost. No
// folder here waits for that, and once it is open again its folder is found.
func TestRunOnce_ASharedFolderThatIsClosedHoldsNothing(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("Mine/x.txt", "own-new")
	s.cloud.edit(func() { s.cloud.closed["red"] = true })
	s.loseDataDir()

	s.sync()

	assert.Contains(t, s.cloud.tree(ownRoot), "Mine/x.txt=own-new")
	assert.Contains(t, s.told("Red"), "could not be read")

	s.cloud.edit(func() { s.cloud.closed["red"] = false })
	s.sync()

	assert.Empty(t, s.told("Red"))
	s.write("Red/new.txt", "red-new")
	s.sync()
	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
}

// Validates: R-2.4.22
//
// A shared folder whose folder may be the one here says how to end the wait without
// anything of a friend's becoming the user's own.
func TestRunOnce_TheAdviceForAWaitingFolderEndsTheWait(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.write("Red/red.txt", "red-edited")
	s.loseDataDir()
	s.sync()
	require.Contains(t, s.told("Red"), "Move Red out of the sync folder")

	require.NoError(t, os.Rename(s.at("Red"), filepath.Join(t.TempDir(), "Red")))
	s.sync()

	assert.Empty(t, s.told("Red"))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
}

// Validates: R-2.4.22, R-2.4.8
//
// The user's filters exclude the shared folder's place, and the shortcut is removed.
// The folder stays and is never the user's own. Once it is where sync looks, it goes
// as the folder of any removed shortcut does: its last changes sync first.
func TestRunOnce_AFolderLeftWhereSyncDoesNotLookIsNeverUploaded(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cfg.StandaloneMounts[0].ContentFilter.IgnoredDirs = []string{"Red"}
	s.sync()
	s.cloud.edit(func() { s.cloud.remove(redLink) })
	s.sync()
	require.Contains(t, s.here(), "Red/red.txt=of-red", "what is excluded is never touched")
	assert.Contains(t, s.told("Red"), "delete it if you do not need it")

	s.move("Red", "docs/Crew")
	s.write("docs/Crew/new.txt", "red-new")
	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "Blue-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))

	views, err := syncstore.ReadShortcutRootStatusSnapshot(s.driveStatePath(),
		s.cfg.StandaloneMounts[0].CanonicalID.String(), s.at(""))
	require.NoError(t, err)
	assert.Len(t, views, 1, "only Blue is left")
}

// Validates: R-2.4.22, R-2.4.8
//
// The same, but the shortcut is added again: its folder is still known, and goes
// where the shortcut is.
func TestRunOnce_AShortcutAddedAgainFindsTheFolderThatWasLeft(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cfg.StandaloneMounts[0].ContentFilter.IgnoredDirs = []string{"Red"}
	s.sync()
	var link friendsItem
	s.cloud.edit(func() { link = s.cloud.remove(redLink) })
	s.sync()
	s.move("Red", "docs/Crew")
	s.cfg.StandaloneMounts[0].ContentFilter.IgnoredDirs = nil
	s.cloud.edit(func() { s.cloud.put(&link) })

	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
	assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
}

// Validates: R-2.4.8
//
// A friend shares the folder no more. What is here stays, with what is unsynced.
func TestRunOnce_ASharedFolderThatIsSharedNoMoreKeepsWhatIsHere(t *testing.T) {
	for name, withdraw := range map[string]func(*friendsCloud){
		"OneDrive forbids it":       func(c *friendsCloud) { c.closed["red"] = true },
		"OneDrive does not find it": func(c *friendsCloud) { c.drop("red") },
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.write("Red/red.txt", "red-edited")
			s.write("Red/new.txt", "red-new")
			s.cloud.edit(func() { withdraw(s.cloud) })

			s.sync()

			assert.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/new.txt=red-new Red/red.txt=red-edited docs/ docs/a.txt=own", s.here())
			assert.Equal(t, "Blue-> Red-> docs/ docs/a.txt=own", s.cloud.tree(ownRoot))
		})
	}
}

// Validates: R-2.4.8, R-2.4.26
//
// Nobody has seen what OneDrive makes of a shortcut's item that is moved to another
// folder. If the shortcut is a new item there, the shared folder is still the same one,
// and what is unsynced in it goes to the friend and to nobody else.
func TestRunOnce_AShortcutThatIsAnotherItemOnceItMovedLosesNothing(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() { s.cloud.remakesShortcuts = true })
	s.move("Red", "docs/Red")
	s.write("docs/Red/new.txt", "red-new")

	s.sync()
	s.sync()

	assert.Equal(t, "Blue-> docs/ docs/Red-> docs/a.txt=own", s.cloud.tree(ownRoot))
	assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/Red/ docs/Red/new.txt=red-new docs/Red/red.txt=of-red docs/a.txt=own", s.here())
}

// Validates: R-2.4.8
//
// Nobody has seen OneDrive find a shortcut by its item ID. If it does not, that says
// nothing of a shortcut that its folder's listing has, and one that listing does not
// have either is gone.
func TestRunOnce_AShortcutNoRequestByIDFindsStaysWhileItIsListed(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.hidesShortcuts = true
		s.cloud.put(&friendsItem{id: "own-old", drive: ownDrive, parent: ownRoot, name: "old", folder: true})
	})
	s.sync()

	s.cloud.edit(func() { s.cloud.remove("own-old") })
	s.sync()

	require.Equal(t, "Blue/ Blue/blue.txt=of-blue Red/ Red/red.txt=of-red docs/ docs/a.txt=own", s.here())
	s.cloud.edit(func() { s.cloud.remove(redLink) })
	s.sync()

	assert.Equal(t, "Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own", s.here())
}

// Validates: R-2.4.26
//
// OneDrive answers the move of a shortcut with the item, which is where it was.
func TestRunOnce_AMoveOfAShortcutThatIsNotMadeIsSaid(t *testing.T) {
	for name, to := range map[string]string{"another name": "Crew", "another folder": "docs/Red"} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			s.cloud.edit(func() { s.cloud.ignoresMoves = true })
			s.move("Red", to)
			s.write(to+"/new.txt", "red-new")

			s.sync()

			assert.Contains(t, s.told("Red"), syncshortcut.WaitsForMoveShortcut)
			assert.Equal(t, "new.txt=red-new red.txt=of-red", s.cloud.tree("red"))
			s.cloud.edit(func() { s.cloud.ignoresMoves = false })
			s.sync()
			assert.Equal(t, "/"+to, s.placeOf(redLink))
		})
	}
}

// Validates: R-2.4.22
//
// The sync folder was copied to another disk. A shared folder's folder at its place
// with something that differs waits alone, and what it waits for names the file: that it
// is that folder is known by what was synced there. The drive stops for one that is not
// there, or of which nothing is left as it was.
func TestRunOnce_ACopiedFolderThatDiffersWaitsAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(s *sharedFolders)
		stops  bool
		here   string
		told   []string
	}{
		"a friend edited a file": {
			change: func(s *sharedFolders) {
				s.cloud.edit(func() {
					item := s.cloud.named("red", "red.txt")
					item.content = "of-red-2"
					s.cloud.changed(item)
				})
			},
			here: "Red/ Red/red.txt=of-red", told: []string{"Red/red.txt", "Move Red out of the sync folder"},
		},
		"the user edited a file": {
			change: func(s *sharedFolders) {
				s.cloud.edit(func() { s.cloud.put(&friendsItem{drive: redDrive, parent: "red", name: "two.txt", content: "2"}) })
				s.sync()
				s.write("Red/red.txt", "red-edited")
			},
			here: "Red/ Red/red.txt=red-edited Red/two.txt=2", told: []string{"Red/red.txt", "Move Red out of the sync folder"},
		},
		"the user edited every file": {
			change: func(s *sharedFolders) { s.write("Red/red.txt", "red-edited") },
			stops:  true, here: "Red/ Red/red.txt=red-edited", told: []string{"cannot tell that what is at Red now is that folder"},
		},
		"the friend shares it no more": {
			change: func(s *sharedFolders) { s.cloud.edit(func() { s.cloud.closed["red"] = true }) },
			here:   "Red/ Red/red.txt=of-red", told: []string{"could not be read"},
		},
		"another folder is at its place": {
			change: func(s *sharedFolders) { s.move("Red", "Crew"); s.write("Red/mine.txt", "own-mine") },
			stops:  true, here: "Crew/ Crew/red.txt=of-red Red/ Red/mine.txt=own-mine",
			told: []string{"Its folder was at Red", "If it is not, move it out of the sync folder"},
		},
		"the friend shares it no more, and it is not there": {
			change: func(s *sharedFolders) {
				s.cloud.edit(func() { s.cloud.closed["red"] = true; s.cloud.changed(s.cloud.items[redLink]) })
				s.sync()
				s.move("Red", "Crew")
			},
			stops: true, here: "Crew/ Crew/red.txt=of-red", told: []string{"Its folder was at Red", "Nothing of this drive syncs"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSyncedSharedFolders(t)
			tc.change(s)
			s.moveSyncFolder()
			s.write("docs/new.txt", "own-new")

			s.sync()

			own := "Blue-> Red-> docs/ docs/a.txt=own"
			if !tc.stops {
				own += " docs/new.txt=own-new"
			}
			words := strings.Fields("Blue/ Blue/blue.txt=of-blue docs/ docs/a.txt=own docs/new.txt=own-new " + tc.here)
			slices.Sort(words)
			here := strings.Fields(s.here())
			slices.Sort(here)
			assert.Equal(t, words, here)
			assert.Equal(t, own, s.cloud.tree(ownRoot))
			for _, words := range tc.told {
				assert.Contains(t, s.told("Red"), words)
			}
		})
	}
}

// Validates: R-2.4.8
//
// A shortcut is deleted and restored between two syncs, and the change list tells of
// the delete last.
func TestRunOnce_ADeleteToldLastDoesNotRemoveAShortcutThatIsThere(t *testing.T) {
	s := newSyncedSharedFolders(t)
	s.cloud.edit(func() {
		s.cloud.deletesLast = true
		link := s.cloud.remove(redLink)
		s.cloud.put(&link)
	})

	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

	assert.Empty(t, s.told("Red"), "it is known, and syncs")
	assert.Contains(t, s.here(), "Red/red.txt=of-red")
}

// Validates: R-2.4.23, R-6.2.5
//
// All there is here is gone, the user's folder docs with a shared folder in it. The
// hold keeps docs and what is in it with the shortcut.
func TestRunOnce_AFolderIsHeldWithTheSharedFolderInIt(t *testing.T) {
	s := newSharedFolders(t)
	s.cloud.edit(func() { s.cloud.move(redLink, ownFolder, "Red") })
	s.sync()
	online := s.cloud.tree(ownRoot)
	for _, name := range []string{"docs", "Blue"} {
		require.NoError(t, os.RemoveAll(s.at(name)))
	}

	s.sync()

	assert.Equal(t, online, s.cloud.tree(ownRoot))
	assert.Empty(t, s.here())
}

// The user signs out, with logout --purge, while a single run syncs their drive. What
// they changed in a shared folder does not go to the friend after that, though the run
// still holds the sign-in it read before.
//
// Validates: R-3.7.5
func TestRunOnce_ASharedFolderOfAnAccountSignedOutMeanwhileIsNotSynced(t *testing.T) {
	s := newSyncedSharedFolders(t)
	account := s.cfg.StandaloneMounts[0].TokenOwnerCanonical
	s.cfg.AccountInCatalog = func(account driveid.CanonicalID) error {
		catalog, err := config.LoadCatalogForDataDir(s.cfg.DataDir)
		if err != nil {
			return fmt.Errorf("load catalog: %w", err)
		}
		if _, found := catalog.AccountByCanonicalID(account); !found {
			return graph.ErrNotLoggedIn
		}

		return nil
	}
	var isSignedOut atomic.Bool
	s.cfg.Runtime.TokenSourceFn = func(path string, logger *slog.Logger) (graph.TokenSource, error) {
		if isSignedOut.Load() {
			return nil, graph.ErrNotLoggedIn
		}

		return stubTokenSourceFn(path, logger)
	}
	s.cfg.ActivityHook = func(MountActivity) {
		if !isSignedOut.Swap(true) {
			assert.NoError(t, config.ApplyPurgeLogout(t.Context(), s.cfg.DataDir, account))
		}
	}
	s.write("docs/a.txt", "own-2")
	s.write("Red/red.txt", "of-me")

	s.syncOnce(syncdomain.SyncBidirectional, syncengine.RunOptions{})

	require.True(t, isSignedOut.Load())
	assert.Equal(t, "red/ red/red.txt=of-red", s.cloud.tree(friendsRoot(redDrive)))
	assert.Contains(t, s.here(), "Red/red.txt=of-me")
}
