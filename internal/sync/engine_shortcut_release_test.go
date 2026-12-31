package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	slashpath "path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// The release tests run a removed shared folder's final drain on a synced
// tree: Docs/a.txt, Docs/sub/b.txt and top.txt, five synced rows.
const (
	releaseFileA        = "Docs/a.txt"
	releaseFileB        = "Docs/sub/b.txt"
	releaseFileTop      = "top.txt"
	releaseContentA     = "a\n"
	releaseSyncedRows   = 5
	releaseSyncedFolder = "Docs"
)

// newReleaseRemote is the shared folder of the release tests.
func newReleaseRemote(t *testing.T) *moveScenarioRemote {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", releaseSyncedFolder)
	remote.addFolder("item-sub", "item-docs", "sub")
	remote.addFile(t, "item-a", "item-docs", "a.txt", releaseContentA)
	remote.addFile(t, "item-b", "item-sub", "b.txt", "b\n")
	remote.addFile(t, "item-top", "root", releaseFileTop, "top\n")

	return remote
}

func newReleaseScenario(t *testing.T, configure func(*engineInputs)) (*moveScenarioRemote, *testEngine, string) {
	t.Helper()

	remote := newReleaseRemote(t)
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), configure)
	runScenarioPass(t, eng)

	return remote, eng, syncRoot
}

// rewriteSyncedLocalHash makes a synced file's content disagree with its
// synced row while every stat fact still agrees, as a damaged block does:
// the row's local hash is rewritten and nothing else.
func rewriteSyncedLocalHash(t *testing.T, eng *testEngine, storedPath string) {
	t.Helper()

	syncstoretest.ChangeRememberedAt(t, eng.store, storedPath, func(f *syncdecide.Facts) {
		f.Hash = syncfixture.TestQuickXor("not what the file holds\n")
	})
}

// changeContentUnseen rewrites a synced file to content of the same size and
// makes its synced row agree with every stat fact the file now has, as a
// change no stat fact shows does: the modification time is put back, and the
// row takes the new change time. Only reading the content tells it apart.
func changeContentUnseen(t *testing.T, eng *testEngine, syncRoot, storedPath, content string) {
	t.Helper()

	full := filepath.Join(syncRoot, filepath.FromSlash(storedPath))
	before, err := os.Stat(full)
	require.NoError(t, err)
	require.Len(t, content, int(before.Size()), "the change keeps the size")
	require.NoError(t, os.WriteFile(full, []byte(content), 0o600))
	require.NoError(t, os.Chtimes(full, before.ModTime(), before.ModTime()))
	after, err := os.Stat(full)
	require.NoError(t, err)
	ctime, ok := synctree.ChangeTimeFromFileInfo(after)
	require.True(t, ok)
	syncstoretest.ChangeRememberedAt(t, eng.store, storedPath, func(f *syncdecide.Facts) { f.ChangeTime = ctime })
}

// settleReleaseScenario moves the engine's clock well past the synced files'
// times, so a scan may trust a row whose stat facts all match (the
// racily-clean window has passed), and runs a pass that records those facts
// as the files have them now.
func settleReleaseScenario(t *testing.T, eng *testEngine) {
	t.Helper()

	installManualClockForTestEngine(eng, syncfixture.NewManualClock(time.Now().Add(time.Hour)))
	runScenarioPass(t, eng)
}

// releaseSyncedRow is the synced row at storedPath.
func releaseSyncedRow(t *testing.T, eng *testEngine, storedPath string) *syncdomain.SyncedEntry {
	t.Helper()

	bl, err := syncfixture.SyncedOf(t.Context(), eng.store)
	require.NoError(t, err)
	row, ok := bl.GetByPath(storedPath)
	require.True(t, ok, "synced row for %s", storedPath)

	return &row
}

// countingDownloads counts, per item, the downloads client serves.
func countingDownloads(client *syncfixture.EngineMockClient) *releaseDownloadCounts {
	counts := &releaseDownloadCounts{byItem: map[string]int{}}
	download := client.DownloadFn
	client.DownloadFn = func(ctx context.Context, driveID driveid.ID, itemID string, w io.Writer) (int64, error) {
		counts.add(itemID)
		return download(ctx, driveID, itemID, w)
	}

	return counts
}

// releaseDownloadCounts is a download count per item, safe for the transfer
// workers.
type releaseDownloadCounts struct {
	mu     stdsync.Mutex
	byItem map[string]int
}

func (c *releaseDownloadCounts) add(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.byItem[key]++
}

func (c *releaseDownloadCounts) snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()

	return maps.Clone(c.byItem)
}

// runReleaseDrain runs the final drain multisync runs for a removed shared
// folder.
func runReleaseDrain(t *testing.T, eng *testEngine) *Report {
	t.Helper()

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{FullReconcile: true, ReleaseLocalTree: true})
	require.NoError(t, err)

	return report
}

func releaseSyncedPaths(t *testing.T, eng *testEngine) []string {
	t.Helper()

	bl, err := syncfixture.SyncedOf(t.Context(), eng.store)
	require.NoError(t, err)
	var paths []string
	bl.ForEachPath(func(p string, entry syncdomain.SyncedEntry) {
		if p != "" && entry.ItemType != syncdomain.ItemTypeRoot {
			paths = append(paths, p)
		}
	})
	sort.Strings(paths)

	return paths
}

func releaseKeptIssuePaths(t *testing.T, eng *testEngine) []string {
	t.Helper()

	issues, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	var paths []string
	for i := range issues {
		if issues[i].IssueType == syncdomain.IssueRemovedFolderKept {
			paths = append(paths, issues[i].Path)
		}
	}
	sort.Strings(paths)

	return paths
}

func releaseRootEntries(t *testing.T, syncRoot string) []string {
	t.Helper()

	entries, err := os.ReadDir(syncRoot)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}

	return names
}

// Validates: R-2.4.8, R-6.4.9
//
// A clean final drain releases the tree by the rule of a folder deleted on
// OneDrive: every synced file is deleted here, verified, every synced
// folder once empty, every synced row in the commit of its delete. The
// shared folder's folder stays, empty, for the parent to remove; nothing is
// deleted on OneDrive.
//
//stress:repeat
func TestRunOnce_FinalDrainReleasesASyncedTree(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := newReleaseScenario(t, nil)
	before := remote.tree()

	report := runReleaseDrain(t, eng)

	assert.False(t, report.LocalTreeHolds().Any(), "nothing holds a released tree: %+v", report.LocalTreeHolds())
	assert.Empty(t, releaseRootEntries(t, syncRoot), "the root is empty and stays for the parent")
	assert.Empty(t, releaseSyncedPaths(t, eng), "no synced row outlives its file")
	assert.Empty(t, remote.deletes, "nothing is deleted on OneDrive")
	assert.Equal(t, before, remote.tree())
	assert.Empty(t, releaseKeptIssuePaths(t, eng))
}

// releaseKeptCase is one kind of entry under a released folder that is not
// in the synced state with matching content.
type releaseKeptCase struct {
	name      string
	configure func(*engineInputs)
	// place puts the entry in the synced tree; path is its store path.
	place func(t *testing.T, syncRoot string)
	path  string
	// keptNotOnOneDrive: the release keeps it as content sync does not
	// sync, records it and blocks; otherwise the run holds the tree by an
	// interrupted removal and the release does not run at all.
	keptNotOnOneDrive bool
}

func releaseKeptCases() []releaseKeptCase {
	return []releaseKeptCase{
		{
			name: "a file the content filter hides",
			configure: func(inputs *engineInputs) {
				inputs.ContentFilter = syncdomain.ContentFilterConfig{IgnoreDotfiles: true}
			},
			place: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteLocalFile(t, syncRoot, "Docs/.notes", "mine\n")
			},
			path: "Docs/.notes", keptNotOnOneDrive: true,
		},
		{
			name: "a symbolic link sorted after the folder's files",
			place: func(t *testing.T, syncRoot string) {
				t.Helper()
				require.NoError(t, os.Symlink(t.TempDir(), filepath.Join(syncRoot, "Docs", "z-link")))
			},
			path: "Docs/z-link", keptNotOnOneDrive: true,
		},
		{
			name: "a FIFO",
			place: func(t *testing.T, syncRoot string) {
				t.Helper()
				require.NoError(t, syscall.Mkfifo(filepath.Join(syncRoot, "Docs", "sub", "pipe"), 0o600))
			},
			path: "Docs/sub/pipe", keptNotOnOneDrive: true,
		},
		{
			name: "a file an interrupted removal set aside",
			place: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteLocalFile(t, syncRoot, "Docs/.onedrive-go.0123456789abcdef.detach", "set aside\n")
			},
			path: "Docs/.onedrive-go.0123456789abcdef.detach",
		},
	}
}

// Validates: R-2.4.8
//
// An entry the local delete rule does not remove keeps the whole tree while
// the shared folder can be read: nothing is removed, and a second drain with
// nothing changed does the same nothing. Content sync does not sync is
// counted, named and recorded
// for status; a file an interrupted removal set aside holds the tree before
// the release runs.
//
//stress:repeat
func TestRunOnce_FinalDrainKeepsTheWholeTreeForWhatTheDeleteRuleDoesNotRemove(t *testing.T) {
	t.Parallel()

	for _, tc := range releaseKeptCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := newReleaseScenario(t, tc.configure)
			tc.place(t, syncRoot)

			for pass := range 2 {
				report := runReleaseDrain(t, eng)

				assert.Len(t, releaseSyncedPaths(t, eng), releaseSyncedRows, "pass %d removes nothing", pass)
				assert.Zero(t, report.Downloads+report.Uploads, "pass %d transfers nothing", pass)
				holds := report.LocalTreeHolds()
				require.True(t, holds.Any(), "pass %d: the tree is kept", pass)
				if tc.keptNotOnOneDrive {
					assert.Equal(t, KeptEntries{Count: 1, Examples: []string{tc.path}}, holds.KeptNotOnOneDrive)
					assert.Equal(t, []string{tc.path}, releaseKeptIssuePaths(t, eng), "status shows what is kept")
					require.Len(t, holds.keptReasons(), 1)
					assert.Contains(t, holds.keptReasons()[0], "folder still contains files that are not on OneDrive ("+tc.path+")")
				} else {
					assert.Equal(t, 1, holds.SetAsideFiles)
					assert.Empty(t, releaseKeptIssuePaths(t, eng))
				}
			}
			for _, synced := range []string{releaseFileA, releaseFileB, releaseFileTop} {
				assert.FileExists(t, filepath.Join(syncRoot, filepath.FromSlash(synced)))
			}
			assert.Empty(t, remote.deletes)
		})
	}
}

// Validates: R-2.4.8
//
// A visible file the drain's last scan did not see, a new one or one whose
// content changed, is ordinary left work, and the next final drain uploads it
// and releases the whole tree. What the survey sees keeps every entry and
// row, and it sees an edit that put the modification time back by the change
// time, as the scan's own fast path does. (A change no stat fact shows is
// left to the local delete's content check:
// TestRunOnce_AReleaseRefusedForAnUnseenChangeUploadsItOnTheNextDrain.)
//
//stress:repeat
func TestReleaseLocalTree_ANewOrChangedFileIsLeftForTheNextDrain(t *testing.T) {
	t.Parallel()

	allSynced := []string{releaseSyncedFolder, releaseFileA, "Docs/sub", releaseFileB, releaseFileTop}
	allFiles := []string{releaseFileA, releaseFileB, releaseFileTop}
	for _, tc := range []struct {
		name      string
		change    func(t *testing.T, syncRoot string)
		path      string
		wantFiles []string
	}{
		{
			name: "a new file", path: "Docs/new.txt",
			change: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteLocalFile(t, syncRoot, "Docs/new.txt", "written after the scan\n")
			},
			wantFiles: []string{releaseFileA, "Docs/new.txt", releaseFileB, releaseFileTop},
		},
		{
			name: "a file edited to a new size", path: releaseFileA,
			change: func(t *testing.T, syncRoot string) {
				t.Helper()
				syncfixture.WriteLocalFile(t, syncRoot, releaseFileA, "edited after the scan\n")
			},
			wantFiles: allFiles,
		},
		{
			name: "a file edited in place with its time put back", path: releaseFileA,
			change: func(t *testing.T, syncRoot string) {
				t.Helper()
				full := filepath.Join(syncRoot, filepath.FromSlash(releaseFileA))
				info, err := os.Stat(full)
				require.NoError(t, err)
				require.NoError(t, os.WriteFile(full, []byte("A\n"), 0o600))
				require.NoError(t, os.Chtimes(full, info.ModTime(), info.ModTime()))
			},
			wantFiles: allFiles,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote, eng, syncRoot := newReleaseScenario(t, nil)
			tc.change(t, syncRoot)

			report := &Report{Mode: syncdomain.SyncBidirectional}
			require.NoError(t, eng.releaseLocalTree(t.Context(), report, func(Activity) {}))

			assert.Equal(t, 1, report.LeftWork().WillRetry, "the file is work for the next drain")
			assert.Zero(t, report.KeptNotOnOneDrive.Count)
			assert.Empty(t, releaseKeptIssuePaths(t, eng), "left work is not kept")
			assert.Equal(t, tc.wantFiles, releaseLocalFiles(t, syncRoot))
			assert.Equal(t, allSynced, releaseSyncedPaths(t, eng), "the survey sees the change: nothing leaves")
			assert.Empty(t, remote.deletes)

			next := runReleaseDrain(t, eng)
			assert.False(t, next.LocalTreeHolds().Any(), "the next drain uploads it and releases: %+v", next.LocalTreeHolds())
			assert.Empty(t, releaseRootEntries(t, syncRoot))
			assert.Empty(t, releaseSyncedPaths(t, eng))
			assert.NotEqual(t, releaseContentA, remote.tree()[tc.path], "the change reached OneDrive")
			assert.Empty(t, remote.deletes)
		})
	}
}

// Validates: R-2.4.8, R-2.2.4, R-6.2.4
//
// A file whose content no longer matches its synced hash while its size,
// times and identity all agree with its row passes the survey; the local
// delete's content check refuses it. That refusal proves the change, so the
// row comes back without its change time, the next drain's scan reads the
// file instead of trusting the row, uploads it, and the release completes.
// What the first release took before the refusal is never downloaded back.
//
//stress:repeat
func TestRunOnce_AReleaseRefusedForAnUnseenChangeUploadsItOnTheNextDrain(t *testing.T) {
	t.Parallel()

	remote := newReleaseRemote(t)
	client := remote.client(t)
	downloads := countingDownloads(client)
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), nil)
	runScenarioPass(t, eng)
	synced := downloads.snapshot()
	settleReleaseScenario(t, eng)
	changeContentUnseen(t, eng, syncRoot, releaseFileA, "A\n")

	first := runReleaseDrain(t, eng)
	assert.True(t, first.LocalTreeHolds().Any(), "the refused file holds the tree")
	assert.FileExists(t, filepath.Join(syncRoot, filepath.FromSlash(releaseFileA)))
	assert.Zero(t, releaseSyncedRow(t, eng, releaseFileA).LocalCtime,
		"the proven change leaves the row without a change time")

	second := runReleaseDrain(t, eng)
	assert.Equal(t, 1, second.Uploads, "the next scan reads the file and uploads it")
	assert.Equal(t, "A\n", remote.tree()[releaseFileA])
	assert.False(t, second.LocalTreeHolds().Any(), "%+v", second.LocalTreeHolds())
	assert.Empty(t, releaseRootEntries(t, syncRoot))
	assert.Empty(t, releaseSyncedPaths(t, eng))
	assert.Empty(t, remote.deletes)
	assert.Equal(t, synced, downloads.snapshot(), "neither drain downloads anything")
}

// Validates: R-2.2.4, R-6.2.4
//
// The same proven change on the ordinary path: OneDrive deletes a file whose
// content changed unseen, the local delete's content check refuses it, and the
// next pass reads the file and plans what a local edit beside a remote delete
// gets, an upload that puts it back, instead of the same delete again until it
// is parked.
func TestRunOnce_ALocalDeleteRefusedForAnUnseenChangePlansTheLocalEditNext(t *testing.T) {
	t.Parallel()

	remote := newReleaseRemote(t)
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	settleReleaseScenario(t, eng)
	rewriteSyncedLocalHash(t, eng, releaseFileTop)
	remote.deleteRemotely("item-top")

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(t, err)

	assert.Equal(t, 1, report.Superseded, "the delete is refused once")
	assert.Equal(t, 1, report.Uploads, "the next pass uploads the changed file in place of the deleted item")
	assert.FileExists(t, filepath.Join(syncRoot, releaseFileTop))
	assert.Equal(t, "top\n", remote.tree()[releaseFileTop], "the file is on OneDrive again")
	retry, err := eng.store.ListRetryWork(t.Context())
	require.NoError(t, err)
	assert.Empty(t, retry, "nothing is parked")
}

// Validates: R-2.4.8
//
// While the shared folder can be read, the release stops at the first entry
// the local delete refuses: the rest of that batch gets its rows back and no
// later batch starts, so nothing after the refused file is touched. Every
// entry that remains has its row.
func TestReleaseLocalTree_AReadableFolderStopsAtTheFirstRefusal(t *testing.T) {
	t.Parallel()

	const (
		files   = releaseBatchSize + 44
		refused = 100
	)
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder("item-docs", "root", releaseSyncedFolder)
	for i := range files {
		remote.addFile(t, fmt.Sprintf("item-%03d", i), "item-docs", fmt.Sprintf("f%03d.txt", i), fmt.Sprintf("file %d\n", i))
	}
	eng, syncRoot := newTestEngine(t, remote.client(t))
	runScenarioPass(t, eng)
	rewriteSyncedLocalHash(t, eng, fmt.Sprintf("Docs/f%03d.txt", refused))

	report := &Report{Mode: syncdomain.SyncBidirectional}
	told := map[string]bool{}
	require.NoError(t, eng.releaseLocalTree(t.Context(), report, func(gone Activity) {
		assert.Equal(t, Activity{Kind: ActivityLocalDelete, Path: gone.Path, Success: true}, gone)
		told[gone.Path] = true
	}))

	assert.Len(t, told, refused)
	assert.Equal(t, 1, report.LeftWork().WillRetry, "the refused file is work for the next drain")
	rows := releaseSyncedPaths(t, eng)
	assert.Contains(t, rows, releaseSyncedFolder)
	for i := range files {
		storedPath := fmt.Sprintf("Docs/f%03d.txt", i)
		if i < refused {
			assert.NoFileExists(t, filepath.Join(syncRoot, filepath.FromSlash(storedPath)))
			assert.NotContains(t, rows, storedPath)
			assert.Contains(t, told, storedPath)
			continue
		}
		assert.FileExists(t, filepath.Join(syncRoot, filepath.FromSlash(storedPath)), "nothing after the refusal is removed")
		assert.Contains(t, rows, storedPath, "every entry that remains keeps its row")
	}
	assert.Empty(t, remote.deletes)
}

// Validates: R-2.4.8, R-6.6.30
//
// Junk the released root could not lose is kept and named, and the reason it
// could not go is said at Warn with the error, once: the next drain that
// meets the same junk says it at Debug.
func TestReleaseLocalTree_JunkThatCannotBeRemovedIsKeptAndItsCauseWarned(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root removes files from a read-only folder")
	}

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), func(inputs *engineInputs) {
		inputs.ContentFilter = syncdomain.ContentFilterConfig{IgnoreJunkFiles: true}
	})
	capture, logger := synctest.NewLogCapture()
	eng.logger = logger
	syncfixture.WriteLocalFile(t, syncRoot, ".DS_Store", "finder\n")
	require.NoError(t, os.Chmod(syncRoot, 0o500)) //nolint:gosec // the test makes its own folder read-only
	t.Cleanup(func() {
		assert.NoError(t, os.Chmod(syncRoot, 0o700)) //nolint:gosec // and gives the folder back
	})

	for drain := range 2 {
		survey, emptyErr := eng.emptyReleasedRoot()
		require.NoError(t, emptyErr)
		assert.Equal(t, []string{".DS_Store"}, survey.notOnOneDrive, "drain %d: the junk is kept and named", drain)
	}

	warnings := capture.AtLeast(slog.LevelWarn)
	require.Len(t, warnings, 1, "the second drain does not warn again")
	assert.Contains(t, warnings[0].Message, "Could not remove junk from the local folder of a removed shared folder")
	assert.NotEmpty(t, warnings[0].Attrs["error"], "the warning carries the cause")
	assert.True(t, capture.Contains("junk in the local folder of a removed shared folder still cannot be removed"),
		"the repeat is said at Debug")
}

// releaseLocalFiles lists the regular files under syncRoot by store path.
func releaseLocalFiles(t *testing.T, syncRoot string) []string {
	t.Helper()

	var files []string
	require.NoError(t, filepath.WalkDir(syncRoot, func(p string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.Type().IsRegular() {
			rel, relErr := filepath.Rel(syncRoot, p)
			if relErr != nil {
				return fmt.Errorf("relative path of %s: %w", p, relErr)
			}
			files = append(files, filepath.ToSlash(rel))
		}
		return nil
	}))
	sort.Strings(files)

	return files
}

// Validates: R-2.4.8
//
// Bundled junk is disposable under the configured rule, in a released folder
// and directly in the root alike.
//
//stress:repeat
func TestRunOnce_FinalDrainRemovesBundledJunkUnderTheConfiguredRule(t *testing.T) {
	t.Parallel()

	_, eng, syncRoot := newReleaseScenario(t, func(inputs *engineInputs) {
		inputs.ContentFilter = syncdomain.ContentFilterConfig{IgnoreJunkFiles: true}
	})
	syncfixture.WriteLocalFile(t, syncRoot, "Docs/.DS_Store", "finder\n")
	syncfixture.WriteLocalFile(t, syncRoot, ".DS_Store", "finder\n")

	report := runReleaseDrain(t, eng)

	assert.False(t, report.LocalTreeHolds().Any(), "%+v", report.LocalTreeHolds())
	assert.Empty(t, releaseRootEntries(t, syncRoot))
}

// Validates: R-2.4.8
//
// A download partial an earlier run left is the transfer machinery's own, one
// a later download could resume and one of a command included, and the drain removes it before the
// release, even when it executed nothing; otherwise it would keep the tree on every
// drain as a name sync reserves.
//
//stress:repeat
func TestRunOnce_FinalDrainRemovesALeftoverDownloadPartialFirst(t *testing.T) {
	t.Parallel()

	_, eng, syncRoot := newReleaseScenario(t, nil)
	syncfixture.WriteLocalFile(t, syncRoot, "Docs/.onedrive-go.a.txt~v0123456789ab.partial", "half a download\n")
	syncfixture.WriteLocalFile(t, syncRoot, "Docs/.onedrive-go-get.a.txt~v0123456789ab.partial", "half a get\n")

	report := runReleaseDrain(t, eng)

	assert.Zero(t, report.Succeeded+report.Failed, "the drain itself had nothing to do")
	assert.False(t, report.LocalTreeHolds().Any(), "%+v", report.LocalTreeHolds())
	assert.Empty(t, releaseRootEntries(t, syncRoot))
}

// Validates: R-2.4.8
//
// A synced file already gone from the tree, deleted after the drain's last
// scan or the local copy of a delete the hold kept from OneDrive, has nothing
// to remove: its row leaves with the release and nothing is deleted on
// OneDrive.
func TestReleaseLocalTree_ASyncedFileAlreadyGoneLeavesWithItsRow(t *testing.T) {
	t.Parallel()

	remote, eng, syncRoot := newReleaseScenario(t, nil)
	require.NoError(t, os.Remove(filepath.Join(syncRoot, releaseFileTop)))

	report := &Report{Mode: syncdomain.SyncBidirectional}
	require.NoError(t, eng.releaseLocalTree(t.Context(), report, func(gone Activity) {
		assert.NotEqual(t, releaseFileTop, gone.Path, "it was gone before")
	}))

	assert.False(t, report.LocalTreeHolds().Any(), "%+v", report.LocalTreeHolds())
	assert.Empty(t, releaseRootEntries(t, syncRoot))
	assert.Empty(t, releaseSyncedPaths(t, eng))
	assert.Empty(t, remote.deletes)
	assert.Contains(t, remote.tree(), releaseFileTop, "the file stays on OneDrive")
}

// releaseDeniedClient is the scenario remote's client whose listing of the
// whole folder answers 403 while denied is set: the shared folder can no
// longer be read.
func releaseDeniedClient(t *testing.T, remote *moveScenarioRemote, denied *atomic.Bool) *syncfixture.EngineMockClient {
	t.Helper()

	client := remote.client(t)
	listDelta := client.DeltaFn
	client.DeltaFn = func(ctx context.Context, driveID driveid.ID, token string) (*graph.DeltaPage, error) {
		if denied.Load() {
			return nil, graph.ErrForbidden
		}
		return listDelta(ctx, driveID, token)
	}

	return client
}

// Validates: R-2.4.8
//
// When the shared folder can no longer be read, the same rule still holds:
// what matches the synced state leaves, a change that cannot be uploaded stays,
// named as such, and holds the drain, and the folder that holds it is not
// reported as an entry the delete could not remove. When the folder is shared
// again at the same path, the next sync plans no delete in it: the released
// files' rows left with them, so they are downloaded again, and the kept
// changes are uploaded.
func TestRunOnce_UnreadableSharedFolderReleasesWhatMatchesAndTheReAddPlansNoDelete(t *testing.T) {
	t.Parallel()

	remote := newReleaseRemote(t)
	var denied atomic.Bool
	capture, logger := synctest.NewLogCapture()
	eng, syncRoot := newTestEngineWithLogger(t, releaseDeniedClient(t, remote, &denied), logger)
	runScenarioPass(t, eng)
	syncfixture.WriteLocalFile(t, syncRoot, releaseFileA, "edited, never uploaded\n")
	syncfixture.WriteLocalFile(t, syncRoot, "Docs/new.txt", "new, never uploaded\n")

	denied.Store(true)
	for pass := range 2 {
		report := runReleaseDrain(t, eng)
		holds := report.LocalTreeHolds()
		assert.True(t, holds.Any(), "pass %d: the kept changes hold the drain", pass)
		assert.Equal(t, KeptEntries{Count: 2, Examples: []string{releaseFileA, "Docs/new.txt"}}, holds.KeptNotUploaded)
		require.NotEmpty(t, holds.keptReasons())
		assert.Contains(t, holds.keptReasons()[0], "2 changes could not be uploaded")
		assert.Zero(t, holds.KeptNotRemoved.Count, "pass %d: the folder that holds them is not a refusal of its own", pass)
	}
	for _, record := range capture.AtLeast(slog.LevelWarn) {
		assert.NotContains(t, record.Message, refusalMessage, "a folder kept for the changes in it is not warned about")
	}
	assert.Equal(t, []string{releaseFileA, "Docs/new.txt"}, releaseKeptIssuePaths(t, eng))
	assert.NoFileExists(t, filepath.Join(syncRoot, filepath.FromSlash(releaseFileB)), "a matching file leaves")
	assert.NoFileExists(t, filepath.Join(syncRoot, releaseFileTop))
	assert.Equal(t, []string{releaseSyncedFolder, releaseFileA}, releaseSyncedPaths(t, eng),
		"only the kept file and its folder keep their rows")
	assert.Empty(t, remote.deletes)

	// The folder is shared again: an ordinary sync.
	denied.Store(false)
	runScenarioPass(t, eng)

	assert.Empty(t, remote.deletes, "no file missing locally is deleted in the shared folder")
	assert.Equal(t, "edited, never uploaded\n", remote.tree()[releaseFileA])
	assert.Equal(t, "new, never uploaded\n", remote.tree()["Docs/new.txt"])
	assert.FileExists(t, filepath.Join(syncRoot, filepath.FromSlash(releaseFileB)), "released files come back down")
	assert.FileExists(t, filepath.Join(syncRoot, releaseFileTop))
	assert.Empty(t, releaseKeptIssuePaths(t, eng), "a sync of the shared folder clears what the release kept")
}

// sharedFolderReleaseRootID is the shared folder, below a drive's root, that
// the engine of an unreadable shared folder's final drain syncs.
const sharedFolderReleaseRootID = "item-shared"

// unreadableRootAnswers are OneDrive's two answers to the read of a shared
// folder's root that make the folder unreadable.
func unreadableRootAnswers() []struct {
	name   string
	answer error
} {
	return []struct {
		name   string
		answer error
	}{
		{name: "not found", answer: graph.ErrNotFound},
		{name: "forbidden", answer: graph.ErrForbidden},
	}
}

// newSharedFolderReleaseEngine syncs a shared folder holding Docs/a.txt and
// top.txt through an engine whose root is that folder, and whose listing of
// it gets answer from then on.
func newSharedFolderReleaseEngine(t *testing.T, answer *rootReadAnswer) (*testEngine, string) {
	t.Helper()
	eng, syncRoot, _ := newSharedFolderReleaseEngineOn(t, answer, nil)

	return eng, syncRoot
}

// newSharedFolderReleaseEngineOn is newSharedFolderReleaseEngine on a disk that interpose
// has a hand in, with its OneDrive.
func newSharedFolderReleaseEngineOn(
	t *testing.T, answer *rootReadAnswer, interpose func(synctree.Handle) synctree.Handle,
) (*testEngine, string, *moveScenarioRemote) {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder(sharedFolderReleaseRootID, syncdomain.StrRoot, "Shared")
	remote.addFolder("item-docs", sharedFolderReleaseRootID, releaseSyncedFolder)
	remote.addFile(t, "item-a", "item-docs", "a.txt", releaseContentA)
	remote.addFile(t, "item-top", sharedFolderReleaseRootID, releaseFileTop, "top\n")

	client := remote.client(t)
	client.ListChildrenRecursiveFn = func(_ context.Context, _ driveid.ID, folderID string) ([]graph.Item, error) {
		if answer.err != nil {
			return nil, answer.err
		}
		return sharedFolderListing(remote, folderID), nil
	}
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), client, t.TempDir(), func(inputs *engineInputs) {
		inputs.RemoteRootItemID = sharedFolderReleaseRootID
		inputs.hooks.interposeSyncTree = interpose
	})
	runScenarioPass(t, eng)
	require.FileExists(t, filepath.Join(syncRoot, filepath.FromSlash(releaseFileA)))
	require.FileExists(t, filepath.Join(syncRoot, releaseFileTop))

	return eng, syncRoot, remote
}

// sharedFolderListing is the recursive listing of folderID: every item below
// it, each folder before its children.
func sharedFolderListing(remote *moveScenarioRemote, folderID string) []graph.Item {
	var items []graph.Item
	children := remote.listChildren(folderID)
	for i := range children {
		items = append(items, children[i])
		if children[i].IsFolder {
			items = append(items, sharedFolderListing(remote, children[i].ID)...)
		}
	}

	return items
}

// storedIssueNames lists the store's observation issues, each as its type
// and path.
func storedIssueNames(t *testing.T, eng *testEngine) []string {
	t.Helper()

	issues, err := eng.store.ListObservationIssues(t.Context())
	require.NoError(t, err)
	names := make([]string, 0, len(issues))
	for i := range issues {
		names = append(names, string(issues[i].IssueType)+" "+issues[i].Path)
	}
	sort.Strings(names)

	return names
}

// Validates: R-2.4.8, R-6.6.28
//
// A removed shared folder whose root OneDrive answers with "not found" or
// "forbidden" gives up what matches the synced state, and its root's read issue
// is neither work the run left nor kept as an issue of the folder: a final
// drain that keeps nothing finishes, so the shared folder's report ends with
// the removal of its shortcut.
//
//stress:repeat
func TestRunOnce_FinalDrainOfAnUnreadableSharedFolderThatKeepsNothingFinishes(t *testing.T) {
	t.Parallel()

	for _, tc := range unreadableRootAnswers() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var rootAnswer rootReadAnswer
			eng, syncRoot := newSharedFolderReleaseEngine(t, &rootAnswer)

			rootAnswer.err = tc.answer
			report := runReleaseDrain(t, eng)

			holds := report.LocalTreeHolds()
			assert.False(t, holds.Any(), "nothing holds the tree: %+v", holds)
			assert.Empty(t, holds.Reasons())
			assert.Empty(t, releaseRootEntries(t, syncRoot), "everything matched the synced state and left")
			assert.Empty(t, storedIssueNames(t, eng), "the store holds no issue of the folder")
		})
	}
}

// Validates: R-2.4.8, R-6.6.28
//
// A final drain of a shared folder that cannot be read is held by what its
// release kept and by nothing else: a change that can no longer be uploaded
// stays, is named, is stored as kept and is the one piece of work the run
// left, so the run fails until the change is dealt with. The root's read
// issue is neither counted as work the run left nor stored, so status names
// the kept change and not the shared folder whose shortcut is gone. Every
// later drain ends the same way.
//
//stress:repeat
func TestRunOnce_FinalDrainOfAnUnreadableSharedFolderIsHeldOnlyByWhatItKept(t *testing.T) {
	t.Parallel()

	for _, tc := range unreadableRootAnswers() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var rootAnswer rootReadAnswer
			eng, syncRoot := newSharedFolderReleaseEngine(t, &rootAnswer)
			syncfixture.WriteLocalFile(t, syncRoot, releaseFileA, "edited, never uploaded\n")

			rootAnswer.err = tc.answer
			for pass := range 2 {
				report := runReleaseDrain(t, eng)

				holds := report.LocalTreeHolds()
				assert.Equal(t, KeptEntries{Count: 1, Examples: []string{releaseFileA}}, holds.KeptNotUploaded, "pass %d", pass)
				assert.Equal(t, LeftWork{NotUploaded: 1}, holds.Left,
					"pass %d: the run left the change it kept and nothing else", pass)
				assert.Equal(t, []string{notUploadedReason(1, []string{releaseFileA})}, holds.Reasons(), "pass %d", pass)
				assert.Equal(t, []string{string(syncdomain.IssueRemovedFolderKept) + " " + releaseFileA}, storedIssueNames(t, eng),
					"pass %d: the store holds the kept change and no issue of the folder", pass)
			}
			assert.FileExists(t, filepath.Join(syncRoot, filepath.FromSlash(releaseFileA)), "the change stays")
			assert.NoFileExists(t, filepath.Join(syncRoot, releaseFileTop), "a matching file leaves")
		})
	}
}

// Validates: R-2.4.8
//
// A file the user put where a synced folder was is the user's alone while the shared folder
// cannot be read. The release keeps it and names it.
func TestRunOnce_AFileWhereASyncedFolderWasIsNotLetGo(t *testing.T) {
	t.Parallel()

	var rootAnswer rootReadAnswer
	eng, syncRoot := newSharedFolderReleaseEngine(t, &rootAnswer)
	require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, releaseSyncedFolder)))
	syncfixture.WriteLocalFile(t, syncRoot, releaseSyncedFolder, "mine alone\n")

	rootAnswer.err = graph.ErrForbidden
	report := runReleaseDrain(t, eng)

	assert.Equal(t, KeptEntries{Count: 1, Examples: []string{releaseSyncedFolder}}, report.LocalTreeHolds().KeptNotUploaded)
	assert.Equal(t, "mine alone\n", harnessLocalTree(t, syncRoot)[releaseSyncedFolder])
}

// Validates: R-2.4.8
//
// What a sync set aside to swap two names, and could not put in its place before the shared
// folder could be read no more, is let go under the name the user knows: what matches the
// synced state leaves, and a change that cannot be uploaded is kept and named so. Where
// the other of the two has that name already, it gets a conflict name.
func TestRunOnce_WhatWasSetAsideIsLetGoUnderItsOwnName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		changes map[string]string // what the user writes
		swapped bool              // the file has the folder's name already
		// unrecorded says that only the note of the step names the temporary name
		unrecorded bool
		kept       []string
	}{
		{name: "nothing changed"},
		{name: "killed before the rename was recorded", unrecorded: true},
		{name: "a changed file", changes: map[string]string{asideOf(releaseFileTop): "mine\n"}, kept: []string{releaseFileTop}},
		{
			name: "a changed file in a folder", changes: map[string]string{asideOf(releaseSyncedFolder) + "/" + asideOf("a.txt"): "mine\n"},
			kept: []string{releaseSyncedFolder, releaseFileA},
		},
		{
			name: "the other of the two has the name", swapped: true,
			kept: []string{releaseSyncedFolder, releaseSyncedFolder + syncdomain.ConflictMark, releaseSyncedFolder + syncdomain.ConflictMark + "/a.txt"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			var rootAnswer rootReadAnswer
			eng, syncRoot := newSharedFolderReleaseEngine(t, &rootAnswer)
			switch {
			case tc.unrecorded:
				renameHere(t, eng, syncRoot, releaseFileTop, asideOf(releaseFileTop),
					`l_begun = json_object('Kind', 'set aside', 'To', json_object('Parent', 0, 'Name', ?), 'Version', l_version)`)
			case tc.swapped:
				renameHere(t, eng, syncRoot, releaseSyncedFolder, asideOf(releaseSyncedFolder), `l_aside = ?`)
				renameHere(t, eng, syncRoot, releaseFileTop, releaseSyncedFolder, `l_name = ?`)
			default:
				for _, path := range []string{releaseFileA, releaseSyncedFolder, releaseFileTop} {
					renameHere(t, eng, syncRoot, path, asideOf(filepath.Base(path)), `l_aside = ?`)
				}
			}
			for path, content := range tc.changes {
				syncfixture.WriteLocalFile(t, syncRoot, path, content)
			}

			rootAnswer.err = graph.ErrForbidden
			runReleaseDrain(t, eng)

			tree, err := readModelLocalTree(syncRoot)
			require.NoError(t, err)
			second := regexp.MustCompile(`\d{8}-\d{6}`)
			var left []string
			for path := range tree {
				left = append(left, second.ReplaceAllString(path, ""))
			}
			assert.ElementsMatch(t, tc.kept, left)
		})
	}
}

// Validates: R-2.4.8
//
// What has a temporary name when a shared folder that cannot be read any more is let go
// cannot always get its own back: its folder cannot be written to, another file takes the
// name first, or sync ends in the middle of it. It then stays with its record, is named, and
// gets its name at a later drain, or once the folder is shared again. The temporary name
// never comes to OneDrive, and what the user wrote is there or here.
func TestRunOnce_WhatKeepsItsTemporaryNameIsNotLetGo(t *testing.T) {
	t.Parallel()

	aside := slashpath.Join(releaseSyncedFolder, asideOf("a.txt"))
	for _, isChanged := range []bool{false, true} {
		for _, tc := range []struct {
			name  string
			fails func(t *testing.T, eng *testEngine, folder string, take *nameTaker)
			ends  func(t *testing.T, eng *testEngine, folder string)
			stays bool // the disk has the temporary name after the first drain
			taken bool // another file has the item's name
		}{
			{
				name: "its folder cannot be written to", stays: true,
				fails: func(t *testing.T, _ *testEngine, folder string, _ *nameTaker) {
					t.Helper()
					require.NoError(t, os.Chmod(folder, 0o500)) //nolint:gosec // a test folder
				},
				ends: func(t *testing.T, _ *testEngine, folder string) {
					t.Helper()
					require.NoError(t, os.Chmod(folder, 0o700)) //nolint:gosec // a test folder
				},
			},
			{
				name: "another file takes the name", stays: true, taken: true,
				fails: func(_ *testing.T, _ *testEngine, folder string, take *nameTaker) {
					take.arm(filepath.Join(folder, "a.txt"))
				},
				ends: func(*testing.T, *testEngine, string) {},
			},
			{
				name: "sync ends once it is renamed",
				fails: func(_ *testing.T, eng *testEngine, _ string, _ *nameTaker) {
					eng.armExecCrash(func(point string) error {
						if point == syncdomain.CrashPointLocalMoveDone {
							return errors.New("sync ends here")
						}

						return nil
					})
				},
				ends: func(_ *testing.T, eng *testEngine, _ string) { eng.armExecCrash(func(string) error { return nil }) },
			},
		} {
			for _, isSharedAgain := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s, changed %t, shared again %t", tc.name, isChanged, isSharedAgain), func(t *testing.T) {
					t.Parallel()

					var rootAnswer rootReadAnswer
					var take nameTaker
					eng, syncRoot, remote := newSharedFolderReleaseEngineOn(t, &rootAnswer, take.on)
					folder := filepath.Join(syncRoot, releaseSyncedFolder)
					renameHere(t, eng, syncRoot, releaseFileA, asideOf("a.txt"), `l_aside = ?`)
					content := releaseContentA
					if isChanged {
						content = "mine\n"
						syncfixture.WriteLocalFile(t, syncRoot, aside, content)
					}
					rootAnswer.err = graph.ErrForbidden
					tc.fails(t, eng, folder, &take)
					report := runReleaseDrain(t, eng)

					assert.True(t, report.LocalTreeHolds().Any(), "it stays, so the tree is not let go")
					assert.Contains(t, releaseSyncedPaths(t, eng), releaseFileA, "its record stays")
					tree, err := readModelLocalTree(syncRoot)
					require.NoError(t, err)
					assert.Equal(t, tc.stays, tree[aside] == content, "%v", tree)
					tc.ends(t, eng, folder)

					if isSharedAgain {
						rootAnswer.err = nil
						for range 3 {
							_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
							require.NoError(t, err)
						}
					} else {
						runReleaseDrain(t, eng)
						runReleaseDrain(t, eng)
					}
					want := treeOnceItHasItsName(content, isChanged, isSharedAgain, tc.taken)
					second := regexp.MustCompile(`\d{8}-\d{6}`)
					tree, err = readModelLocalTree(syncRoot)
					require.NoError(t, err)
					got := map[string]string{}
					for at, content := range tree {
						got[second.ReplaceAllString(at, "")] = content
					}
					assert.Equal(t, want, got)
					for at := range remote.tree() {
						assert.NotContains(t, at, ".swap-")
					}
					assert.Empty(t, remote.deletes)
				})
			}
		}
	}
}

// treeOnceItHasItsName is what is here in the end, when Docs/a.txt had a temporary name and
// has the content: the shared folder as it is, or what a release keeps of it. The user's own
// file can have taken the name.
func treeOnceItHasItsName(content string, isChanged, isSharedAgain, isTaken bool) map[string]string {
	const conflict = "Docs/a.conflict-.txt"
	want := map[string]string{}
	if isChanged || isSharedAgain {
		want[releaseFileA] = content
	}
	switch {
	case isTaken && isSharedAgain: // the item keeps its name
		want[conflict] = nameTakerContent
	case isTaken:
		want[conflict], want[releaseFileA] = content, nameTakerContent
	}
	if len(want) > 0 {
		want[releaseSyncedFolder] = syncfixture.ModelFolderSentinel
	}
	if isSharedAgain {
		want[releaseFileTop] = "top\n"
	}

	return want
}

// nameTaker is a disk on which a file comes to be at a path once it was seen to be free. That
// takes nameTakerLooks looks, the last by the step that is to rename something to it.
type nameTaker struct {
	at    atomic.Pointer[string]
	looks atomic.Int32
}

const (
	nameTakerLooks   = 5
	nameTakerContent = "the user's"
)

func (n *nameTaker) arm(at string) { n.at.Store(&at) }

func (n *nameTaker) on(h synctree.Handle) synctree.Handle {
	return nameTakerHandle{Handle: h, taker: n}
}

type nameTakerHandle struct {
	synctree.Handle
	taker *nameTaker
}

func (h nameTakerHandle) Lstat(name string) (os.FileInfo, error) {
	info, err := h.Handle.Lstat(name)
	at := h.taker.at.Load()
	if at != nil && errors.Is(err, os.ErrNotExist) && strings.HasSuffix(*at, string(filepath.Separator)+name) &&
		h.taker.looks.Add(1) == nameTakerLooks {
		if writeErr := os.WriteFile(*at, []byte(nameTakerContent), 0o600); writeErr != nil {
			return nil, writeErr //nolint:wrapcheck // the test's own
		}
	}

	return info, err //nolint:wrapcheck // the test's own
}

// asideOf is the temporary name of what is called name.
func asideOf(name string) string { return ".swap-1-a-" + name }

// renameHere leaves the synced entry at path as a sync does that ends in the middle of a
// swap of names, once it has renamed it to name, which goes into the store by set.
func renameHere(t *testing.T, eng *testEngine, syncRoot, path, name, set string) {
	t.Helper()

	folder, was := filepath.Split(filepath.FromSlash(path))
	_, err := syncstoretest.RawDB(t, eng.store).ExecContext(t.Context(), `UPDATE items SET `+set+` WHERE l_name = ?`, name, was)
	require.NoError(t, err)
	require.NoError(t, os.Rename(filepath.Join(syncRoot, folder, was), filepath.Join(syncRoot, folder, name)))
}

// Validates: R-2.4.8, R-6.5.2
//
// A crash between any two steps of the release, in either crash model,
// resumes to the same end with no delete in the shared folder: a row leaves
// the store (checkpointed) before its file leaves the tree, so a crash can
// leave a file without its row, which the next run adopts or keeps as a
// conflict copy, but never a row without its file. A file the crashed release
// already took is not downloaded back. The next drain then releases the whole
// tree.
func TestRunOnce_ACrashDuringTheReleaseResumesWithNoRemoteDelete(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		point      string
		occurrence int
	}{
		{point: syncdomain.CrashPointCommitOutcome, occurrence: 1},
		{point: syncdomain.CrashPointCommitOutcome, occurrence: 3},
		{point: syncdomain.CrashPointLocalDeleteDone, occurrence: 1},
		{point: syncdomain.CrashPointLocalDeleteDone, occurrence: 2},
	} {
		for _, lostWAL := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/%d", crashCaseName(tc.point, lostWAL), tc.occurrence), func(t *testing.T) {
				t.Parallel()

				capture, recovered := crashDuringRelease(t, tc.point, tc.occurrence, lostWAL)

				assert.Empty(t, capture.remote.deletes, "the crashed release deleted nothing on OneDrive")
				report := runReleaseDrain(t, recovered.eng)
				assert.Empty(t, recovered.remote.deletes, "the recovered drain deletes nothing on OneDrive")
				assert.Zero(t, report.Downloads, "nothing the crashed release took is downloaded back")
				assert.False(t, report.LocalTreeHolds().Any(), "the release finishes: %+v", report.LocalTreeHolds())
				assert.Empty(t, releaseRootEntries(t, recovered.syncRoot))
				assert.Empty(t, releaseSyncedPaths(t, recovered.eng))
				for _, content := range []string{releaseContentA, "b\n", "top\n"} {
					assert.Contains(t, slices.Collect(maps.Values(recovered.remote.tree())), content, "nothing is lost")
				}
			})
		}
	}
}

// crashDuringRelease syncs the release scenario, then runs its final drain
// with a capture at the occurrence-th time the release reaches point, and
// reopens the snapshot.
func crashDuringRelease(t *testing.T, point string, occurrence int, lostWAL bool) (*crashCapture, *syncHarness) {
	t.Helper()

	remote := newReleaseRemote(t)
	h := newSyncHarness(t, remote)
	runScenarioPass(t, h.eng)
	_, err := syncstoretest.RawDB(t, h.eng.store).ExecContext(t.Context(), `PRAGMA wal_checkpoint(TRUNCATE)`)
	require.NoError(t, err)

	capture := &crashCapture{
		point: point, lostWAL: lostWAL,
		srcDir: filepath.Dir(h.syncRoot), dstDir: t.TempDir(), remote: remote,
	}
	var seen atomic.Int32
	hook := func(reached string) error {
		if reached == point && int(seen.Add(1)) == occurrence {
			capture.once.Do(func() { capture.err = capture.capture() })
		}
		return nil
	}
	h.eng.armCrash(hook)
	runReleaseDrain(t, h.eng)
	recovered := capture.reopen(t)

	return capture, recovered
}

// Validates: R-2.4.8
//
// The release runs after a drain that holds nothing, and, when the shared
// folder can no longer be read, after one held only by the work that cannot
// finish; a dry run, a held delete of a local file or a set-aside file still
// stops it.
func TestReleaseLocalTree_RunsOnlyWhenTheDrainLetsIt(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		holds       LocalTreeHolds
		unreachable bool
		want        bool
	}{
		{name: "nothing holds the tree", want: true},
		{name: "work left", holds: LocalTreeHolds{Left: LeftWork{StillOpen: 1}}},
		{name: "work left while unreadable", holds: LocalTreeHolds{Left: LeftWork{StillOpen: 1}}, unreachable: true, want: true},
		{name: "a dry run while unreadable", holds: LocalTreeHolds{DryRun: true}, unreachable: true},
		{name: "a held local delete while unreadable", holds: LocalTreeHolds{HeldLocalDeletes: 1}, unreachable: true},
		{name: "a set-aside file while unreadable", holds: LocalTreeHolds{SetAsideFiles: 1}, unreachable: true},
		{name: "no report while unreadable", holds: LocalTreeHolds{NoReport: true}, unreachable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, releaseMayRun(&tc.holds, tc.unreachable))
		})
	}
}

// A released file is deleted only while it holds what was synced: the content
// its row records here, or OneDrive's hash of it when none was recorded. What
// the drain's scan saw since does not count: an edit is not the synced file.
//
// Validates: R-6.2.4, R-6.4.9
func TestReleaseStep_AFileIsNamedByItsSyncedContent(t *testing.T) {
	t.Parallel()

	scanned := &syncdecide.Facts{Hash: "edited"}
	for _, tc := range []struct {
		name string
		row  syncdomain.SyncedEntry
		want string
	}{
		{name: "both hashes", row: syncdomain.SyncedEntry{LocalHash: "here", RemoteHash: "there"}, want: "here"},
		{name: "only OneDrive's", row: syncdomain.SyncedEntry{RemoteHash: "there"}, want: "there"},
		{name: "neither", row: syncdomain.SyncedEntry{}},
	} {
		tc.row.Path, tc.row.ItemType = "released.txt", syncdomain.ItemTypeFile
		work := releaseStep(&tc.row, scanned)
		assert.Equal(t, tc.want, work.Step.Before.Facts.Hash, tc.name)
	}
}
