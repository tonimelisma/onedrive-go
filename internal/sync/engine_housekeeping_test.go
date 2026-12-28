package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

func testOwnedPartialName(base string) string {
	return ".onedrive-go." + base + ".partial"
}

// newTestHousekeeper is a housekeeper of syncRoot under filter, logging to
// logger, whose protected roots are those of the shortcut roots store holds
// (none when store is nil), on the wall clock.
func newTestHousekeeper(
	t *testing.T, syncRoot string, filter syncdomain.ContentFilterConfig, store *syncstore.SyncStore, logger *slog.Logger,
) *housekeeper {
	t.Helper()

	namespaceID := ""
	if store != nil {
		namespaceID = syncfixture.ShortcutNamespaceTestID
	}

	return &housekeeper{
		syncTree:      syncfixture.MustOpenSyncTree(t, syncRoot),
		contentFilter: filter,
		roots:         newProtectedRootSet(store, namespaceID, syncRoot, nil),
		logger:        logger,
		now:           time.Now,
	}
}

// Validates: R-2.4.10
func TestPostSyncHousekeeping_SkipsConfiguredChildRoots(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	childRoot := filepath.Join(syncRoot, "Shortcuts", "Docs")
	require.NoError(t, os.MkdirAll(childRoot, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, testOwnedPartialName("root.txt")), []byte("root"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(childRoot, testOwnedPartialName("child.txt")), []byte("child"), 0o600))

	newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{IgnoredDirs: []string{"Shortcuts/Docs"}}, nil,
		syncfixture.TestLogger(t)).afterSync(t.Context(), true)

	assert.NoFileExists(t, filepath.Join(syncRoot, testOwnedPartialName("root.txt")))
	assert.FileExists(t, filepath.Join(childRoot, testOwnedPartialName("child.txt")))
}

// Validates: R-2.4.10
func TestPostSyncHousekeeping_SkipsProtectedShortcutRoots(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	childRoot := filepath.Join(syncRoot, "Shared Project")
	require.NoError(t, os.MkdirAll(childRoot, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, testOwnedPartialName("root.txt")), []byte("root"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(childRoot, testOwnedPartialName("shortcut-sentinel.txt")), []byte("child"), 0o600))

	store := syncstoretest.NewTestStore(t)
	identity, err := syncfixture.MustOpenSyncTree(t, syncRoot).FolderIdentity("Shared Project")
	require.NoError(t, err)
	require.NoError(t, store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{
		sharedFolderAt("shortcut-binding", "Shared Project", &identity),
	}))
	newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{}, store, syncfixture.TestLogger(t)).afterSync(t.Context(), true)

	assert.NoFileExists(t, filepath.Join(syncRoot, testOwnedPartialName("root.txt")))
	assert.FileExists(t, filepath.Join(childRoot, testOwnedPartialName("shortcut-sentinel.txt")))
}

// Validates: R-6.3.4
//
// The parent's final-drain acknowledgement runs on the multisync
// orchestrator's goroutine, through the ack handle, and rederives the
// protected roots while the parent's own run does its housekeeping. Run under
// -race: housekeeping reads the protected roots through the lock, like every
// other reader of the field.
//
// The hand-off lies between housekeeping's refresh and its read. A refresh
// failure streak that ends logs its recovery line after housekeeping's own
// refresh and before the cleanup reads the list; the logger hands that line
// to the acknowledging goroutine, which then rewrites the list. The test adds
// no synchronization between the hand-off and the read: the logger takes no
// lock, and housekeeping touches neither the sync store nor the context
// until the acknowledgement is back. An unguarded read can therefore fail
// under -race, though not in every run.
func TestPostSyncHousekeeping_ReadsProtectedRootsUnderTheLock(t *testing.T) {
	t.Parallel()

	refreshed := make(chan struct{}, 1)
	logger := slog.New(signalingHandler{
		message: protectedRootRefreshRecoveredMessage,
		signal:  refreshed,
	})
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), func(in *engineInputs) {
		in.Logger = logger
		in.ShortcutNamespaceID = syncfixture.ShortcutNamespaceTestID
	})
	seedRemovedSharedFolders(t, eng.Engine, syncRoot)
	record := sharedFolderRecord(t, eng, "binding-1")

	const rounds = 10
	acked := make(chan error, 1)
	stop := make(chan struct{})
	var wg stdsync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			case <-refreshed:
				err := eng.AcknowledgeChildFinalDrain(t.Context(), syncshortcut.ShortcutChildDrainAck{
					Ref: syncshortcut.NewShortcutChildAckRefForTest(&record),
				})
				acked <- err
			}
		}
	}()
	defer wg.Wait()
	defer close(stop)

	for range rounds {
		seedRemovedSharedFolders(t, eng.Engine, syncRoot)
		eng.upkeep.rootRefreshFailing = true
		eng.upkeep.afterSync(t.Context(), true)
		require.NoError(t, synctest.ReceiveWithin[error](t, acked,
			"the final-drain acknowledgement, which starts when housekeeping logs its refresh recovery line"))
		assert.Empty(t, eng.protectedRoots.current(),
			"the acknowledgement rewrote the list housekeeping had just refreshed")
	}
}

// signalingHandler drops every record and sends on signal for each record
// whose message is message. It takes no lock, so it orders nothing between
// the goroutines that log through it.
type signalingHandler struct {
	message string
	signal  chan<- struct{}
}

func (h signalingHandler) Enabled(context.Context, slog.Level) bool { return true }

//nolint:gocritic // slog.Handler fixes the by-value Record parameter.
func (h signalingHandler) Handle(_ context.Context, record slog.Record) error {
	if record.Message == h.message {
		h.signal <- struct{}{}
	}

	return nil
}

func (h signalingHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h signalingHandler) WithGroup(string) slog.Handler { return h }

// seedRemovedSharedFolders stores two removed shared folders with emptied
// local roots: one whose child is finishing its final drain, which the test
// acknowledges, and one whose release is pending. The acknowledgement
// releases the first itself; the shortcut-root reconcile it runs then
// releases the second and rederives the protected roots.
func seedRemovedSharedFolders(t *testing.T, eng *Engine, syncRoot string) {
	t.Helper()

	records := make([]syncshortcut.ShortcutRootRecord, 0, 2)
	for _, seed := range []struct {
		binding, name string
		state         syncshortcut.ShortcutRootState
	}{
		{"binding-1", "Docs", syncshortcut.ShortcutRootStateRemovedFinalDrain},
		{"binding-2", "Notes", syncshortcut.ShortcutRootStateRemovedReleasePending},
	} {
		require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, seed.name), 0o700))
		identity, err := eng.syncTree.FolderIdentity(seed.name)
		require.NoError(t, err)
		record := sharedFolderAt(seed.binding, seed.name, &identity)
		record.State = seed.state
		records = append(records, record)
	}
	// New ones each round: no state goes back from the last clean-up.
	require.NoError(t, eng.store.ReplaceShortcutRootsForTest(t.Context(), nil))
	require.NoError(t, eng.store.ReplaceShortcutRootsForTest(t.Context(), records))
}

// Validates: R-2.4.10
func TestPostSyncHousekeeping_RespectsIncludedDirs(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	includedRoot := filepath.Join(syncRoot, "Projects")
	excludedRoot := filepath.Join(syncRoot, "Archive")
	require.NoError(t, os.MkdirAll(includedRoot, 0o700))
	require.NoError(t, os.MkdirAll(excludedRoot, 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(includedRoot, testOwnedPartialName("owned.txt")), []byte("included"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(excludedRoot, "user.partial"), []byte("excluded"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(syncRoot, "root.partial"), []byte("root"), 0o600))

	newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{IncludedDirs: []string{"Projects"}}, nil,
		syncfixture.TestLogger(t)).afterSync(t.Context(), true)

	assert.NoFileExists(t, filepath.Join(includedRoot, testOwnedPartialName("owned.txt")))
	assert.FileExists(t, filepath.Join(excludedRoot, "user.partial"))
	assert.FileExists(t, filepath.Join(syncRoot, "root.partial"))
}

// Validates: R-2.4.1, R-6.2.7
//
// What the filter hides is left alone, by whichever of its rules: the cleanup goes into
// the folders that sync goes into, and no others.
func TestPostSyncHousekeeping_LeavesEveryFolderTheFilterHides(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	partial := testOwnedPartialName("a.txt")
	for _, folder := range []string{"Work", "Work/build", "Work/x.tmp", "Work/.cache", "Work/private", "Other"} {
		syncfixture.WriteLocalFile(t, syncRoot, filepath.Join(folder, partial), "half")
	}

	newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{
		IncludedDirs: []string{"Work"}, IgnoredDirs: []string{"Work/private"}, IgnoredPaths: []string{"build"},
		IgnoreDotfiles: true, IgnoreJunkFiles: true,
	}, nil, syncfixture.TestLogger(t)).afterSync(t.Context(), true)

	left := partialsUnder(t, syncRoot)
	slices.Sort(left)
	assert.Equal(t, []string{
		"Other/" + partial, "Work/.cache/" + partial, "Work/build/" + partial, "Work/private/" + partial, "Work/x.tmp/" + partial,
	}, left)
}

// Validates: R-6.2.7
//
// With ignore_junk_files on, a *.partial file another program is writing in
// the sync folder (a browser download, say) is junk to sync but not the
// cleanup's to delete: only the client's own partials are removed.
func TestPostSyncHousekeeping_KeepsOtherProgramsPartialsWithJunkFilterOn(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	owned := filepath.Join(syncRoot, testOwnedPartialName("owned.txt"))
	browserDownload := filepath.Join(syncRoot, "installer.dmg.partial")
	upperCase := filepath.Join(syncRoot, "REPORT.PDF.PARTIAL")
	require.NoError(t, os.WriteFile(owned, []byte("owned"), 0o600))
	require.NoError(t, os.WriteFile(browserDownload, []byte("in progress"), 0o600))
	require.NoError(t, os.WriteFile(upperCase, []byte("in progress"), 0o600))

	newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{IgnoreJunkFiles: true}, nil,
		syncfixture.TestLogger(t)).afterSync(t.Context(), true)

	assert.NoFileExists(t, owned)
	assert.FileExists(t, browserDownload)
	assert.FileExists(t, upperCase)
}

// closedTestStore returns a store whose database is already closed, so every
// query fails the way an unreadable state database does.
func closedTestStore(t *testing.T) *syncstore.SyncStore {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "closed.db")
	require.NoError(t, os.WriteFile(dbPath, syncstoretest.LoadTestStoreTemplate(t), 0o600))
	store, err := syncstore.OpenSyncStoreForTest(synctest.TestContext(t), dbPath, synctest.TestLogger(t), false, nil, syncstore.Hooks{})
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))
	require.NoError(t, os.Mkdir(config.SharedFoldersPath(dbPath), 0o700))

	return store
}

// Validates: R-5.2
//
// Closing an engine cleans its stale upload sessions and reports the outcome
// once, with the count: a session it could not remove is a Warn, a clean run
// an Info. An engine closes once, so there is no streak to keep quiet here.
func TestEngineClose_ReportsStaleSessionCleanupWithTheCount(t *testing.T) {
	t.Parallel()

	t.Run("removal refused", func(t *testing.T) {
		t.Parallel()

		if os.Geteuid() == 0 {
			t.Skip("the superuser ignores folder modes")
		}

		logs, logger := syncfixture.NewDebugLogBuffer()
		eng, syncRoot := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
		makeReadOnlyForTest(t, saveStaleEngineSession(t, filepath.Join(filepath.Dir(syncRoot), "data")))

		require.NoError(t, eng.Close(t.Context()))

		require.Equal(t, 1, countLogLines(logs.String(), "failed to clean stale sessions on close"), logs.String())
		line := logLineWith(logs.String(), "failed to clean stale sessions on close")
		assert.Contains(t, line, "level=WARN")
		assert.Contains(t, line, "deleted=0")
		assert.Contains(t, line, "permission denied")
	})

	t.Run("removed", func(t *testing.T) {
		t.Parallel()

		logs, logger := syncfixture.NewDebugLogBuffer()
		eng, syncRoot := newTestEngineWithLogger(t, &syncfixture.EngineMockClient{}, logger)
		saveStaleEngineSession(t, filepath.Join(filepath.Dir(syncRoot), "data"))

		require.NoError(t, eng.Close(t.Context()))

		line := logLineWith(logs.String(), "cleaned stale upload sessions on close")
		assert.Contains(t, line, "level=INFO")
		assert.Contains(t, line, "deleted=1")
	})
}

// saveStaleEngineSession saves one upload session in the engine's data folder,
// last written longer ago than StaleSessionAge, and returns the folder that
// holds it.
func saveStaleEngineSession(t *testing.T, dataDir string) string {
	t.Helper()

	store := driveops.NewSessionStore(dataDir, syncfixture.TestLogger(t))
	require.NoError(t, store.Save(syncfixture.EngineTestDriveID, "/old.txt", &driveops.SessionRecord{SessionURL: "https://example.com/old"}))
	saved, err := filepath.Glob(filepath.Join(dataDir, "*", "*.json"))
	require.NoError(t, err)
	require.Len(t, saved, 1, "one saved session file")
	stale := time.Now().Add(-2 * driveops.StaleSessionAge)
	require.NoError(t, os.Chtimes(saved[0], stale, stale))

	return filepath.Dir(saved[0])
}

// logLineWith returns the first log line holding needle, or "".
func logLineWith(logs, needle string) string {
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, needle) {
			return line
		}
	}

	return ""
}

func countLogLines(logs, needle string) int {
	count := 0
	for line := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(line, needle) {
			count++
		}
	}

	return count
}

// Validates: R-2.4.10, R-6.6.30
//
// The transfer-artifact cleanup removes the partials nothing resumes, whatever
// their age, outside the protected roots. When the protected-root list cannot be
// refreshed the cleanup is skipped for that pass, since with a stale list a
// parent could delete a child mount's in-flight partials. It warns once per
// failure streak and resumes when the store reads again.
func TestPostSyncHousekeeping_SkipsTransferCleanupWhenProtectedRootsCannotBeRead(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	childRoot := filepath.Join(syncRoot, "Shared Project")
	require.NoError(t, os.MkdirAll(childRoot, 0o700))
	rootPartial := filepath.Join(syncRoot, testOwnedPartialName("root.txt"))
	childPartial := filepath.Join(childRoot, testOwnedPartialName("child.txt"))
	require.NoError(t, os.WriteFile(rootPartial, []byte("root"), 0o600))
	require.NoError(t, os.WriteFile(childPartial, []byte("child"), 0o600))

	logBuf, logger := syncfixture.NewDebugLogBuffer()
	broken := closedTestStore(t)
	h := newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{}, broken, logger)

	const warnLine = "Could not refresh the shared-folder list; skipping"

	h.afterSync(t.Context(), true)
	assert.FileExists(t, rootPartial, "no cleanup walk with a protected-root list that could not be refreshed")
	assert.FileExists(t, childPartial)
	assert.Equal(t, 1, countLogLines(logBuf.String(), warnLine))
	assert.Contains(t, logBuf.String(), "level=WARN")

	h.afterSync(t.Context(), true)
	assert.FileExists(t, rootPartial)
	assert.Equal(t, 1, countLogLines(logBuf.String(), warnLine), "a repeat in the same streak is Debug")
	assert.Equal(t, 1, countLogLines(logBuf.String(), "failed again"))

	// Recovery: the store reads again, cleanup resumes and the streak ends.
	h.roots.store = syncstoretest.NewTestStore(t)
	h.afterSync(t.Context(), true)
	assert.NoFileExists(t, rootPartial, "cleanup runs once the protected roots are current")
	assert.Contains(t, logBuf.String(), "transfer cleanup resumes")

	// A new streak is reported once more.
	h.roots.store = broken
	h.afterSync(t.Context(), true)
	assert.Equal(t, 2, countLogLines(logBuf.String(), warnLine))
}

// Validates: R-6.6.21, R-6.6.30
//
// A shutdown cancels the context before the watch bootstrap's housekeeping
// runs (live, 2026-11-10): the protected-root read failed on the canceled
// context and warned "Could not refresh the shared-folder list" at a clean
// stop. A canceled context is no read failure. The cleanup is skipped at
// Debug and no failure streak starts, so the next pass cleans up without
// announcing a recovery.
//
//stress:repeat
func TestPostSyncHousekeeping_CanceledContextIsQuiet(t *testing.T) {
	t.Parallel()

	syncRoot := t.TempDir()
	rootPartial := filepath.Join(syncRoot, testOwnedPartialName("root.txt"))
	require.NoError(t, os.WriteFile(rootPartial, []byte("root"), 0o600))

	logBuf, logger := syncfixture.NewDebugLogBuffer()
	h := newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{}, syncstoretest.NewTestStore(t), logger)

	shuttingDown, cancel := context.WithCancel(t.Context())
	cancel()
	h.afterSync(shuttingDown, true)
	assert.NotContains(t, logBuf.String(), "level=WARN", "a clean shutdown warns about nothing")
	assert.FileExists(t, rootPartial, "no cleanup walk with a protected-root list that was not read")

	h.afterSync(t.Context(), true)
	assert.NoFileExists(t, rootPartial, "the next pass cleans up")
	assert.NotContains(t, logBuf.String(), "transfer cleanup resumes", "a shutdown is no failure streak to recover from")
}

// Validates: R-6.6.30
//
// A leftover download file or an expired upload session file the cleanup
// cannot remove is still there the next time housekeeping runs. Each of the
// two is one Warn per failure streak and Debug on repeats; the first run that
// removes the rest says so at Info, and a new streak warns once more.
func TestPostSyncHousekeeping_WarnsOncePerStreakWhenLeftoversCannotBeRemoved(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("the superuser ignores folder modes")
	}

	cases := []struct {
		name      string
		warn      string
		repeat    string
		recovered string
		// arrange returns an engine and a function that leaves one leftover
		// for its cleanup and returns the folder holding it.
		arrange func(t *testing.T, logger *slog.Logger) (*housekeeper, func() string)
	}{
		{
			name:      "leftover download file",
			warn:      "Could not remove every leftover download file",
			repeat:    "could not remove every leftover download file (still failing)",
			recovered: "leftover download files can be removed again",
			arrange: func(t *testing.T, logger *slog.Logger) (*housekeeper, func() string) {
				t.Helper()

				syncRoot := t.TempDir()
				locked := filepath.Join(syncRoot, "locked")
				require.NoError(t, os.Mkdir(locked, 0o700))

				return newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{}, nil, logger), func() string {
					partial := filepath.Join(locked, testOwnedPartialName("stuck.txt"))
					require.NoError(t, os.WriteFile(partial, []byte("x"), 0o600))

					return locked
				}
			},
		},
		{
			name:      "expired upload session file",
			warn:      "Could not remove every expired upload session file",
			repeat:    "could not remove every expired upload session file (still failing)",
			recovered: "expired upload session files can be removed again",
			arrange: func(t *testing.T, logger *slog.Logger) (*housekeeper, func() string) {
				t.Helper()

				dataDir := t.TempDir()
				h := newTestHousekeeper(t, t.TempDir(), syncdomain.ContentFilterConfig{}, nil, logger)
				h.sessionStore = driveops.NewSessionStore(dataDir, logger)

				return h, func() string { return saveStaleEngineSession(t, dataDir) }
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			logs, logger := syncfixture.NewDebugLogBuffer()
			h, leaveLeftover := tc.arrange(t, logger)

			dir := leaveLeftover()
			leftovers := func() int {
				entries, err := os.ReadDir(dir)
				require.NoError(t, err)

				return len(entries)
			}
			makeReadOnlyForTest(t, dir)

			h.afterSync(t.Context(), true)
			h.afterSync(t.Context(), true)
			require.Equal(t, 1, countLogLines(logs.String(), tc.warn), "one Warn per streak: %s", logs.String())
			assert.Contains(t, logLineWith(logs.String(), tc.warn), "level=WARN")
			assert.Contains(t, logLineWith(logs.String(), tc.warn), "permission denied")
			require.Equal(t, 1, countLogLines(logs.String(), tc.repeat), "a repeat in the same streak is Debug")
			assert.Contains(t, logLineWith(logs.String(), tc.repeat), "level=DEBUG")
			assert.Equal(t, 1, leftovers(), "what could not be removed stays")

			// Recovery: the folder is writable again, the leftover goes and
			// the streak ends. A clean pass after that says nothing more.
			syncfixture.SetTestDirPermissions(t, dir, 0o700)
			h.afterSync(t.Context(), true)
			h.afterSync(t.Context(), true)
			assert.Zero(t, leftovers())
			require.Equal(t, 1, countLogLines(logs.String(), tc.recovered), logs.String())
			assert.Contains(t, logLineWith(logs.String(), tc.recovered), "level=INFO")
			assert.Equal(t, 1, countLogLines(logs.String(), tc.warn))

			// A new streak is reported once more.
			leaveLeftover()
			syncfixture.SetTestDirPermissions(t, dir, 0o500)
			h.afterSync(t.Context(), true)
			assert.Equal(t, 2, countLogLines(logs.String(), tc.warn), "a new streak is reported once more")
		})
	}
}

// downloadThatBreaksHalfway is a download the connection drops.
func downloadThatBreaksHalfway(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
	n, err := io.WriteString(w, "first half")
	if err != nil {
		return int64(n), fmt.Errorf("write partial: %w", err)
	}

	return int64(n), fmt.Errorf("reading the body: %w", io.ErrUnexpectedEOF)
}

// A download the connection dropped goes on in the next run: the cleanup that
// ends a one-shot sync leaves its partial.
//
// Validates: R-5.2.4
func TestRunOnce_AnInterruptedDownloadKeepsItsPartialForTheNextRun(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-film", "root", "film.mp4", "first half, second half")
	client := remote.client(t)
	client.DownloadFn = downloadThatBreaksHalfway
	eng, syncRoot := newTestEngine(t, client)

	report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})

	require.NoError(t, err)
	require.Equal(t, 1, report.Failed)
	partials, err := filepath.Glob(filepath.Join(syncRoot, testOwnedPartialName("film.mp4~v*")))
	require.NoError(t, err)
	require.Len(t, partials, 1)
	got, err := os.ReadFile(partials[0])
	require.NoError(t, err)
	assert.Equal(t, "first half", string(got))
}

// partialsUnder are the partial files under a folder, by rooted path.
func partialsUnder(t *testing.T, root string) (found []string) {
	t.Helper()

	require.NoError(t, filepath.WalkDir(root, func(at string, d fs.DirEntry, err error) error {
		if err == nil && synctree.IsOwnedTransferArtifactName(d.Name()) {
			var rel string
			rel, err = filepath.Rel(root, at)
			found = append(found, rel)
		}

		return err //nolint:wrapcheck // the test ends with any
	}))

	return found
}

// The next look at the sync folder removes the partial of an interrupted
// download that nothing wants any more, wherever it finds it, and leaves the one
// the next attempt resumes.
//
// Validates: R-5.2.2, R-5.2.4
func TestRunOnce_ALookRemovesThePartialsNoDownloadGoesOnFrom(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name  string
		since func(t *testing.T, remote *moveScenarioRemote, syncRoot string)
		mode  syncdomain.SyncMode
		opts  RunOptions
		want  func(before string) []string
	}{
		{
			name:  "still due",
			since: func(*testing.T, *moveScenarioRemote, string) {},
			want:  func(before string) []string { return []string{before} },
		},
		{
			name: "its folder was renamed here",
			since: func(t *testing.T, _ *moveScenarioRemote, syncRoot string) {
				t.Helper()
				require.NoError(t, os.Rename(filepath.Join(syncRoot, "docs"), filepath.Join(syncRoot, "papers")))
			},
			want: func(before string) []string { return []string{filepath.Join("papers", filepath.Base(before))} },
		},
		{
			name: "the file changed",
			since: func(t *testing.T, remote *moveScenarioRemote, _ string) {
				t.Helper()
				remote.setContent(t, "item-film", "another film")
			},
		},
		{
			name: "the file changed and its folder was renamed here",
			since: func(t *testing.T, remote *moveScenarioRemote, syncRoot string) {
				t.Helper()
				remote.setContent(t, "item-film", "another film")
				require.NoError(t, os.Rename(filepath.Join(syncRoot, "docs"), filepath.Join(syncRoot, "papers")))
			},
		},
		{
			name:  "the file went",
			since: func(_ *testing.T, remote *moveScenarioRemote, _ string) { remote.deleteRemotely("item-film") },
		},
		{
			name:  "the file went, and a dry run looks",
			since: func(_ *testing.T, remote *moveScenarioRemote, _ string) { remote.deleteRemotely("item-film") },
			opts:  RunOptions{DryRun: true},
			want:  func(before string) []string { return []string{before} },
		},
		{
			name:  "still due, and a sync that only uploads looks",
			since: func(*testing.T, *moveScenarioRemote, string) {},
			mode:  syncdomain.SyncUploadOnly,
			want:  func(before string) []string { return []string{before} },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-docs", "root", "docs")
			remote.addFile(t, "item-film", "item-docs", "film.mp4", "first half, second half")
			client := remote.client(t)
			client.DownloadFn = downloadThatBreaksHalfway
			eng, syncRoot := newTestEngine(t, client)
			_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)
			before := partialsUnder(t, syncRoot)
			require.Len(t, before, 1)
			tc.since(t, remote, syncRoot)
			client.DownloadFn = func(context.Context, driveid.ID, string, io.Writer) (int64, error) {
				return 0, errors.New("no download gets through")
			}
			var want []string
			if tc.want != nil {
				want = tc.want(before[0])
			}

			_, err = eng.RunOnce(t.Context(), tc.mode, tc.opts)

			require.NoError(t, err)
			assert.Equal(t, want, partialsUnder(t, syncRoot))
		})
	}
}

// A running watch removes a leftover partial with its next look, wherever it is
// by then: nothing has to remember where a download left it.
//
// Validates: R-5.2.2
func TestRunSteadyStateReplan_RemovesAPartialNothingGoesOnFrom(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngine(t, newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID)).client(t))
	setupWatchEngine(t, eng)
	rt := testEngineFlow(t, eng)
	syncfixture.WriteLocalFile(t, syncRoot, filepath.Join("papers", testOwnedPartialName("film.mp4~v0123456789ab")), "half")

	applied, err := rt.runSteadyStateReplan(t.Context(), &runPipeline{mode: syncdomain.SyncBidirectional})

	require.NoError(t, err)
	require.True(t, applied)
	assert.Empty(t, partialsUnder(t, syncRoot))
}

// What a look finds and is not the partial of a sync's own download is not
// sync's to remove: the partial of a get into the sync folder, which may be
// running, what another program downloads, and what is in the folder of a
// shared folder or in one that is ignored.
//
// Validates: R-2.4.10, R-6.2.7
func TestRunOnce_ALookLeavesThePartialsOfOthers(t *testing.T) {
	t.Parallel()

	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), &syncfixture.EngineMockClient{}, t.TempDir(), func(in *engineInputs) {
		in.ShortcutNamespaceID = syncfixture.ShortcutNamespaceTestID
		in.ContentFilter = syncdomain.ContentFilterConfig{IgnoredDirs: []string{"ignored"}, IgnoreJunkFiles: true}
	})
	partial := testOwnedPartialName("a.txt~v0123456789ab")
	leave := []string{
		driveops.DownloadPartialPath("a.txt", driveops.DownloadOptsForItem(&graph.Item{ETag: "v1"})),
		"installer.dmg.partial",
		filepath.Join("ignored", partial),
		filepath.Join("shared", partial),
	}
	for _, path := range append([]string{partial}, leave...) {
		syncfixture.WriteLocalFile(t, syncRoot, path, "half")
	}
	identity, err := eng.syncTree.FolderIdentity("shared")
	require.NoError(t, err)
	require.NoError(t, eng.store.ReplaceShortcutRootsForTest(t.Context(), []syncshortcut.ShortcutRootRecord{
		sharedFolderAt("binding-1", "shared", &identity),
	}))

	_, err = eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})

	require.NoError(t, err)
	assert.NoFileExists(t, filepath.Join(syncRoot, partial))
	for _, path := range leave {
		assert.FileExists(t, filepath.Join(syncRoot, path))
	}
}

// A leftover the disk refuses to remove is one Warn while it stays, and one that
// is gone by itself is none.
//
// Validates: R-6.6.30
func TestHousekeeper_RemovePartialsWarnsOncePerStreak(t *testing.T) {
	t.Parallel()

	if os.Geteuid() == 0 {
		t.Skip("the superuser ignores folder modes")
	}

	logs, logger := syncfixture.NewDebugLogBuffer()
	syncRoot := t.TempDir()
	stuck := filepath.Join("locked", testOwnedPartialName("a"))
	syncfixture.WriteLocalFile(t, syncRoot, stuck, "half")
	makeReadOnlyForTest(t, filepath.Join(syncRoot, "locked"))
	h := newTestHousekeeper(t, syncRoot, syncdomain.ContentFilterConfig{}, nil, logger)

	h.removePartials([]string{testOwnedPartialName("gone")})
	assert.NotContains(t, logs.String(), "level=WARN")
	h.removePartials([]string{stuck})
	h.removePartials([]string{stuck})
	assert.Equal(t, 1, countLogLines(logs.String(), "level=WARN"), logs.String())

	syncfixture.SetTestDirPermissions(t, filepath.Join(syncRoot, "locked"), 0o700)
	h.removePartials([]string{stuck})
	assert.NoFileExists(t, filepath.Join(syncRoot, stuck))
	assert.Equal(t, 1, countLogLines(logs.String(), "leftover download files can be removed again"))
}
