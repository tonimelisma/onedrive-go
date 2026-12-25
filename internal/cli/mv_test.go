package cli

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// stubTS implements graph.TokenSource for tests.
type stubTS struct{}

func (s stubTS) Token(context.Context) (string, error) { return "test", nil }

func makeTestSession(t *testing.T, handler http.Handler) *driveops.MountSession {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	client, err := graph.NewClient(srv.URL, srv.Client(), stubTS{}, slog.New(slog.DiscardHandler), "test/1.0")
	require.NoError(t, err)

	return driveops.NewMountSession(&driveops.Session{
		Meta:    client,
		DriveID: driveid.New("test-drive-id"),
	}, "")
}

// --- resolveDest ---

func TestResolveDest_ForceReturnsExistingID(t *testing.T) {
	t.Parallel()

	session := makeTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// ResolveItem("dest.txt") → returns existing file
		writeTestResponsef(t, w, `{"id":"existing-file-id","name":"dest.txt","parentReference":{"id":"parent-folder-id","path":"/drive/root:"}}`)
	}))

	dest, err := resolveDest(t.Context(), session, "dest.txt", "source-id", "source.txt", true)
	require.NoError(t, err)
	assert.Equal(t, "parent-folder-id", dest.parentID)
	assert.Equal(t, "dest.txt", dest.newName)
	assert.Equal(t, "existing-file-id", dest.existingID, "should return existing file ID for deletion")
}

func TestResolveDest_ForceEmptyParentID(t *testing.T) {
	t.Parallel()

	session := makeTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// File exists but has no parentReference (shouldn't happen, but defensive)
		writeTestResponsef(t, w, `{"id":"file-id","name":"dest.txt"}`)
	}))

	dest, err := resolveDest(t.Context(), session, "dest.txt", "source-id", "source.txt", true)
	require.Error(t, err)
	assert.Empty(t, dest.parentID)
	assert.Contains(t, err.Error(), "parent")
}

func TestResolveDest_NoForceFileExists(t *testing.T) {
	t.Parallel()

	session := makeTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeTestResponsef(t, w, `{"id":"file-id","name":"dest.txt","parentReference":{"id":"p1","path":"/drive/root:"}}`)
	}))

	dest, err := resolveDest(t.Context(), session, "dest.txt", "source-id", "source.txt", false)
	require.Error(t, err)
	assert.Empty(t, dest.parentID)
	assert.Contains(t, err.Error(), "--force")
}

func TestResolveDest_FolderDest(t *testing.T) {
	t.Parallel()

	session := makeTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeTestResponsef(t, w, `{"id":"folder-id","name":"destdir","folder":{},"parentReference":{"id":"root-id","path":"/drive/root:"}}`)
	}))

	dest, err := resolveDest(t.Context(), session, "destdir", "source-id", "source.txt", false)
	require.NoError(t, err)
	assert.Equal(t, "folder-id", dest.parentID)
	assert.Equal(t, "source.txt", dest.newName)
	assert.Empty(t, dest.existingID, "folder dest should not return existingID")
	assert.True(t, dest.destIsDir, "folder dest should set destIsDir")
}

func TestResolveDest_NotFound(t *testing.T) {
	t.Parallel()

	callCount := 0
	session := makeTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		callCount++
		if callCount == 1 {
			// dest doesn't exist
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound"}}`)

			return
		}
		// parent exists
		writeTestResponsef(t, w, `{"id":"parent-id","name":"parentdir","folder":{},"parentReference":{"id":"root-id","path":"/drive/root:"}}`)
	}))

	dest, err := resolveDest(t.Context(), session, "parentdir/newname.txt", "source-id", "source.txt", false)
	require.NoError(t, err)
	assert.Equal(t, "parent-id", dest.parentID)
	assert.Equal(t, "newname.txt", dest.newName)
	assert.Empty(t, dest.existingID)
	assert.False(t, dest.destIsDir)
}

// With --force a destination that resolves to the source itself is a rename in
// place, so the move sets nothing aside, by either way of naming it.
func TestResolveDest_TheSourceIsNeverReplaced(t *testing.T) {
	t.Parallel()

	session := makeTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "file.txt:") || strings.HasSuffix(r.URL.Path, "file.txt") {
			writeTestResponsef(t, w, `{"id":"item-1","name":"file.txt","parentReference":{"id":"parent-1","path":"/drive/root:"}}`)
			return
		}
		writeTestResponsef(t, w, `{"id":"parent-1","name":"folder","folder":{},"parentReference":{"id":"root-id","path":"/drive/root:"}}`)
	}))

	for _, destPath := range []string{"folder/file.txt", "folder"} {
		dest, err := resolveDest(t.Context(), session, destPath, "item-1", "file.txt", true)
		require.NoError(t, err)
		assert.Equal(t, "parent-1", dest.parentID)
		assert.Empty(t, dest.existingID, destPath)
	}
}

func TestIsNoOpMove(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		dest     destInfo
		srcPID   string
		srcName  string
		wantNoop bool
	}{
		{
			name:     "same parent and name",
			dest:     destInfo{parentID: "p1", newName: "file.txt"},
			srcPID:   "p1",
			srcName:  "file.txt",
			wantNoop: true,
		},
		{
			name:     "different parent",
			dest:     destInfo{parentID: "p2", newName: "file.txt"},
			srcPID:   "p1",
			srcName:  "file.txt",
			wantNoop: false,
		},
		{
			name:     "different name",
			dest:     destInfo{parentID: "p1", newName: "renamed.txt"},
			srcPID:   "p1",
			srcName:  "file.txt",
			wantNoop: false,
		},
		{
			name:     "self-reference via force",
			dest:     destInfo{parentID: "p1", newName: "file.txt", existingID: "item-1"},
			srcPID:   "p1",
			srcName:  "file.txt",
			wantNoop: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantNoop, isNoOpMove(tt.dest, tt.srcPID, tt.srcName))
		})
	}
}

// Validates: R-1.7.1
func TestMvJSONOutput(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, writeJSONDocument(&buf, mvJSONOutput{Source: "/docs/report.pdf", Destination: "/archive/report.pdf", ID: "item-456"}))
	assert.JSONEq(t, `{"source":"/docs/report.pdf","destination":"/archive/report.pdf","id":"item-456"}`, buf.String())
}

// `mv Report.txt report.txt`: OneDrive resolves the destination to the source
// itself, which is a rename in place, not a collision with an existing file.
//
// Validates: R-1.7.5
func TestResolveDest_DestinationIsTheSourceRenamesInPlace(t *testing.T) {
	t.Parallel()

	session := makeTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestResponsef(t, w, `{"id":"item-1","name":"Report.txt","parentReference":{"id":"parent-1","path":"/drive/root:/Docs"}}`)
	}))

	dest, err := resolveDest(t.Context(), session, "Docs/report.txt", "item-1", "Report.txt", false)
	require.NoError(t, err)
	assert.Equal(t, "parent-1", dest.parentID)
	assert.Equal(t, "report.txt", dest.newName)
	assert.Empty(t, dest.existingID)
	assert.False(t, dest.destIsDir)
	assert.False(t, isNoOpMove(dest, "parent-1", "Report.txt"), "the spelling changes, so the rename is sent")
	assert.True(t, dest.sameItem)
}

// `mv Docs docs` resolves to the source folder itself: a rename in place, not
// a move of the folder into itself.
//
// Validates: R-1.7.5
func TestResolveDest_FolderDestinationIsTheSourceRenamesInPlace(t *testing.T) {
	t.Parallel()

	session := makeTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeTestResponsef(t, w, `{"id":"dir-1","name":"Docs","parentReference":{"id":"root","path":"/drive/root:"},"folder":{}}`)
	}))

	dest, err := resolveDest(t.Context(), session, "docs", "dir-1", "Docs", false)
	require.NoError(t, err)
	assert.Equal(t, "root", dest.parentID)
	assert.Equal(t, "docs", dest.newName)
	assert.False(t, dest.destIsDir, "the folder is renamed, not moved into")
	assert.True(t, dest.sameItem)
	assert.True(t, isWithinRemotePath(moveTargetPath("docs", dest), "Docs"),
		"the self-move guard alone would refuse the rename; sameItem bypasses it")
}
