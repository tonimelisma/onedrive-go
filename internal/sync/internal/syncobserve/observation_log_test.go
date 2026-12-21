package syncobserve

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// recordsNamed returns the captured records with message, for path when one
// is given.
func recordsNamed(capture *synctest.LogCapture, message, path string) []synctest.CapturedRecord {
	var found []synctest.CapturedRecord
	for _, record := range capture.Records() {
		if record.Message == message && (path == "" || record.Attrs["path"] == path) {
			found = append(found, record)
		}
	}

	return found
}

func assertRecord(t *testing.T, record synctest.CapturedRecord, want map[string]string) {
	t.Helper()
	for key, value := range want {
		assert.Equal(t, value, record.Attrs[key], "%s of %q", key, record.Message)
	}
}

// newLogScanTree is a sync folder with an unchanged synced file, a changed
// one, a new file, a new folder and an entry of each skipped kind.
func newLogScanTree(t *testing.T) (string, *syncdomain.BaselineSnapshot) {
	t.Helper()
	dir := t.TempDir()
	old := time.Now().Add(-time.Hour)
	for name, content := range map[string]string{
		"same.txt": "same", "changed.txt": "new content", "new.txt": "n", "debug.log": "x", "bad:name.txt": "x",
	} {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
		require.NoError(t, os.Chtimes(path, old, old))
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "docs"), 0o700))
	require.NoError(t, os.Symlink("same.txt", filepath.Join(dir, "link")))

	same, err := os.Stat(filepath.Join(dir, "same.txt"))
	require.NoError(t, err)
	changed, err := os.Stat(filepath.Join(dir, "changed.txt"))
	require.NoError(t, err)

	return dir, syncfixture.BaselineWith(
		syncedFileAt(t, "same.txt", same, same.Size(), "h-same"),
		syncedFileAt(t, "changed.txt", changed, 1, "h-old"),
	)
}

// Validates: R-6.6.42
func TestFullScan_LogsWhatItDecidedAndCountsTheRest(t *testing.T) {
	t.Parallel()

	dir, baseline := newLogScanTree(t)
	capture, logger := synctest.NewLogCapture()
	clock := aheadClock{SyncClock: syncdomain.RealClock{}}
	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: baseline, Logger: logger, Clock: clock,
		ContentFilter: syncdomain.ContentFilterConfig{IgnoredPaths: []string{"*.log"}},
		Hooks: Hooks{HashFile: func(_ context.Context, path string) (string, error) {
			return "hash-of-" + filepath.Base(path), nil
		}},
	})
	tree := syncfixture.MustOpenSyncTree(t, dir)
	_, err := obs.FullScan(t.Context(), tree)
	require.NoError(t, err)

	perItem := []struct {
		message, path string
		attrs         map[string]string
	}{
		{message: "found a new local file", path: "new.txt", attrs: map[string]string{"hash": "hash-of-new.txt", "size": "1"}},
		{message: "found a new local folder", path: "docs"},
		{message: "a local file's content changed", path: "changed.txt", attrs: map[string]string{"hash": "hash-of-changed.txt"}},
		{message: "skipping symlink", path: "link"},
		{message: "skipping excluded entry", path: "debug.log"},
		{
			message: "skipping invalid entry", path: "bad:name.txt",
			attrs: map[string]string{"reason": string(syncdomain.IssueInvalidFilename)},
		},
	}
	for _, item := range perItem {
		found := recordsNamed(capture, item.message, item.path)
		if assert.Len(t, found, 1, "%s: %s", item.message, item.path) {
			assert.Equal(t, slog.LevelDebug, found[0].Level)
			assertRecord(t, found[0], item.attrs)
		}
	}
	done := recordsNamed(capture, "local observer completed full scan", "")
	require.Len(t, done, 1)
	assert.Equal(t, slog.LevelInfo, done[0].Level, "a scan of its own reports at Info")
	assertRecord(t, done[0], map[string]string{
		"unchanged": "1", "hashed": "2", "skip_notices": "3", "skip_notices_logged": "3", "change_notices_logged": "3",
	})
	assert.NotEmpty(t, done[0].Attrs["elapsed"])
	for _, record := range capture.Records() {
		assert.NotEqual(t, "same.txt", record.Attrs["path"], "an unchanged file gets no record: %q", record.Message)
	}

	// The next scan of the same observer finds the same things and only
	// counts them.
	_, err = obs.FullScan(t.Context(), tree)
	require.NoError(t, err)
	for _, item := range perItem {
		assert.Len(t, recordsNamed(capture, item.message, item.path), 1, "repeated: %s %s", item.message, item.path)
	}
	done = recordsNamed(capture, "local observer completed full scan", "")
	require.Len(t, done, 2)
	assertRecord(t, done[1], map[string]string{"skip_notices": "3", "skip_notices_logged": "0", "change_notices_logged": "0"})
}

// aheadClock reads a time past the racily-clean window of files just made.
type aheadClock struct{ syncdomain.SyncClock }

func (c aheadClock) Now() time.Time { return c.SyncClock.Now().Add(time.Hour) }

// A watch rescans every few minutes for days: a scan reports at Info only what
// no scan before it found, not the items still waiting to be synced.
//
// Validates: R-6.6.42
func TestSafetyScan_ReportsAtInfoOnlyWhenItFindsSomethingNew(t *testing.T) {
	t.Parallel()

	dir, baseline := newLogScanTree(t)
	capture, logger := synctest.NewLogCapture()
	obs := NewLocalObserver(&LocalObserverInputs{
		Baseline: baseline, Logger: logger, Batches: make(chan LocalObservation, 8),
		Clock: aheadClock{SyncClock: syncdomain.RealClock{}},
		Hooks: Hooks{HashFile: func(context.Context, string) (string, error) { return "scan-hash", nil }},
	})
	tree := syncfixture.MustOpenSyncTree(t, dir)

	steps := []struct {
		name   string
		change func()
		level  slog.Level
		found  string
	}{
		{name: "first scan finds what waits to be synced", level: slog.LevelInfo, found: "4"},
		{name: "nothing changed since", level: slog.LevelDebug, found: "0"},
		{name: "a new file", level: slog.LevelInfo, found: "1", change: func() {
			require.NoError(t, os.WriteFile(filepath.Join(dir, "late.txt"), []byte("late"), 0o600))
		}},
		{name: "a synced file gone", level: slog.LevelInfo, found: "1", change: func() {
			require.NoError(t, os.Remove(filepath.Join(dir, "same.txt")))
		}},
		{name: "still gone", level: slog.LevelDebug, found: "0"},
	}
	for i, step := range steps {
		if step.change != nil {
			step.change()
		}
		require.True(t, obs.runSafetyScan(t.Context(), tree), step.name)

		done := recordsNamed(capture, "safety scan complete", "")
		require.Len(t, done, i+1, step.name)
		assert.Equal(t, step.level, done[i].Level, step.name)
		assert.Equal(t, step.found, done[i].Attrs["newly_found"], step.name)
	}
	assert.Len(t, capture.AtLeast(slog.LevelInfo), 3, "one Info record for each scan that found something")
	assert.Len(t, recordsNamed(capture, "a synced item was not found on disk", "same.txt"), 1)
}

// Validates: R-6.6.42
func TestWatchHandlers_LogWhatBecameOfEachEvent(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		file    string // created before the event when set
		event   fsnotify.Op
		path    string
		message string
		attrs   map[string]string
	}{
		{
			name: "created file", file: "a.txt", event: fsnotify.Create, path: "a.txt",
			message: "watch: observed a local change", attrs: map[string]string{"deleted": "false", "hash": "h1", "size": "1"},
		},
		{
			name: "deleted file", event: fsnotify.Remove, path: "gone.txt",
			message: "watch: observed a local change", attrs: map[string]string{"deleted": "true"},
		},
		{
			name: "written file", file: "a.txt", event: fsnotify.Write, path: "a.txt",
			message: "watch: file written, hashing it once it is quiet",
		},
		{
			name: "excluded file", file: "a.log", event: fsnotify.Create, path: "a.log",
			message: "watch: skipping file", attrs: map[string]string{"event": "CREATE"},
		},
		{
			name: "late delete", file: "a.txt", event: fsnotify.Remove, path: "a.txt",
			message: "ignoring delete event for a path that still exists",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			if tt.file != "" {
				require.NoError(t, os.WriteFile(filepath.Join(dir, tt.file), []byte("x"), 0o600))
			}
			capture, logger := synctest.NewLogCapture()
			obs := NewLocalObserver(&LocalObserverInputs{
				Baseline: syncfixture.EmptyBaseline(), Logger: logger, Batches: make(chan LocalObservation, 4),
				ContentFilter: syncdomain.ContentFilterConfig{IgnoredPaths: []string{"*.log"}},
				Hooks:         Hooks{HashFile: func(context.Context, string) (string, error) { return "h1", nil }},
			})
			defer obs.cancelPendingTimers()
			tree := syncfixture.MustOpenSyncTree(t, dir)

			obs.HandleFsEvent(t.Context(), fsnotify.Event{Name: filepath.Join(tree.Path(), tt.path), Op: tt.event}, nil, tree)

			found := recordsNamed(capture, tt.message, tt.path)
			require.Len(t, found, 1)
			assertRecord(t, found[0], tt.attrs)
		})
	}
}

// Validates: R-6.6.42
func TestFullDelta_LogsChangesAndCountsUnchangedItems(t *testing.T) {
	t.Parallel()

	drive := driveid.New(synctest.TestDriveID)
	const link = "https://graph.microsoft.com/delta?token=SECRETTOKEN"
	capture, logger := synctest.NewLogCapture()
	obs := NewRemoteObserver(&RemoteObserverInputs{
		Fetcher: &mockDeltaFetcher{pages: []mockDeltaPage{{page: &graph.DeltaPage{
			Items: []graph.Item{
				{ID: "root", IsRoot: true, DriveID: drive},
				{ID: "same", Name: "same.txt", ParentID: "root", DriveID: drive, QuickXorHash: "h1"},
				{ID: "moved", Name: "after.txt", ParentID: "root", DriveID: drive, QuickXorHash: "h2"},
				{ID: "gone", DriveID: drive, IsDeleted: true},
				{ID: "new", Name: "new.txt", ParentID: "root", DriveID: drive, QuickXorHash: "h3", Size: 7},
			},
			DeltaLink: link,
		}}}},
		Baseline: syncfixture.BaselineWith(
			&syncdomain.BaselineEntry{Path: "same.txt", DriveID: drive, ItemID: "same", ItemType: syncdomain.ItemTypeFile, RemoteHash: "h1"},
			&syncdomain.BaselineEntry{Path: "before.txt", DriveID: drive, ItemID: "moved", ItemType: syncdomain.ItemTypeFile, RemoteHash: "h2"},
			&syncdomain.BaselineEntry{Path: "gone.txt", DriveID: drive, ItemID: "gone", ItemType: syncdomain.ItemTypeFile},
		),
		DriveID: drive,
		Logger:  logger,
	})

	_, _, err := obs.FullDelta(t.Context(), link)
	require.NoError(t, err)

	const change = "observed a remote change"
	for path, attrs := range map[string]map[string]string{
		"after.txt": {"old_path": "before.txt", "item_id": "moved", "deleted": "false"},
		"gone.txt":  {"item_id": "gone", "deleted": "true"},
		"new.txt":   {"item_id": "new", "synced_before": "false", "size": "7", "hash": "h3"},
	} {
		found := recordsNamed(capture, change, path)
		if assert.Len(t, found, 1, path) {
			assertRecord(t, found[0], attrs)
		}
	}
	assert.Empty(t, recordsNamed(capture, change, "same.txt"), "an unchanged item is only counted")

	sorted := recordsNamed(capture, "sorted the items of the change list", "")
	require.Len(t, sorted, 1)
	assertRecord(t, sorted[0], map[string]string{"items": "4", "changed": "2", "deleted": "1", "unchanged": "1", "skipped": "0"})
	done := recordsNamed(capture, "remote observer completed delta enumeration", "")
	require.Len(t, done, 1)
	assert.Equal(t, slog.LevelInfo, done[0].Level)
	assert.NotEmpty(t, done[0].Attrs["elapsed"])
	for _, record := range capture.Records() {
		for key, value := range record.Attrs {
			assert.NotContains(t, value, "SECRETTOKEN", "%s of %q", key, record.Message)
		}
	}
}
