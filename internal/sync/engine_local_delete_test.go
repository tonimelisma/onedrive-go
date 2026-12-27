package sync

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// rowsAfterTheEvents has the events seen so far ask for a plan, makes the scan
// it starts with, and returns the stored paths and types.
func rowsAfterTheEvents(t *testing.T, rt *engineFlow) []syncdomain.LocalStateRow {
	t.Helper()

	require.NotNil(t, rt.resources.dirtyBuf.FlushImmediate(), "the events ask for a plan")
	bl, err := rt.deps.store.Load(t.Context())
	require.NoError(t, err)
	_, _, err = rt.scanAndCommitLocal(t.Context(), bl)
	require.NoError(t, err)
	stored, err := rt.deps.store.ListLocalState(t.Context())
	require.NoError(t, err)
	rows := make([]syncdomain.LocalStateRow, len(stored))
	for i := range stored {
		rows[i] = syncdomain.LocalStateRow{Path: stored[i].Path, ItemType: stored[i].ItemType}
	}

	return rows
}

// Validates: R-2.8.8
//
// An event changes no row. The plan it asks for starts with a scan, and what is
// deleted has no row after it, with all that was in it, while what only shares
// the start of its name keeps its own.
func TestWatch_ADeletesRowsGoWithThePlansScan(t *testing.T) {
	t.Parallel()

	folder := func(path string) syncdomain.LocalStateRow {
		return syncdomain.LocalStateRow{Path: path, ItemType: syncdomain.ItemTypeFolder}
	}
	file := func(path string) syncdomain.LocalStateRow {
		return syncdomain.LocalStateRow{Path: path, ItemType: syncdomain.ItemTypeFile}
	}
	for name, tc := range map[string]struct {
		deleted string
		rows    []syncdomain.LocalStateRow
		left    []syncdomain.LocalStateRow
	}{
		"a folder": {
			deleted: "new",
			rows: []syncdomain.LocalStateRow{
				folder("new"), file("new-sibling.txt"), file("new/a.txt"), folder("new/nested"), file("new/nested/b.txt"),
			},
			left: []syncdomain.LocalStateRow{file("new-sibling.txt")},
		},
		"a file": {
			deleted: "report",
			rows:    []syncdomain.LocalStateRow{file("report"), folder("report-old"), file("report-old/a.txt"), file("report.txt")},
			left:    []syncdomain.LocalStateRow{folder("report-old"), file("report-old/a.txt"), file("report.txt")},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			eng, syncRoot := newTestEngine(t, &syncfixture.EngineMockClient{})
			setupWatchEngine(t, eng)
			rt := testEngineFlow(t, eng)
			rt.resources.dirtyBuf = syncobserve.NewDirtyBufferForTest(eng.logger)
			for i := range tc.rows {
				if tc.rows[i].ItemType == syncdomain.ItemTypeFolder {
					require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, tc.rows[i].Path), 0o700))
				} else {
					syncfixture.WriteLocalFile(t, syncRoot, tc.rows[i].Path, "x")
				}
			}
			handleWatchEvent(t, rt, tc.deleted, fsnotify.Create)
			require.Equal(t, tc.rows, rowsAfterTheEvents(t, rt))
			before, err := eng.store.ListLocalState(t.Context())
			require.NoError(t, err)

			require.NoError(t, os.RemoveAll(filepath.Join(syncRoot, tc.deleted)))
			handleWatchEvent(t, rt, tc.deleted, fsnotify.Remove)

			untouched, err := eng.store.ListLocalState(t.Context())
			require.NoError(t, err)
			assert.Equal(t, before, untouched, "the event itself changes no row")
			assert.Equal(t, tc.left, rowsAfterTheEvents(t, rt))
		})
	}
}
