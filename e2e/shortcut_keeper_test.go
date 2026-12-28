package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The fake drive: the shared folder is on its owner's drive, the shortcuts are
// on the user's own.
const (
	fakeTargetDriveID = "00000000000000AA"
	fakeTargetItemID  = "AA!7"
	fakeRootID        = "BB!0"
	fakeShortcutID    = "BB!5"
	fakeFolderID      = "BB!F"
	fakeShortcutName  = "Shared"
	fakeFolderName    = shortcutFolderPrefix + "1"
)

type fakeItem struct {
	id, name, parent string
	isFolder         bool
	// target is the shared folder a shortcut leads to, as drive and item ID.
	target [2]string
}

// ourTarget is the test's shared folder as OneDrive may spell it: a drive ID
// comes in either case and without its leading zeros.
var ourTarget = [2]string{"aa", "aa!7"} //nolint:gochecknoglobals // a constant Go cannot spell as one.

// fakeOwnDrive is the user's own drive as ownDrive asks for it. It answers a
// request it does not know with 400, a create among them, and records every
// change it is asked for.
type fakeOwnDrive struct {
	mu      sync.Mutex
	server  *httptest.Server
	items   []fakeItem
	changes []string

	// staleFor listings show what stale holds instead of items: the delta
	// (staleDelta) or the listings of folders (staleChildren).
	stale                     []fakeItem
	staleFor                  int
	staleDelta, staleChildren bool

	moveStatus  int  // the answer to a move; 0 is 200
	isMoveLost  bool // a move is not made, whatever its answer
	movesToFail int  // so many moves answer moveStatus, the next ones 200
	readsToFail int  // so many reads answer 503
	pagedBy     int  // items on a page; 0 is all of them
	encodeErrs  []error
}

func newFakeOwnDrive(t *testing.T, items ...fakeItem) *fakeOwnDrive {
	t.Helper()

	drive := &fakeOwnDrive{items: append([]fakeItem{
		{id: "BB!1", name: "notes.txt", parent: fakeRootID},
		{id: "BB!2", name: "someone else's", parent: fakeRootID, target: [2]string{"aa", "aa!8"}},
	}, items...)}
	drive.server = httptest.NewServer(drive)
	t.Cleanup(func() {
		drive.server.Close()
		assert.Empty(t, drive.encodeErrs)
	})

	return drive
}

func shortcutAt(parent, name string) fakeItem {
	return fakeItem{id: fakeShortcutID, name: name, parent: parent, target: ourTarget}
}

func folderAt(id, parent, name string) fakeItem {
	return fakeItem{id: id, name: name, parent: parent, isFolder: true}
}

func (d *fakeOwnDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()

	if r.Header.Get("Authorization") != "Bearer token" {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	if r.Method == http.MethodGet && d.readsToFail > 0 {
		d.readsToFail--
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if r.Method == http.MethodGet {
		d.read(w, r)
		return
	}

	itemID, isItem := strings.CutPrefix(r.URL.Path, "/me/drive/items/")
	switch {
	case r.Method == http.MethodPatch && isItem:
		d.move(w, r, itemID)
	case r.Method == http.MethodDelete && isItem:
		d.changes = append(d.changes, "delete "+itemID)
		d.items = slices.DeleteFunc(d.items, func(item fakeItem) bool { return item.id == itemID })
		w.WriteHeader(http.StatusNoContent)
	default:
		d.changes = append(d.changes, "unknown "+r.Method)
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (d *fakeOwnDrive) read(w http.ResponseWriter, r *http.Request) {
	route := strings.TrimPrefix(r.URL.Path, "/me/drive/")
	itemID, isItem := strings.CutPrefix(route, "items/")
	folderID, isChildren := strings.CutSuffix(itemID, "/children")
	if route == "root/children" {
		folderID, isItem, isChildren = fakeRootID, true, true
	}
	switch prefer := r.Header.Get("Prefer"); {
	case route == "root":
		d.answer(w, map[string]any{"id": fakeRootID})
	case route == "root/delta" && prefer == deltaPrefer:
		d.list(w, r, d.shown(d.staleDelta), "")
	case isItem && isChildren && prefer == childrenPrefer:
		d.list(w, r, d.shown(d.staleChildren), folderID)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (d *fakeOwnDrive) shown(isStale bool) []fakeItem {
	if isStale && d.staleFor > 0 {
		d.staleFor--
		return d.stale
	}

	return d.items
}

func (d *fakeOwnDrive) list(w http.ResponseWriter, r *http.Request, items []fakeItem, parent string) {
	value := []map[string]any{}
	if parent == "" {
		// A delta may name an item twice, and one that is gone.
		value = append(value,
			map[string]any{"id": fakeShortcutID, "name": "an older word on it", "parentReference": map[string]any{"id": "BB!9"}},
			map[string]any{"id": "BB!8", "name": fakeShortcutName, "deleted": map[string]any{}})
	}
	isShortcutShown := false
	for _, item := range items {
		if parent != "" && item.parent != parent {
			continue
		}
		isShortcutShown = isShortcutShown || item.id == fakeShortcutID
		shown := map[string]any{"id": item.id, "name": item.name, "parentReference": map[string]any{"id": item.parent}}
		if item.isFolder {
			shown["folder"] = map[string]any{}
		}
		if item.target[0] != "" {
			shown["remoteItem"] = map[string]any{
				"id": item.target[1], "folder": map[string]any{}, "parentReference": map[string]any{"driveId": item.target[0]},
			}
		}
		value = append(value, shown)
	}
	if parent == "" && !isShortcutShown {
		value = value[1:]
	}

	page := map[string]any{"value": value}
	if d.pagedBy > 0 && len(value) > d.pagedBy {
		page = map[string]any{"value": value[:d.pagedBy], "@odata.nextLink": d.server.URL + r.URL.Path + "?page=2"}
		if r.URL.RawQuery == "page=2" {
			page = map[string]any{"value": value[d.pagedBy:]}
		}
	}
	d.answer(w, page)
}

func (d *fakeOwnDrive) answer(w http.ResponseWriter, body any) {
	if err := json.NewEncoder(w).Encode(body); err != nil {
		d.encodeErrs = append(d.encodeErrs, err)
	}
}

func (d *fakeOwnDrive) move(w http.ResponseWriter, r *http.Request, itemID string) {
	d.changes = append(d.changes, "move "+itemID)
	var body ownDriveItem
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.Name == "" || body.ParentReference.ID != fakeRootID {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if !d.isMoveLost {
		for i := range d.items {
			if d.items[i].id == itemID {
				d.items[i].name, d.items[i].parent = body.Name, body.ParentReference.ID
			}
		}
	}
	if d.moveStatus != 0 && d.movesToFail > 0 {
		d.movesToFail--
		w.WriteHeader(d.moveStatus)
		return
	}
	d.answer(w, map[string]any{})
}

func (d *fakeOwnDrive) own() *ownDrive {
	return &ownDrive{
		baseURL: d.server.URL,
		client:  d.server.Client(),
		token:   func(context.Context) (string, error) { return "token", nil },
		pause:   func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
	}
}

func (d *fakeOwnDrive) keeper() *shortcutKeeper {
	return &shortcutKeeper{
		drive:  d.own(),
		target: shortcutTarget{driveID: fakeTargetDriveID, itemID: fakeTargetItemID},
		name:   fakeShortcutName,
	}
}

type restoreCase struct {
	name        string
	items       []fakeItem
	setUp       func(*fakeOwnDrive)
	wantErr     error // nil: it is in its place
	wantChanges []string
}

func whereItIsCases() []restoreCase {
	inPlace := shortcutAt(fakeRootID, fakeShortcutName)
	folder := folderAt(fakeFolderID, fakeRootID, "any folder")
	moved := "move " + fakeShortcutID

	return []restoreCase{
		{name: "in its place", items: []fakeItem{inPlace}},
		{
			name:  "on a second page",
			items: []fakeItem{inPlace},
			setUp: func(d *fakeOwnDrive) { d.pagedBy = 2 },
		},
		{
			name:        "found elsewhere",
			items:       []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)},
			wantChanges: []string{moved},
		},
		{
			name: "found elsewhere, deep and renamed",
			items: []fakeItem{
				folder, folderAt("BB!G", fakeFolderID, "deeper"), shortcutAt("BB!G", movedShortcutPrefix+"1"),
			},
			wantChanges: []string{moved},
		},
		{
			name:        "renamed",
			items:       []fakeItem{shortcutAt(fakeRootID, movedShortcutPrefix+"1")},
			wantChanges: []string{moved},
		},
		{name: "missing", wantErr: errShortcutMissing},
		{
			name:    "not a shortcut: an ordinary folder of its name",
			items:   []fakeItem{folderAt("BB!6", fakeRootID, fakeShortcutName)},
			wantErr: errShortcutMissing,
		},
		{
			name: "someone else's shortcut of its name",
			items: []fakeItem{
				{id: "BB!6", name: fakeShortcutName, parent: fakeRootID, target: [2]string{"cc", "aa!7"}},
			},
			wantErr: errShortcutMissing,
		},
		{
			name: "an item with the shared folder's own ID is not touched",
			items: []fakeItem{
				{id: fakeTargetItemID, name: "x", parent: fakeRootID, target: ourTarget},
			},
			wantErr: errShortcutMissing,
		},
	}
}

func lateAnswerCases() []restoreCase {
	inPlace := shortcutAt(fakeRootID, fakeShortcutName)
	folder := folderAt(fakeFolderID, fakeRootID, "any folder")
	moved := "move " + fakeShortcutID

	return []restoreCase{
		{
			name:  "both listings miss it at first",
			items: []fakeItem{inPlace},
			setUp: func(d *fakeOwnDrive) { d.staleDelta, d.staleChildren, d.staleFor = true, true, 10 },
		},
		{
			name:  "only the root's listing shows it",
			items: []fakeItem{inPlace},
			setUp: func(d *fakeOwnDrive) { d.staleDelta, d.staleFor = true, 1000 },
		},
		{
			name:  "the root's listing still shows it where it no longer is",
			items: []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)},
			setUp: func(d *fakeOwnDrive) {
				d.staleChildren, d.staleFor, d.stale = true, 1, []fakeItem{inPlace}
			},
			wantChanges: []string{moved},
		},
		{
			name:  "the delta lags behind the move back",
			items: []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)},
			setUp: func(d *fakeOwnDrive) {
				d.staleDelta, d.staleFor = true, 1000
				d.stale = []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)}
			},
			wantChanges: []string{moved},
		},
		{
			name:        "the move answers 503 but happened",
			items:       []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)},
			setUp:       func(d *fakeOwnDrive) { d.moveStatus, d.movesToFail = 503, 1 },
			wantChanges: []string{moved},
		},
		{
			name:        "the move answers 503 and never happens",
			items:       []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)},
			setUp:       func(d *fakeOwnDrive) { d.moveStatus, d.movesToFail, d.isMoveLost = 503, 1000, true },
			wantErr:     errShortcutNotBack,
			wantChanges: slices.Repeat([]string{moved}, shortcutLooks),
		},
		{
			name:        "the move answers 200 and no listing shows it",
			items:       []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)},
			setUp:       func(d *fakeOwnDrive) { d.isMoveLost = true },
			wantErr:     errShortcutNotBack,
			wantChanges: []string{moved},
		},
		{
			name:  "a read answers 503 a few times",
			items: []fakeItem{inPlace},
			setUp: func(d *fakeOwnDrive) { d.readsToFail = 6 },
		},
		{
			name:    "a drive that cannot be read is not a missing shortcut",
			setUp:   func(d *fakeOwnDrive) { d.readsToFail = 1000 },
			wantErr: errShortcutNotBack,
		},
	}
}

// Validates: R-6.10.46
func TestShortcutKeeper_Restore(t *testing.T) {
	t.Parallel()

	for _, tt := range append(whereItIsCases(), lateAnswerCases()...) {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			drive := newFakeOwnDrive(t, tt.items...)
			if tt.setUp != nil {
				tt.setUp(drive)
			}
			_, err := drive.keeper().restore(t.Context())

			assert.Equal(t, tt.wantChanges, drive.changes)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			assert.Contains(t, drive.items, shortcutAt(fakeRootID, fakeShortcutName))
		})
	}
}

// Validates: R-6.10.46
func TestShortcutKeeper_Tidy(t *testing.T) {
	t.Parallel()

	inPlace := shortcutAt(fakeRootID, fakeShortcutName)
	folder := folderAt(fakeFolderID, fakeRootID, fakeFolderName)
	moved, removed := "move "+fakeShortcutID, "delete "+fakeFolderID
	tests := []struct {
		name        string
		items       []fakeItem
		setUp       func(*fakeOwnDrive)
		wantErr     error
		wantChanges []string
	}{
		{name: "nothing to do", items: []fakeItem{inPlace}},
		{
			name:        "the shortcut comes out before its folder goes",
			items:       []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)},
			wantChanges: []string{moved, removed},
		},
		{
			name:  "no folder goes on the word of a listing alone",
			items: []fakeItem{folder, shortcutAt(fakeFolderID, fakeShortcutName)},
			setUp: func(d *fakeOwnDrive) {
				// The delta and the root's listing are both behind the move.
				d.staleDelta, d.staleChildren, d.staleFor = true, true, 4
				d.stale = []fakeItem{folder, inPlace}
			},
			wantChanges: []string{moved, removed},
		},
		{
			name:        "a folder that is not empty is kept",
			items:       []fakeItem{inPlace, folder, {id: "BB!7", name: "kept.txt", parent: fakeFolderID}},
			wantErr:     errShortcutFolderKept,
			wantChanges: []string{moved},
		},
		{
			name: "a folder that holds another shortcut is kept",
			items: []fakeItem{
				inPlace, folder,
				{id: "BB!7", name: "theirs", parent: fakeFolderID, target: [2]string{"cc", "cc!1"}},
			},
			wantErr:     errShortcutFolderKept,
			wantChanges: []string{moved},
		},
		{
			name:    "no folder goes while the shortcut is missing",
			items:   []fakeItem{folder},
			wantErr: errShortcutMissing,
		},
		{
			name:        "no folder goes while OneDrive refuses the move",
			items:       []fakeItem{inPlace, folder},
			setUp:       func(d *fakeOwnDrive) { d.moveStatus, d.movesToFail = 503, 1000 },
			wantErr:     errShortcutFolderKept,
			wantChanges: slices.Repeat([]string{moved}, shortcutLooks),
		},
		{
			name: "a shortcut with such a folder's name is no folder",
			items: []fakeItem{
				inPlace,
				{id: "BB!7", name: fakeFolderName, parent: fakeRootID, isFolder: true, target: [2]string{"cc", "cc!1"}},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			drive := newFakeOwnDrive(t, tt.items...)
			if tt.setUp != nil {
				tt.setUp(drive)
			}
			err := drive.keeper().tidy(t.Context())

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantChanges, drive.changes)
			if tt.wantErr == nil {
				assert.Contains(t, drive.items, inPlace)
			}
		})
	}
}

// Validates: R-6.10.46
//
// The preflight scrub deletes what a run left by name and with all it holds,
// so it keeps whatever holds a shortcut.
func TestOwnDrive_ArtifactsKeepsWhatHoldsAShortcut(t *testing.T) {
	t.Parallel()

	drive := newFakeOwnDrive(t,
		folderAt("BB!10", fakeRootID, "e2e-empty"),
		folderAt("BB!11", fakeRootID, "e2e-files"),
		fakeItem{id: "BB!12", name: "a.txt", parent: "BB!11"},
		folderAt("BB!13", fakeRootID, "e2e-holds-it"),
		folderAt("BB!14", "BB!13", "deeper"),
		shortcutAt("BB!14", "any name"),
		fakeItem{id: "BB!15", name: "e2e-shortcut", parent: fakeRootID, target: [2]string{"cc", "cc!1"}},
		fakeItem{id: "BB!16", name: "e2e-file.txt", parent: fakeRootID},
		folderAt("BB!17", fakeRootID, "mine"),
	)
	drive.readsToFail = 1

	deletable, kept, err := drive.own().artifacts(t.Context())
	require.NoError(t, err)
	assert.Equal(t, []string{"e2e-empty", "e2e-files", "e2e-file.txt"}, itemNames(deletable))
	assert.Equal(t, []string{"e2e-holds-it", "e2e-shortcut"}, itemNames(kept))
	assert.Empty(t, drive.changes)

	// A folder that cannot be listed is not one without a shortcut.
	drive.readsToFail = 1000
	_, _, err = drive.own().artifacts(t.Context())
	require.ErrorContains(t, err, "HTTP 503")
}

// Validates: R-6.10.46
//
// A test of the account's own files leaves every shortcut out of its sync, so
// each one is found, in the root and below it.
func TestOwnDrive_ShortcutPaths(t *testing.T) {
	t.Parallel()

	fake := newFakeOwnDrive(t,
		fakeItem{id: fakeRootID, name: "root", isFolder: true},
		folderAt("BB!3", fakeRootID, "holds it"),
		folderAt("BB!4", "BB!3", "deeper"),
		shortcutAt("BB!4", "below"),
		folderAt("BB!6", fakeRootID, "holds none"),
	)
	fake.pagedBy = 2

	paths, err := fake.own().shortcutPaths(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"holds it/deeper/below", "someone else's"}, paths)
}

// Validates: R-6.10.27
//
// The names a run records before its first test are those of what no test
// made; the root's and a test's own stay readable in the log.
func TestOwnDrive_ForeignNamesLeaveOutWhatATestMade(t *testing.T) {
	t.Parallel()

	fake := newFakeOwnDrive(t,
		fakeItem{id: fakeRootID, name: "root", isFolder: true},
		folderAt("BB!3", fakeRootID, "Planted Holiday"),
		fakeItem{id: "BB!4", name: "planted.jpg", parent: "BB!3"},
		folderAt("BB!6", fakeRootID, "e2e-left-behind"),
		folderAt("BB!7", "BB!6", "sub"),
		fakeItem{id: "BB!8", name: "report.txt", parent: "BB!7"},
	)
	fake.pagedBy = 2

	names, err := fake.own().foreignNames(t.Context())
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"notes.txt", "someone else's", "Planted Holiday", "planted.jpg"}, names)
}

func itemNames(items []ownDriveItem) []string {
	names := make([]string, 0, len(items))
	for i := range items {
		names = append(names, items[i].Name)
	}

	return names
}

func TestOwnDrive_ChangesSinceNamesTheFieldsOfEveryPage(t *testing.T) {
	t.Parallel()

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		link := "http://" + r.Host + "/me/drive/root/delta?token="
		answer := map[string]string{
			"latest": `{"value":[],"@odata.deltaLink":"` + link + `one"}`,
			"one":    `{"value":[{"id":"a","deleted":{},"name":"secret"}],"@odata.nextLink":"` + link + `two"}`,
			"two":    `{"value":[{"id":"b","folder":{}}],"@odata.deltaLink":"` + link + `three"}`,
			"three":  `{"value":[]}`,
		}[r.URL.Query().Get("token")]
		_, err := w.Write([]byte(answer))
		assert.NoError(t, err)
	}))
	defer server.Close()
	drive := (&fakeOwnDrive{server: server}).own()

	none, position, err := drive.changesSince(t.Context(), "")
	require.NoError(t, err)
	assert.Empty(t, none)
	changes, position, err := drive.changesSince(t.Context(), position)
	require.NoError(t, err)
	require.Len(t, changes, 2)
	assert.Equal(t, []string{"deleted", "id", "name"}, changes[0].fields())
	assert.Equal(t, []string{"folder", "id"}, changes[1].fields())
	_, _, err = drive.changesSince(t.Context(), position)
	require.Error(t, err, "an answer without a position")
}

// Validates: R-6.10.46
//
// The scrub deletes what these names match with all it holds.
func TestShortcutNamesAreNotTheScrubs(t *testing.T) {
	t.Parallel()

	for _, name := range []string{newMovedShortcutName(), newShortcutFolderName()} {
		assert.False(t, isE2EArtifactName(name), name)
	}
}

// Validates: R-6.10.46
func TestMissingShortcutText_SaysWhatAPersonHasToDo(t *testing.T) {
	t.Parallel()

	assert.Equal(t, `the writable shortcut is missing and only a person can add it: signed in to OneDrive's web page as `+
		`drive-2's account (ONEDRIVE_TEST_SHORTCUT_WRITABLE_PARENT_DRIVE), use "Add shortcut to My files" on the writable `+
		`shared folder and give the shortcut the name in ONEDRIVE_TEST_SHORTCUT_WRITABLE_NAME`,
		missingShortcutText(shortcutFixtureWritable, "drive-2"))
	assert.Contains(t, missingShortcutText(shortcutFixtureReadOnly, "drive-1"), "ONEDRIVE_TEST_SHORTCUT_READONLY_NAME")
}

// Validates: R-6.10.46
func TestGraphErrorText_PrintsNothingThatNamesAnAccount(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "accessDenied: Access denied",
		graphErrorText([]byte(`{"error":{"code":"accessDenied","message":"Access denied"},"createdBy":{"user":{"email":"owner@example.com"}}}`)))
	assert.Equal(t, "(no Graph error in the answer)",
		graphErrorText([]byte(`{"id":"1","createdBy":{"user":{"email":"owner@example.com"}}}`)))
}
