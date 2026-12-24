package e2e

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The IDs of the fake drive: the shared folder is on its owner's drive, the
// shortcuts to it on the user's own.
const (
	fakeTargetDriveID = "00000000000000AA"
	fakeTargetItemID  = "AA!7"
	fakeMadeName      = madeShortcutPrefix + "1"
	fakeFolderName    = madeShortcutFolderPrefix + "1"
	fakeRootChildren  = "/me/drive/root/children"
)

// fakeOwnDrive is the user's own drive as shortcutMaker asks for it: the
// root, folders in it, and the undocumented create. It answers a request it
// does not know with 400 and records every delete.
type fakeOwnDrive struct {
	mu       sync.Mutex
	server   *httptest.Server
	children map[string][]map[string]any
	deletes  []string
	creates  int

	createStatus    int  // the create's answer; 0 is 201
	appearsAfter    int  // listings of the root before a created shortcut shows
	neverAppears    bool // a created shortcut never shows
	nameOnCreate    string
	deleteStatus    int // the answer of a delete that does nothing; 0 deletes
	pagedListing    bool
	pending         map[string]any
	listingsPending int
	serveErrs       []error
}

func newFakeOwnDrive(t *testing.T) *fakeOwnDrive {
	t.Helper()

	drive := &fakeOwnDrive{children: map[string][]map[string]any{"root": {
		{"id": "BB!1", "name": "notes.txt", "file": map[string]any{}},
		{"id": "BB!2", "name": "elsewhere", "remoteItem": map[string]any{
			"id": "AA!8", "folder": map[string]any{}, "parentReference": map[string]any{"driveId": fakeTargetDriveID},
		}},
	}}}
	drive.server = httptest.NewServer(drive)
	t.Cleanup(func() {
		drive.server.Close()
		assert.Empty(t, drive.serveErrs, "the fake drive could not answer")
	})

	return drive
}

func fakeShortcut(id, name string) map[string]any {
	// OneDrive spells one drive ID in either case and drops leading zeros.
	return map[string]any{"id": id, "name": name, "remoteItem": map[string]any{
		"id": "aa!7", "folder": map[string]any{}, "parentReference": map[string]any{"driveId": "aa"},
	}}
}

func (d *fakeOwnDrive) put(parent string, item map[string]any) {
	d.children[parent] = append(d.children[parent], item)
}

func (d *fakeOwnDrive) names(parent string) []any {
	d.mu.Lock()
	defer d.mu.Unlock()

	names := []any{}
	for _, item := range d.children[parent] {
		names = append(names, item["name"])
	}

	return names
}

func (d *fakeOwnDrive) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	defer d.mu.Unlock()

	itemID, isItem := strings.CutPrefix(r.URL.Path, "/me/drive/items/")
	switch {
	case r.Header.Get("Authorization") != "Bearer token":
		w.WriteHeader(http.StatusUnauthorized)
	case r.Method == http.MethodPost && r.URL.Path == fakeRootChildren:
		d.create(w, r)
	case r.Method == http.MethodGet && r.URL.Path == fakeRootChildren:
		d.showPending()
		d.list(w, r, "root")
	case r.Method == http.MethodGet && isItem && strings.HasSuffix(itemID, "/children"):
		d.list(w, r, strings.TrimSuffix(itemID, "/children"))
	case r.Method == http.MethodDelete && isItem:
		d.remove(w, itemID)
	default:
		w.WriteHeader(http.StatusBadRequest)
	}
}

func (d *fakeOwnDrive) create(w http.ResponseWriter, r *http.Request) {
	d.creates++
	var body ownDriveItem
	if json.NewDecoder(r.Body).Decode(&body) != nil || body.RemoteItem == nil ||
		body.RemoteItem.ID != fakeTargetItemID || body.RemoteItem.ParentReference.DriveID != fakeTargetDriveID {
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	name := body.Name
	if d.nameOnCreate != "" {
		name = d.nameOnCreate
	}
	status := d.createStatus
	if status == 0 {
		status = http.StatusCreated
	}
	if status < http.StatusBadRequest || status >= http.StatusInternalServerError {
		d.pending = fakeShortcut("BB!9", name)
	}
	w.WriteHeader(status)
	if _, err := io.WriteString(w, `{"error":{"code":"fakeCode","message":"fake answer"}}`); err != nil {
		d.serveErrs = append(d.serveErrs, err)
	}
}

func (d *fakeOwnDrive) showPending() {
	if d.pending == nil || d.neverAppears {
		return
	}
	d.listingsPending++
	if d.listingsPending > d.appearsAfter {
		d.put("root", d.pending)
		d.pending = nil
	}
}

func (d *fakeOwnDrive) list(w http.ResponseWriter, r *http.Request, parent string) {
	if r.Header.Get("Prefer") != "Include-Feature=AddToOneDrive" {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	items := d.children[parent]
	page := map[string]any{"value": items}
	if d.pagedListing && len(items) > 1 {
		page["value"] = items[:1]
		page["@odata.nextLink"] = d.server.URL + r.URL.Path + "?page=2"
		if r.URL.RawQuery == "page=2" {
			page = map[string]any{"value": items[1:]}
		}
	}
	if err := json.NewEncoder(w).Encode(page); err != nil {
		d.serveErrs = append(d.serveErrs, err)
	}
}

func (d *fakeOwnDrive) remove(w http.ResponseWriter, itemID string) {
	d.deletes = append(d.deletes, itemID)
	if d.deleteStatus != 0 {
		w.WriteHeader(d.deleteStatus)
		return
	}
	for parent, items := range d.children {
		for i := range items {
			if items[i]["id"] == itemID {
				d.children[parent] = append(append([]map[string]any{}, items[:i]...), items[i+1:]...)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
	}
	w.WriteHeader(http.StatusNotFound)
}

func (d *fakeOwnDrive) maker() *shortcutMaker {
	return &shortcutMaker{
		baseURL: d.server.URL,
		client:  d.server.Client(),
		token:   func(context.Context) (string, error) { return "token", nil },
		pause:   func(ctx context.Context, _ time.Duration) error { return ctx.Err() },
		target:  shortcutTarget{driveID: fakeTargetDriveID, itemID: fakeTargetItemID},
	}
}

// Validates: R-6.10.46
func TestShortcutMaker_Make(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		setUp       func(*fakeOwnDrive)
		wantErr     string // empty: the shortcut is made
		wantCreates int
	}{
		{name: "created", setUp: func(*fakeOwnDrive) {}, wantCreates: 1},
		{name: "created and shown late", setUp: func(d *fakeOwnDrive) { d.appearsAfter = 5 }, wantCreates: 1},
		{name: "on the listing's second page", setUp: func(d *fakeOwnDrive) { d.pagedListing = true }, wantCreates: 1},
		{
			name:        "503 and then it appears",
			setUp:       func(d *fakeOwnDrive) { d.createStatus, d.appearsAfter = 503, 20 },
			wantCreates: 1,
		},
		{
			name:        "503 and it never appears",
			setUp:       func(d *fakeOwnDrive) { d.createStatus, d.neverAppears = 503, true },
			wantErr:     "HTTP 503",
			wantCreates: shortcutCreateTries,
		},
		{
			name:        "created but it never appears",
			setUp:       func(d *fakeOwnDrive) { d.neverAppears = true },
			wantErr:     "HTTP 201",
			wantCreates: shortcutCreateTries,
		},
		{
			name:        "refused",
			setUp:       func(d *fakeOwnDrive) { d.createStatus = 400 },
			wantErr:     "fakeCode",
			wantCreates: 1,
		},
		{
			name:        "made under a name of OneDrive's own",
			setUp:       func(d *fakeOwnDrive) { d.nameOnCreate = "Shared" },
			wantErr:     "another name",
			wantCreates: 1,
		},
		{
			name:    "a shortcut to the folder no test made is there",
			setUp:   func(d *fakeOwnDrive) { d.put("root", fakeShortcut("BB!5", "Shared")) },
			wantErr: "no test made",
		},
		{
			name:        "a killed run left one",
			setUp:       func(d *fakeOwnDrive) { d.put("root", fakeShortcut("BB!5", madeShortcutPrefix+"0")) },
			wantCreates: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			drive := newFakeOwnDrive(t)
			tt.setUp(drive)
			made, err := drive.maker().make(t.Context(), fakeMadeName)

			assert.Equal(t, tt.wantCreates, drive.creates)
			assert.NotContains(t, drive.deletes, fakeTargetItemID)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				assert.NotContains(t, drive.names("root"), fakeMadeName)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "BB!9", made.id)
			assert.Equal(t, []any{"notes.txt", "elsewhere", fakeMadeName}, drive.names("root"))
		})
	}
}

// Validates: R-6.10.46
func TestShortcutMaker_ForeignShortcutIsKept(t *testing.T) {
	t.Parallel()

	drive := newFakeOwnDrive(t)
	drive.put("root", fakeShortcut("BB!5", "Shared"))
	_, err := drive.maker().make(t.Context(), fakeMadeName)
	require.ErrorIs(t, err, errForeignShortcut)
	require.NoError(t, drive.maker().clear(t.Context(), ""))
	assert.Empty(t, drive.deletes)
}

// Validates: R-6.10.46
func TestShortcutMaker_Ensure(t *testing.T) {
	t.Parallel()

	present := newFakeOwnDrive(t)
	present.put("root", fakeShortcut("BB!5", "Shared"))
	require.NoError(t, present.maker().ensure(t.Context(), "Shared"))
	assert.Zero(t, present.creates, "one already there is not made again")

	missing := newFakeOwnDrive(t)
	require.NoError(t, missing.maker().ensure(t.Context(), "Shared"))
	assert.Equal(t, []any{"notes.txt", "elsewhere", "Shared"}, missing.names("root"))
	assert.Empty(t, missing.deletes)
}

// Validates: R-6.10.46
func TestShortcutMaker_Clear(t *testing.T) {
	t.Parallel()

	folder := map[string]any{"id": "BB!F", "name": fakeFolderName, "folder": map[string]any{}}
	tests := []struct {
		name        string
		setUp       func(*fakeOwnDrive)
		madeID      string
		wantErr     error
		wantDeletes []string
	}{
		{
			name:        "the test's own, under a name the test gave it",
			setUp:       func(d *fakeOwnDrive) { d.put("root", fakeShortcut("BB!9", "renamed")) },
			madeID:      "BB!9",
			wantDeletes: []string{"BB!9"},
		},
		{
			name: "moved into a test's folder: the shortcut goes before the folder",
			setUp: func(d *fakeOwnDrive) {
				d.put("root", folder)
				d.put("BB!F", fakeShortcut("BB!9", fakeMadeName))
			},
			madeID:      "BB!9",
			wantDeletes: []string{"BB!9", "BB!F"},
		},
		{
			name: "a folder is kept while the shortcut is shown nowhere",
			setUp: func(d *fakeOwnDrive) {
				d.put("root", folder)
			},
			madeID:  "BB!9",
			wantErr: errShortcutNotCleared,
		},
		{
			name: "a folder that holds another shortcut is kept",
			setUp: func(d *fakeOwnDrive) {
				d.put("root", folder)
				d.put("BB!F", fakeShortcut("BB!5", "Shared"))
			},
			wantErr: errShortcutNotCleared,
		},
		{
			name: "the ID is an ordinary folder's",
			setUp: func(d *fakeOwnDrive) {
				d.put("root", map[string]any{"id": "BB!9", "name": fakeMadeName, "folder": map[string]any{}})
			},
			madeID:  "BB!9",
			wantErr: errNotAShortcut,
		},
		{
			name:    "the ID is a shortcut to another folder",
			setUp:   func(*fakeOwnDrive) {},
			madeID:  "BB!2",
			wantErr: errNotAShortcut,
		},
		{
			name:   "the test deleted it",
			setUp:  func(*fakeOwnDrive) {},
			madeID: "BB!9",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			drive := newFakeOwnDrive(t)
			tt.setUp(drive)
			err := drive.maker().clear(t.Context(), tt.madeID)

			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantDeletes, drive.deletes)
		})
	}
}

// Validates: R-6.10.46
func TestShortcutMaker_ClearConfirmsTheRemoval(t *testing.T) {
	t.Parallel()

	drive := newFakeOwnDrive(t)
	drive.put("root", fakeShortcut("BB!9", fakeMadeName))
	drive.deleteStatus = http.StatusServiceUnavailable
	err := drive.maker().clear(t.Context(), "BB!9")
	require.ErrorIs(t, err, errShortcutNotCleared)
	require.ErrorContains(t, err, "HTTP 503")

	// The delete's answer alone is no proof either.
	drive.deleteStatus = http.StatusNoContent
	require.ErrorIs(t, drive.maker().clear(t.Context(), "BB!9"), errShortcutNotCleared)
}

// Validates: R-6.10.46
//
// The next run's preflight scrub deletes what these names match by path and
// with all it holds: no shortcut, and no folder a shortcut is moved into, may
// have such a name.
func TestShortcutMaker_NamesAreNotTheScrubs(t *testing.T) {
	t.Parallel()

	for _, name := range []string{newMadeShortcutName(), newMadeShortcutFolderName()} {
		assert.False(t, isE2EArtifactName(name), name)
	}
}

// Validates: R-6.10.46
func TestGraphErrorText_PrintsNothingThatNamesAnAccount(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "accessDenied: Access denied",
		graphErrorText([]byte(`{"error":{"code":"accessDenied","message":"Access denied"},"createdBy":{"user":{"email":"owner@example.com"}}}`)))
	assert.Equal(t, "(no Graph error in the answer)",
		graphErrorText([]byte(`{"id":"1","createdBy":{"user":{"email":"owner@example.com"}}}`)))
}
