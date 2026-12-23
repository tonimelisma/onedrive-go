package graph

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/retry"
)

func newSingleItemServer(t *testing.T, body string) *httptest.Server {
	t.Helper()

	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, body)
	}))
}

// Validates: R-1.6
func TestGetItem_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/drives/000drive-abc-123/items/item-123", r.URL.Path)
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-123",
			"name": "test-file.txt",
			"size": 1024,
			"eTag": "etag-abc",
			"cTag": "ctag-def",
			"createdDateTime": "2024-01-15T10:30:00Z",
			"lastModifiedDateTime": "2024-06-20T14:45:00Z",
			"parentReference": {
				"id": "parent-456",
				"driveId": "DRIVE-ABC-123"
			},
			"file": {
				"mimeType": "text/plain",
				"hashes": {
					"quickXorHash": "aGFzaHZhbHVl",
					"sha1Hash": "da39a3ee5e6b4b0d3255bfef95601890afd80709",
					"sha256Hash": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
				}
			}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("drive-abc-123"), "item-123")
	require.NoError(t, err)

	assert.Equal(t, "item-123", item.ID)
	assert.Equal(t, "test-file.txt", item.Name)
	assert.Equal(t, driveid.New("drive-abc-123"), item.DriveID)
	assert.Equal(t, "parent-456", item.ParentID)
	assert.Equal(t, int64(1024), item.Size)
	assert.Equal(t, "etag-abc", item.ETag)
	assert.False(t, item.IsFolder)
	assert.False(t, item.IsDeleted)
	assert.False(t, item.IsPackage)
	assert.Equal(t, "text/plain", item.MimeType)
	assert.Equal(t, "aGFzaHZhbHVl", item.QuickXorHash)
	assert.Equal(t, "da39a3ee5e6b4b0d3255bfef95601890afd80709", item.SHA1Hash)
	assert.Equal(t, "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", item.SHA256Hash)
	assert.Equal(t, 2024, item.CreatedAt.Year())
	assert.Equal(t, 2024, item.ModifiedAt.Year())
}

func TestGetItem_Folder(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "folder-789",
			"name": "Documents",
			"size": 0,
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "root", "driveId": "drive-1"},
			"folder": {"childCount": 42}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("drive-1"), "folder-789")
	require.NoError(t, err)

	assert.True(t, item.IsFolder)
	assert.Empty(t, item.MimeType)
	assert.Empty(t, item.QuickXorHash)
}

func TestGetItem_NotFound(t *testing.T) {
	assertGraphCallError(t, http.StatusNotFound, "req-404", "itemNotFound", func(client *Client) error {
		_, err := client.GetItem(t.Context(), driveid.New("drive-1"), "nonexistent")
		return err
	}, ErrNotFound)
}

func TestGetItem_DriveIDNormalization(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// Graph API sometimes returns uppercase drive IDs
		writeTestResponse(t, w, `{
			"id": "item-1",
			"name": "test.txt",
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "parent-1", "driveId": "B!UPPERCASE-DRIVE-ID"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("b!uppercase-drive-id"), "item-1")
	require.NoError(t, err)

	assert.Equal(t, driveid.New("b!uppercase-drive-id"), item.DriveID)
	assert.Equal(t, driveid.New("b!uppercase-drive-id"), item.ParentDriveID)
}

// Validates: R-6.7.8
func TestGetItem_KeepsPercentSequencesInName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-encoded",
			"name": "Quarterly%20Report%20%231.pdf",
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "parent-1", "driveId": "drive-1"},
			"file": {"mimeType": "application/pdf"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("drive-1"), "item-encoded")
	require.NoError(t, err)

	assert.Equal(t, "Quarterly%20Report%20%231.pdf", item.Name)
}

// Validates: R-6.7.23
func TestGetItem_KeepsParentReferencePathVerbatim(t *testing.T) {
	srv := newSingleItemServer(t, `{
		"id": "item-with-parent-path",
		"name": "notes.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "docs-folder",
			"driveId": "d",
			"path": "/drives/d/root:/a%20b/Specs #1"
		}
	}`)
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "item-with-parent-path")
	require.NoError(t, err)

	// L-32: Graph does not percent-encode parentReference.path, so `a%20b`
	// is a folder literally named that.
	assert.Equal(t, "a%20b/Specs #1", item.ParentPath)
	assert.True(t, item.ParentPathKnown)
}

// Validates: R-6.7.23
func TestGetItem_IgnoresParentReferencePathWithoutRootMarker(t *testing.T) {
	srv := newSingleItemServer(t, `{
		"id": "bad-root-marker",
		"name": "notes.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "docs-folder",
			"driveId": "d",
			"path": "/drives/d/items/docs-folder"
		}
	}`)
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "bad-root-marker")
	require.NoError(t, err)

	assert.Empty(t, item.ParentPath)
	assert.False(t, item.ParentPathKnown)
}

// Validates: R-6.7.23
func TestGetItem_RootParentReferencePathNormalizesToEmptyParentPath(t *testing.T) {
	srv := newSingleItemServer(t, `{
		"id": "root-child",
		"name": "notes.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "root",
			"driveId": "d",
			"path": "/drives/d/root:"
		}
	}`)
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "root-child")
	require.NoError(t, err)

	assert.Empty(t, item.ParentPath)
	assert.True(t, item.ParentPathKnown)
}

// Validates: R-6.7.16
func TestGetItem_InvalidTimestamp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-ts",
			"name": "bad-time.txt",
			"createdDateTime": "not-a-date",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "p", "driveId": "d"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "item-ts")
	require.NoError(t, err)

	// Invalid timestamp should stay unknown instead of being fabricated.
	assert.True(t, item.CreatedAt.IsZero(), "invalid created timestamp should stay unknown")
	// Valid timestamp should parse correctly
	assert.Equal(t, 2024, item.ModifiedAt.Year())
}

// Validates: R-6.7.16
func TestGetItem_FutureTimestamp(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-future",
			"name": "future.txt",
			"createdDateTime": "2200-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "p", "driveId": "d"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "item-future")
	require.NoError(t, err)

	// Year 2200 exceeds maxValidYear — should stay unknown.
	assert.True(t, item.CreatedAt.IsZero(), "out-of-range created timestamp should stay unknown")
}

// Validates: R-6.7.16
func TestGetItem_ZeroYearTimestampsStayUnknown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-zero-year",
			"name": "zero-year.txt",
			"createdDateTime": "0001-01-01T00:00:00Z",
			"lastModifiedDateTime": "0001-01-01T00:00:00Z",
			"parentReference": {"id": "p", "driveId": "d"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "item-zero-year")
	require.NoError(t, err)

	assert.True(t, item.CreatedAt.IsZero(), "zero-year created timestamp should stay unknown")
	assert.True(t, item.ModifiedAt.IsZero(), "zero-year modified timestamp should stay unknown")
}

// Validates: R-6.7.16, R-6.7.26
func TestGetItem_DeletedItem_NullModifiedTimestampStaysUnknown(t *testing.T) {
	item := getTestItem(t, `{
		"id": "item-deleted-null-modified",
		"name": "gone.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": null,
		"parentReference": {"id": "p", "driveId": "d"},
		"deleted": {"state": "deleted"}
	}`)

	assertDeletedItemUnknownModifiedTimestamp(t, item, "null deleted modified timestamp should stay unknown")
}

// Validates: R-6.7.16
func TestGetItem_DeletedItem_MissingModifiedTimestampStaysUnknown(t *testing.T) {
	item := getTestItem(t, `{
		"id": "item-deleted-missing-modified",
		"name": "gone-too.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {"id": "p", "driveId": "d"},
		"deleted": {"state": "deleted"}
	}`)

	assertDeletedItemUnknownModifiedTimestamp(t, item, "missing deleted modified timestamp should stay unknown")
}

func TestGetItem_PackageAndDeleted(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-pkg",
			"name": "Notebook.one",
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "p", "driveId": "d"},
			"deleted": {"state": "deleted"},
			"package": {"type": "oneNote"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "item-pkg")
	require.NoError(t, err)

	assert.True(t, item.IsDeleted)
	assert.True(t, item.IsPackage)
}

func getTestItem(t *testing.T, body string) *Item {
	t.Helper()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, body)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "test-item")
	require.NoError(t, err)

	return item
}

func assertDeletedItemUnknownModifiedTimestamp(t *testing.T, item *Item, message string) {
	t.Helper()

	assert.Equal(t, 2024, item.CreatedAt.Year())
	assert.True(t, item.ModifiedAt.IsZero(), message)
}

func TestGetItem_NilParentReference(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// Root items may not have parentReference
		writeTestResponse(t, w, `{
			"id": "root-item",
			"name": "root",
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"folder": {"childCount": 10}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "root-item")
	require.NoError(t, err)

	assert.True(t, item.DriveID.IsZero())
	assert.Empty(t, item.ParentID)
	assert.True(t, item.IsFolder)
}

func TestGetItem_NilFileFacet(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "folder-1",
			"name": "Folder",
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "p", "driveId": "d"},
			"folder": {"childCount": 0}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "folder-1")
	require.NoError(t, err)

	assert.Empty(t, item.MimeType)
	assert.Empty(t, item.QuickXorHash)
	assert.Empty(t, item.SHA1Hash)
	assert.Empty(t, item.SHA256Hash)
}

// --- ListChildren tests ---

// Validates: R-1.1, R-1.1.2
func TestListChildren_SinglePage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Contains(t, r.URL.Path, "/drives/000000000000000d/items/parent/children")
		assert.Equal(t, "200", r.URL.Query().Get("$top"))
		assert.Equal(t, "Include-Feature=AddToOneDrive", r.Header.Get("Prefer"))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"value": [
				{"id":"a","name":"file-a.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"parent","driveId":"d"},"file":{"mimeType":"text/plain"}},
				{"id":"b","name":"file-b.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"parent","driveId":"d"},"file":{"mimeType":"text/plain"}},
				{"id":"c","name":"folder-c","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"parent","driveId":"d"},"folder":{"childCount":5}}
			]
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListChildren(t.Context(), driveid.New("d"), "parent")
	require.NoError(t, err)

	assert.Len(t, items, 3)
	assert.Equal(t, "file-a.txt", items[0].Name)
	assert.Equal(t, "file-b.txt", items[1].Name)
	assert.Equal(t, "folder-c", items[2].Name)
	assert.False(t, items[0].IsFolder)
	assert.True(t, items[2].IsFolder)
}

// Validates: R-1.1, R-1.1.3
func TestListChildren_MultiPage(t *testing.T) {
	var srv *httptest.Server

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		if strings.Contains(r.URL.Path, "/children") && !strings.Contains(r.URL.RawQuery, "page=2") {
			// First page — includes nextLink
			writeTestResponsef(t, w, `{
				"value": [
					{"id":"a","name":"item-a","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"p","driveId":"d"}}
				],
				"@odata.nextLink": "%s/drives/d/items/p/children?$top=200&page=2"
			}`, srv.URL)
		} else {
			// Second page — no nextLink
			writeTestResponse(t, w, `{
				"value": [
					{"id":"b","name":"item-b","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"p","driveId":"d"}}
				]
			}`)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListChildren(t.Context(), driveid.New("d"), "p")
	require.NoError(t, err)

	assert.Len(t, items, 2)
	assert.Equal(t, "item-a", items[0].Name)
	assert.Equal(t, "item-b", items[1].Name)
}

func TestListChildren_Empty(t *testing.T) {
	assertEmptyGraphSliceCall(t, func(client *Client) ([]Item, error) {
		return client.ListChildren(t.Context(), driveid.New("d"), "empty-folder")
	})
}

// Validates: R-6.7.8
func TestListChildren_KeepsNamesVerbatimAndKeepsPackages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"value": [
				{"id":"file-1","name":"doc%20one.pdf","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"p","driveId":"d"},"file":{"mimeType":"application/pdf"}},
				{"id":"folder-1","name":"Photos%20%26%20Videos","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"p","driveId":"d"},"folder":{"childCount":100}},
				{"id":"pkg-1","name":"Notebook%20One","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"p","driveId":"d"},"package":{"type":"oneNote"}}
			]
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListChildren(t.Context(), driveid.New("d"), "p")
	require.NoError(t, err)

	assert.Len(t, items, 3)
	assert.False(t, items[0].IsFolder)
	assert.Equal(t, "doc%20one.pdf", items[0].Name)
	assert.Equal(t, "application/pdf", items[0].MimeType)
	assert.True(t, items[1].IsFolder)
	assert.Equal(t, "Photos%20%26%20Videos", items[1].Name)
	assert.True(t, items[2].IsPackage)
	assert.Equal(t, "Notebook%20One", items[2].Name)
}

func TestListChildren_InvalidNextLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// nextLink points to a different host — should be rejected
		writeTestResponse(t, w, `{
			"value": [{"id":"a","name":"a","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z"}],
			"@odata.nextLink": "https://evil.example.com/next-page"
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.ListChildren(t.Context(), driveid.New("d"), "p")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "does not match base URL")
}

func TestListChildren_RootTransient404Retry(t *testing.T) {
	var attempts int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		assert.Contains(t, r.URL.Path, "/drives/000000000000000d/items/root/children")

		w.Header().Set("Content-Type", "application/json")
		if attempts == 1 {
			w.Header().Set("request-id", "req-root-404")
			w.WriteHeader(http.StatusNotFound)
			writeTestResponse(t, w, `{"error":{"code":"itemNotFound","message":"transient root miss"}}`)

			return
		}

		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"value": [
				{"id":"a","name":"file-a.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"root","driveId":"d"},"file":{"mimeType":"text/plain"}}
			]
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListChildren(t.Context(), driveid.New("d"), "root")
	require.NoError(t, err)

	require.Len(t, items, 1)
	assert.Equal(t, "file-a.txt", items[0].Name)
	assert.Equal(t, 2, attempts)
}

// Validates: R-6.7.12
func TestListChildren_RootTransient404RetryExhausted(t *testing.T) {
	var attempts int

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		assert.Contains(t, r.URL.Path, "/drives/000000000000000d/items/root/children")

		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("request-id", "req-root-404")
		w.WriteHeader(http.StatusNotFound)
		writeTestResponse(t, w, `{"error":{"code":"itemNotFound","message":"transient root miss"}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.ListChildren(t.Context(), driveid.New("d"), "root")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNotFound)
	assert.Equal(t, testRetryPolicy().MaxAttempts, attempts)
}

// Validates: R-6.7.12
func TestListChildren_NonRetryable404sDoNotRetry(t *testing.T) {
	tests := []struct {
		name        string
		itemID      string
		pathFrag    string
		requestID   string
		body        string
		description string
	}{
		{
			name:        "root without itemNotFound code",
			itemID:      "root",
			pathFrag:    "/drives/000000000000000d/items/root/children",
			requestID:   "req-root-404",
			body:        `{"error":{"code":"nameAlreadyExists","message":"not found"}}`,
			description: "404 without itemNotFound code must not retry",
		},
		{
			name:        "non-root path",
			itemID:      "parent",
			pathFrag:    "/drives/000000000000000d/items/parent/children",
			requestID:   "req-404",
			body:        `{"error":{"code":"itemNotFound","message":"transient root miss"}}`,
			description: "non-root children listings must not retry on 404",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var attempts int
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts++
				assert.Contains(t, r.URL.Path, tt.pathFrag)

				w.Header().Set("Content-Type", "application/json")
				w.Header().Set("request-id", tt.requestID)
				w.WriteHeader(http.StatusNotFound)
				writeTestResponse(t, w, tt.body)
			}))
			defer srv.Close()

			client := newTestClient(t, srv.URL)
			_, err := client.ListChildren(t.Context(), driveid.New("d"), tt.itemID)
			require.Error(t, err)
			require.ErrorIs(t, err, ErrNotFound)
			assert.Equal(t, 1, attempts, tt.description)
		})
	}
}

func TestIsExactRootChildrenCollectionPath(t *testing.T) {
	t.Parallel()

	assert.True(t, isExactRootChildrenCollectionPath("/drives/abc/items/root/children"))
	assert.True(t, isExactRootChildrenCollectionPath("/drives/abc/items/root/children?$top=200"))
	assert.True(t, isExactRootChildrenCollectionPath("/drives/abc/items/root/children?$skiptoken=opaque"))
	assert.False(t, isExactRootChildrenCollectionPath("/drives/abc/items/root:/folder:/children"))
	assert.False(t, isExactRootChildrenCollectionPath("/drives/abc/items/parent/children"))
	assert.False(t, isExactRootChildrenCollectionPath("/me/drive/root/children"))
}

// --- CreateFolder tests ---

// Validates: R-1.5
func TestCreateFolder_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/drives/000000000000000d/items/parent/children", r.URL.Path)

		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		var req map[string]interface{}
		if !assert.NoError(t, json.Unmarshal(body, &req)) {
			return
		}
		assert.Equal(t, "New Folder", req["name"])
		assert.NotNil(t, req["folder"])
		assert.Equal(t, "fail", req["@microsoft.graph.conflictBehavior"])

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		writeTestResponse(t, w, `{
			"id": "new-folder-id",
			"name": "New Folder",
			"createdDateTime": "2024-06-01T12:00:00Z",
			"lastModifiedDateTime": "2024-06-01T12:00:00Z",
			"parentReference": {"id": "parent", "driveId": "d"},
			"folder": {"childCount": 0}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.CreateFolder(t.Context(), driveid.New("d"), "parent", "New Folder")
	require.NoError(t, err)

	assert.Equal(t, "new-folder-id", item.ID)
	assert.Equal(t, "New Folder", item.Name)
	assert.True(t, item.IsFolder)
}

func TestCreateFolder_Conflict(t *testing.T) {
	assertGraphCallError(t, http.StatusConflict, "req-conflict", "nameAlreadyExists", func(client *Client) error {
		_, err := client.CreateFolder(t.Context(), driveid.New("d"), "parent", "Existing")
		return err
	}, ErrConflict)
}

// Validates: R-1.5.2
func TestCreateFolder_EmptySuccessBodyReadsBackCreatedFolder(t *testing.T) {
	var listCalls, nameReads atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodPost:
			assert.Equal(t, "/drives/000000000000000d/items/parent/children", r.URL.Path)
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, ":/"):
			// The path route lags behind the listing: the read of the name
			// finds nothing, and each attempt lists the parent.
			nameReads.Add(1)
			w.WriteHeader(http.StatusNotFound)
			writeTestResponse(t, w, `{"error":{"code":"itemNotFound","message":"not yet"}}`)

		case r.Method == http.MethodGet:
			assert.Equal(t, "/drives/000000000000000d/items/parent/children", r.URL.Path)
			assert.Equal(t, "$top=200", r.URL.RawQuery)

			call := listCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			if call == 1 {
				writeTestResponse(t, w, `{"value":[]}`)

				return
			}

			writeTestResponse(t, w, `{
				"value": [
					{
						"id": "new-folder-id",
						"name": "New Folder",
						"createdDateTime": "2024-06-01T12:00:00Z",
						"lastModifiedDateTime": "2024-06-01T12:00:00Z",
						"parentReference": {"id": "parent", "driveId": "d"},
						"folder": {"childCount": 0}
					}
				]
			}`)

		default:
			assert.Failf(t, "unexpected request", "method=%s path=%s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	client.policies.createFolderReadback = testRetryPolicy()

	item, err := client.CreateFolder(t.Context(), driveid.New("d"), "parent", "New Folder")
	require.NoError(t, err)
	require.NotNil(t, item)
	assert.Equal(t, int32(2), nameReads.Load())
	assert.Equal(t, int32(2), listCalls.Load())
	assert.Equal(t, "new-folder-id", item.ID)
	assert.Equal(t, "New Folder", item.Name)
	assert.True(t, item.IsFolder)
}

// An answer that names no folder is read back like an empty one: a folder
// without an ID was returned as created.
//
// Validates: R-6.7.33
func TestCreateFolder_AnAnswerWithoutAnIDIsReadBack(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
			writeTestResponse(t, w, `{"name":"New Folder","folder":{}}`)
			return
		}
		writeTestResponse(t, w, `{"id":"new-folder-id","name":"New Folder","parentReference":{"id":"parent","driveId":"d"},"folder":{}}`)
	}))
	defer srv.Close()
	client := newTestClient(t, srv.URL)
	client.policies.createFolderReadback = testRetryPolicy()

	item, err := client.CreateFolder(t.Context(), driveid.New("d"), "parent", "New Folder")

	require.NoError(t, err)
	assert.Equal(t, "new-folder-id", item.ID)
}

func TestCreateFolder_EmptySuccessBodyReadbackFailure(t *testing.T) {
	var listCalls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusOK)

		case r.Method == http.MethodGet && strings.Contains(r.URL.Path, ":/"):
			w.WriteHeader(http.StatusNotFound)
			writeTestResponse(t, w, `{"error":{"code":"itemNotFound","message":"not yet"}}`)

		case r.Method == http.MethodGet:
			listCalls.Add(1)
			w.WriteHeader(http.StatusOK)
			writeTestResponse(t, w, `{"value":[]}`)

		default:
			assert.Failf(t, "unexpected request", "method=%s path=%s", r.Method, r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	client.policies.createFolderReadback = testRetryPolicy()

	item, err := client.CreateFolder(t.Context(), driveid.New("d"), "parent", "Missing Folder")
	require.Error(t, err)
	assert.Nil(t, item)
	assert.Equal(t, int32(testRetryPolicy().MaxAttempts), listCalls.Load())
	assert.ErrorContains(t, err, "create folder empty success response")
}

// A folder create answered with an empty body reads the folder back by its
// name: one read and no listing when the read answers it, and the parent's
// listing, stopped at the page that holds the name, only when the read cannot
// settle the name. A file of the name is not the created folder.
//
// Validates: R-1.5.2, R-6.7.33
func TestCreateFolder_EmptySuccessBodyReadsTheFolderBackByItsName(t *testing.T) {
	t.Parallel()

	const createdOnPage = 2

	for _, tc := range []struct {
		label, name string
		readMisses  bool
		nameIsFile  bool
		wantFound   bool
		wantReads   int32
		wantPages   int32
	}{
		{label: "the read answers", name: "New Folder", wantFound: true, wantReads: 1},
		{
			label: "the read finds nothing yet", name: "New Folder", readMisses: true,
			wantFound: true, wantReads: 1, wantPages: createdOnPage,
		},
		{label: "a name the read cannot carry", name: "a:b", wantFound: true, wantPages: createdOnPage},
		{
			label: "a file of the name", name: "New Folder", nameIsFile: true,
			wantReads: int32(testRetryPolicy().MaxAttempts),
		},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()

			folder := &createdFileFolder{
				t: t, name: tc.name, nameIsFolder: !tc.nameIsFile, readMisses: tc.readMisses,
				createdOnPage: createdOnPage,
			}
			srv := httptest.NewServer(http.HandlerFunc(folder.serve))
			t.Cleanup(srv.Close)

			client := newNoRetryTestClient(t, srv.URL)
			client.policies.createFolderReadback = testRetryPolicy()

			item, err := client.CreateFolder(t.Context(), driveid.New("d"), "parent", tc.name)
			assert.Equal(t, tc.wantReads, folder.reads.Load())
			assert.Equal(t, tc.wantPages, folder.pages.Load(), "the listing stops at the page that holds the name")
			if !tc.wantFound {
				require.ErrorIs(t, err, ErrNotFound)
				assert.Nil(t, item)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, "created-id", item.ID)
			assert.True(t, item.IsFolder)
		})
	}
}

// --- MoveItem tests ---

func TestMoveItem_MoveAndRename(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPatch, r.Method)
		assert.Equal(t, "/drives/000000000000000d/items/item-1", r.URL.Path)

		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		var req map[string]interface{}
		if !assert.NoError(t, json.Unmarshal(body, &req)) {
			return
		}

		// Both parentReference and name should be present
		parentRef, ok := req["parentReference"].(map[string]interface{})
		if !assert.True(t, ok) {
			return
		}
		assert.Equal(t, "new-parent", parentRef["id"])
		assert.Equal(t, "renamed.txt", req["name"])

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-1",
			"name": "renamed.txt",
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-06-01T00:00:00Z",
			"parentReference": {"id": "new-parent", "driveId": "d"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.MoveItem(t.Context(), driveid.New("d"), "item-1", "new-parent", "renamed.txt", time.Time{})
	require.NoError(t, err)

	assert.Equal(t, "renamed.txt", item.Name)
	assert.Equal(t, "new-parent", item.ParentID)
}

// Validates: R-2.17.5, R-1.7.4
func TestMoveItem_RenameSendsTheModificationTimeToKeep(t *testing.T) {
	// L-09: a rename resets the item's modification time to now unless the
	// same PATCH carries fileSystemInfo.
	keep := time.Date(2005, 5, 5, 5, 5, 5, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		var req struct {
			Name           string `json:"name"`
			FileSystemInfo *struct {
				LastModifiedDateTime string `json:"lastModifiedDateTime"`
			} `json:"fileSystemInfo"`
		}
		if !assert.NoError(t, json.Unmarshal(body, &req)) {
			return
		}
		assert.Equal(t, "new-name.txt", req.Name)
		if assert.NotNil(t, req.FileSystemInfo, "the rename must carry the modification time") {
			assert.Equal(t, "2005-05-05T05:05:05Z", req.FileSystemInfo.LastModifiedDateTime)
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-1",
			"name": "new-name.txt",
			"fileSystemInfo": {"lastModifiedDateTime": "2005-05-05T05:05:05Z"},
			"parentReference": {"id": "old-parent", "driveId": "d"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.MoveItem(t.Context(), driveid.New("d"), "item-1", "", "new-name.txt", keep)
	require.NoError(t, err)
	assert.True(t, item.ModifiedAt.Equal(keep))
}

// Validates: R-2.17.5
func TestMoveItem_WithoutATimeSendsNoFileSystemInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		assert.NotContains(t, string(body), "fileSystemInfo")

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{"id": "item-1", "name": "n.txt", "parentReference": {"id": "p", "driveId": "d"}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.MoveItem(t.Context(), driveid.New("d"), "item-1", "", "n.txt", time.Time{})
	require.NoError(t, err)
}

func TestMoveItem_RenameOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		var req map[string]interface{}
		if !assert.NoError(t, json.Unmarshal(body, &req)) {
			return
		}

		// Only name, no parentReference
		assert.Equal(t, "new-name.txt", req["name"])
		assert.Nil(t, req["parentReference"])

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-1",
			"name": "new-name.txt",
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "old-parent", "driveId": "d"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.MoveItem(t.Context(), driveid.New("d"), "item-1", "", "new-name.txt", time.Time{})
	require.NoError(t, err)

	assert.Equal(t, "new-name.txt", item.Name)
}

// Validates: R-1.7
func TestMoveItem_MoveOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		var req map[string]interface{}
		if !assert.NoError(t, json.Unmarshal(body, &req)) {
			return
		}

		// Only parentReference, no name
		parentRef, ok := req["parentReference"].(map[string]interface{})
		if !assert.True(t, ok) {
			return
		}
		assert.Equal(t, "new-parent", parentRef["id"])
		assert.Empty(t, req["name"])

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-1",
			"name": "unchanged.txt",
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "new-parent", "driveId": "d"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.MoveItem(t.Context(), driveid.New("d"), "item-1", "new-parent", "", time.Time{})
	require.NoError(t, err)

	assert.Equal(t, "new-parent", item.ParentID)
	assert.Equal(t, "unchanged.txt", item.Name)
}

func TestMoveItem_BothEmpty(t *testing.T) {
	client := newTestClient(t, "http://localhost")
	_, err := client.MoveItem(t.Context(), driveid.New("d"), "item-1", "", "", time.Time{})
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrMoveNoChanges)
}

func TestMoveItem_NotFound(t *testing.T) {
	assertGraphCallError(t, http.StatusNotFound, "req-move-404", "itemNotFound", func(client *Client) error {
		_, err := client.MoveItem(t.Context(), driveid.New("d"), "nonexistent", "new-parent", "", time.Time{})
		return err
	}, ErrNotFound)
}

// Validates: R-2.8.10
func TestMoveItemIfMatch_SendsIfMatchHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPatch, r.Method)
		assert.Equal(t, "/drives/000000000000000d/items/item-1", r.URL.Path)
		assert.Equal(t, `"etag-current"`, r.Header.Get("If-Match"))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-1",
			"name": "renamed.txt",
			"eTag": "\"etag-next\"",
			"parentReference": {"id": "new-parent", "driveId": "d"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.MoveItemIfMatch(t.Context(), driveid.New("d"), "item-1", "new-parent", "renamed.txt", MoveOptions{IfMatch: `"etag-current"`})
	require.NoError(t, err)
	assert.Equal(t, "item-1", item.ID)
	assert.Equal(t, `"etag-next"`, item.ETag)
}

// Validates: R-2.8.10
func TestMoveItemIfMatch_PreconditionFailed(t *testing.T) {
	assertGraphCallError(t, http.StatusPreconditionFailed, "req-move-412", "preconditionFailed", func(client *Client) error {
		_, err := client.MoveItemIfMatch(t.Context(), driveid.New("d"), "item-1", "new-parent", "", MoveOptions{IfMatch: `"etag-current"`})
		return err
	}, ErrPreconditionFailed)
}

// --- DeleteItem tests ---

// Validates: R-1.4
func TestDeleteItem_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		assert.Equal(t, "/drives/000000000000000d/items/item-to-delete", r.URL.Path)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	err := client.DeleteItem(t.Context(), driveid.New("d"), "item-to-delete")
	require.NoError(t, err)
}

func TestDeleteItem_NotFound(t *testing.T) {
	assertGraphCallError(t, http.StatusNotFound, "req-del-404", "itemNotFound", func(client *Client) error {
		return client.DeleteItem(t.Context(), driveid.New("d"), "nonexistent")
	}, ErrNotFound)
}

// Validates: R-2.8.10
func TestDeleteItemIfMatch_SendsIfMatchHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodDelete, r.Method)
		assert.Equal(t, "/drives/000000000000000d/items/item-to-delete", r.URL.Path)
		assert.Equal(t, `"etag-current"`, r.Header.Get("If-Match"))
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	err := client.DeleteItemIfMatch(t.Context(), driveid.New("d"), "item-to-delete", `"etag-current"`)
	require.NoError(t, err)
}

// Validates: R-2.8.10
func TestDeleteItemIfMatch_PreconditionFailed(t *testing.T) {
	assertGraphCallError(t, http.StatusPreconditionFailed, "req-del-412", "preconditionFailed", func(client *Client) error {
		return client.DeleteItemIfMatch(t.Context(), driveid.New("d"), "item-to-delete", `"etag-current"`)
	}, ErrPreconditionFailed)
}

// --- toItem edge cases ---

// Validates: R-6.7.16
func TestToItem_EmptyTimestamp(t *testing.T) {
	dir := &driveItemResponse{
		ID:                   "item-empty-ts",
		Name:                 "empty.txt",
		CreatedDateTime:      "",
		LastModifiedDateTime: "",
		ParentReference:      &parentRef{ID: "p", DriveID: "d"},
	}

	item := dir.toItem(testNoopLogger())
	assert.True(t, item.CreatedAt.IsZero(), "missing created timestamp should stay unknown")
	assert.True(t, item.ModifiedAt.IsZero(), "missing modified timestamp should stay unknown")
}

// Validates: R-6.7.26
func TestToItem_DeletedItem_EmptyModifiedTimestampStaysUnknown(t *testing.T) {
	dir := &driveItemResponse{
		ID:                   "item-deleted-empty-modified",
		Name:                 "gone.txt",
		CreatedDateTime:      "2024-01-01T00:00:00Z",
		LastModifiedDateTime: "",
		ParentReference:      &parentRef{ID: "p", DriveID: "d"},
		Deleted:              ptrRawMsg(json.RawMessage(`{}`)),
	}

	item := dir.toItem(testNoopLogger())
	assert.Equal(t, 2024, item.CreatedAt.Year())
	assert.True(t, item.ModifiedAt.IsZero(), "deleted item with empty modified timestamp should stay unknown")
}

// Validates: R-2.4.16
func TestToItem_BundleAndMissingTypeFacet(t *testing.T) {
	t.Parallel()

	bundle := (&driveItemResponse{
		ID: "album", Name: "Holiday", ParentReference: &parentRef{ID: "p", DriveID: "d"},
		Bundle: ptrRawMsg(json.RawMessage(`{"album":{}}`)),
	}).toItem(testNoopLogger())
	assert.True(t, bundle.IsBundle)
	assert.False(t, bundle.TypeFacetMissing)

	sparse := (&driveItemResponse{
		ID: "sparse", Name: "Photos", ParentReference: &parentRef{ID: "p", DriveID: "d"},
	}).toItem(testNoopLogger())
	assert.True(t, sparse.TypeFacetMissing, "no facet says what the item is")
	assert.False(t, sparse.IsFolder)

	for name, resp := range map[string]*driveItemResponse{
		"file":     {ID: "f", File: &fileFacet{}},
		"folder":   {ID: "d", Folder: &folderFacet{}},
		"package":  {ID: "k", Package: ptrRawMsg(json.RawMessage(`{"type":"oneNote"}`))},
		"deleted":  {ID: "x", Deleted: ptrRawMsg(json.RawMessage(`{}`))},
		"shortcut": {ID: "s", RemoteItem: &remoteItemFacet{ID: "r"}},
	} {
		assert.False(t, resp.toItem(testNoopLogger()).TypeFacetMissing, name)
	}
}

func TestToItem_RootFacet(t *testing.T) {
	dir := &driveItemResponse{
		ID:                   "root-item",
		Name:                 "root",
		CreatedDateTime:      "2024-01-01T00:00:00Z",
		LastModifiedDateTime: "2024-01-01T00:00:00Z",
		ParentReference:      &parentRef{ID: "", DriveID: "d"},
		Folder:               &folderFacet{},
		Root:                 ptrRawMsg(json.RawMessage(`{}`)),
	}

	item := dir.toItem(testNoopLogger())
	assert.True(t, item.IsRoot, "root facet should set IsRoot")
	assert.True(t, item.IsFolder, "root is also a folder")
}

func TestToItem_NonRootFolder(t *testing.T) {
	dir := &driveItemResponse{
		ID:                   "folder-1",
		Name:                 "Documents",
		CreatedDateTime:      "2024-01-01T00:00:00Z",
		LastModifiedDateTime: "2024-01-01T00:00:00Z",
		ParentReference:      &parentRef{ID: "root-id", DriveID: "d"},
		Folder:               &folderFacet{},
		// Root is nil — not a root folder.
	}

	item := dir.toItem(testNoopLogger())
	assert.False(t, item.IsRoot, "non-root folder should not have IsRoot")
	assert.True(t, item.IsFolder)
}

func TestGetItem_RootItem(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "root-id",
			"name": "root",
			"size": 0,
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "", "driveId": "d"},
			"folder": {"childCount": 10},
			"root": {}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItem(t.Context(), driveid.New("d"), "root")
	require.NoError(t, err)

	assert.True(t, item.IsRoot, "root facet should be detected from API response")
	assert.True(t, item.IsFolder)
}

func TestToItem_FileWithNilHashes(t *testing.T) {
	dir := &driveItemResponse{
		ID:                   "item-no-hash",
		Name:                 "no-hash.txt",
		CreatedDateTime:      "2024-01-01T00:00:00Z",
		LastModifiedDateTime: "2024-01-01T00:00:00Z",
		ParentReference:      &parentRef{ID: "p", DriveID: "d"},
		File:                 &fileFacet{MimeType: "text/plain", Hashes: nil},
	}

	item := dir.toItem(testNoopLogger())
	assert.Equal(t, "text/plain", item.MimeType)
	assert.Empty(t, item.QuickXorHash)
}

func TestStripBaseURL(t *testing.T) {
	client := newTestClient(t, "https://graph.microsoft.com/v1.0")

	t.Run("valid URL", func(t *testing.T) {
		path, err := client.stripBaseURL("https://graph.microsoft.com/v1.0/drives/d/items/p/children?$top=200&$skiptoken=abc")
		require.NoError(t, err)
		assert.Equal(t, "/drives/d/items/p/children?$top=200&$skiptoken=abc", path)
	})

	t.Run("mismatched base", func(t *testing.T) {
		_, err := client.stripBaseURL("https://evil.example.com/path")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does not match base URL")
	})
}

// ptrRawMsg returns a pointer to a json.RawMessage, for test struct literals.
func ptrRawMsg(m json.RawMessage) *json.RawMessage {
	return &m
}

// testNoopLogger returns a logger that discards output, for unit tests that
// don't need log verification.
func testNoopLogger() *slog.Logger {
	return slog.Default()
}

// --- UpdateFileSystemInfo tests ---

func TestUpdateFileSystemInfo_Success(t *testing.T) {
	mtime := time.Date(2024, 8, 15, 14, 30, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPatch, r.Method)
		assert.Equal(t, "/drives/000000000000000d/items/item-fsi", r.URL.Path)

		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		bodyStr := string(body)
		assert.Contains(t, bodyStr, `"lastModifiedDateTime":"2024-08-15T14:30:00Z"`)
		assert.Contains(t, bodyStr, `"fileSystemInfo"`)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-fsi",
			"name": "patched.txt",
			"size": 100,
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-08-15T14:30:00Z",
			"parentReference": {"id": "parent", "driveId": "d"},
			"file": {"mimeType": "text/plain"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.UpdateFileSystemInfo(
		t.Context(), driveid.New("d"), "item-fsi", mtime,
	)
	require.NoError(t, err)

	assert.Equal(t, "item-fsi", item.ID)
	assert.Equal(t, "patched.txt", item.Name)
	assert.Equal(t, 2024, item.ModifiedAt.Year())
	assert.Equal(t, time.August, item.ModifiedAt.Month())
}

func TestUpdateFileSystemInfo_DecodeError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{not valid json`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.UpdateFileSystemInfo(
		t.Context(), driveid.New("d"), "item-decode",
		time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
	)
	require.Error(t, err)
	// An unparseable success body is read back by ID; here the read-back
	// gets the same body and fails, so the error names the read-back.
	assert.Contains(t, err.Error(), "reading back item after fileSystemInfo")
}

func TestUpdateFileSystemInfo_NotFound(t *testing.T) {
	assertGraphCallError(t, http.StatusNotFound, "req-fsi-404", "itemNotFound", func(client *Client) error {
		_, err := client.UpdateFileSystemInfo(
			t.Context(), driveid.New("d"), "nonexistent",
			time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC),
		)
		return err
	}, ErrNotFound)
}

// Validates: R-6.7.34
//
// A zero modification time is refused before anything happens: no request
// (OneDrive would replace the zero time with the current one), and no record
// claiming an update that never starts.
func TestUpdateFileSystemInfo_ZeroMtimeSendsNoRequest(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	var logs strings.Builder
	client := MustNewClient(srv.URL, http.DefaultClient, staticToken("test-token"),
		slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug})), "test-agent")

	item, err := client.UpdateFileSystemInfo(t.Context(), driveid.New("d"), "item-1", time.Time{})
	require.ErrorContains(t, err, "needs a modification time")
	assert.Nil(t, item)
	assert.Zero(t, requests.Load())
	assert.Empty(t, logs.String())
}

// --- GetItemByPath tests ---

func TestGetItemByPath_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/drives/000000000000000d/root:/Documents/file.txt:", r.URL.Path)
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "item-path-1",
			"name": "file.txt",
			"size": 2048,
			"eTag": "etag-path",
			"cTag": "ctag-path",
			"createdDateTime": "2024-03-15T09:00:00Z",
			"lastModifiedDateTime": "2024-06-20T15:30:00Z",
			"parentReference": {
				"id": "documents-folder-id",
				"driveId": "D",
				"path": "/drives/D/root:/Documents"
			},
			"file": {
				"mimeType": "text/plain",
				"hashes": {
					"quickXorHash": "cGF0aGhhc2g="
				}
			}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItemByPath(t.Context(), driveid.New("d"), "Documents/file.txt")
	require.NoError(t, err)

	assert.Equal(t, "item-path-1", item.ID)
	assert.Equal(t, "file.txt", item.Name)
	assert.Equal(t, int64(2048), item.Size)
	assert.Equal(t, "etag-path", item.ETag)
	assert.Equal(t, driveid.New("d"), item.DriveID) // normalized to lowercase
	assert.Equal(t, "documents-folder-id", item.ParentID)
	assert.False(t, item.IsFolder)
	assert.Equal(t, "text/plain", item.MimeType)
	assert.Equal(t, "cGF0aGhhc2g=", item.QuickXorHash)
	assert.Equal(t, 2024, item.CreatedAt.Year())
	assert.Equal(t, 2024, item.ModifiedAt.Year())
}

// Validates: R-6.7.22, R-6.7.23
func TestGetItemByPath_VerifiesAgainstVerbatimParentReferencePath(t *testing.T) {
	// A folder literally named `a%20b` (L-32: the path is not encoded). The
	// decode turned it into `a b` and rejected the correct item.
	srv := newSingleItemServer(t, `{
		"id": "item-path-verbatim",
		"name": "Quarterly Report #1.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "reports-folder",
			"driveId": "d",
			"path": "/drives/d/root:/a%20b/Shared Reports"
		}
	}`)
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItemByPath(
		t.Context(),
		driveid.New("d"),
		"a%20b/Shared Reports/Quarterly Report #1.txt",
	)
	require.NoError(t, err)

	assert.Equal(t, "a%20b/Shared Reports", item.ParentPath)
}

func TestItemExactRootRelativePath(t *testing.T) {
	tests := []struct {
		name     string
		item     *Item
		wantPath string
		wantOK   bool
	}{
		{
			name: "exact path with parent",
			item: &Item{
				Name:       "Quarterly Report #1.txt",
				ParentPath: "Team Docs/Shared Reports",
			},
			wantPath: "Team Docs/Shared Reports/Quarterly Report #1.txt",
			wantOK:   true,
		},
		{
			name: "missing parent path is not exact",
			item: &Item{
				Name: "notes.txt",
			},
			wantPath: "",
			wantOK:   false,
		},
		{
			name: "known root parent path is exact",
			item: &Item{
				Name:            "notes.txt",
				ParentPathKnown: true,
			},
			wantPath: "notes.txt",
			wantOK:   true,
		},
		{
			name:     "nil item is not exact",
			item:     nil,
			wantPath: "",
			wantOK:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			gotPath, gotOK := itemExactRootRelativePath(tt.item)
			assert.Equal(t, tt.wantPath, gotPath)
			assert.Equal(t, tt.wantOK, gotOK)
		})
	}
}

func TestItemBestEffortRootRelativePath(t *testing.T) {
	tests := []struct {
		name     string
		item     *Item
		wantPath string
	}{
		{
			name: "exact path with parent",
			item: &Item{
				Name:       "Quarterly Report #1.txt",
				ParentPath: "Team Docs/Shared Reports",
			},
			wantPath: "Team Docs/Shared Reports/Quarterly Report #1.txt",
		},
		{
			name: "leaf fallback",
			item: &Item{
				Name: "notes.txt",
			},
			wantPath: "notes.txt",
		},
		{
			name:     "nil item",
			item:     nil,
			wantPath: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.wantPath, itemBestEffortRootRelativePath(tt.item))
		})
	}
}

// Validates: R-6.7.8
func TestGetItemByPath_EncodesSegmentsAndKeepsNamesVerbatim(t *testing.T) {
	// Paths with special characters (#, spaces, %) are URL-encoded per
	// segment on the wire, and the name Graph returns is compared verbatim:
	// a literal "a%20b.txt" must not be checked against "a b.txt".
	tests := []struct {
		name       string
		path       string
		wantInURI  string
		returnName string
		parentPath string
	}{
		{
			name: "special characters", path: "folder/my file#2.txt",
			wantInURI: "/drives/000000000000000d/root:/folder/my%20file%232.txt:", returnName: "my file#2.txt",
			parentPath: "/drives/d/root:/folder",
		},
		{
			name: "percent sequences", path: "100%25 done/a%20b.txt",
			wantInURI: "/root:/100%2525%20done/a%2520b.txt:", returnName: "a%20b.txt",
			parentPath: "/drives/d/root:/100%25 done",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				// RequestURI preserves the raw percent-encoded path as sent.
				assert.Contains(t, r.RequestURI, tt.wantInURI)

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				writeTestResponsef(t, w, `{"id":"encoded-item","name":%q,
					"createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z",
					"parentReference":{"id":"folder-id","driveId":"d","path":%q}}`, tt.returnName, tt.parentPath)
			}))
			defer srv.Close()

			item, err := newTestClient(t, srv.URL).GetItemByPath(t.Context(), driveid.New("d"), tt.path)
			require.NoError(t, err)
			assert.Equal(t, "encoded-item", item.ID)
			assert.Equal(t, tt.returnName, item.Name)
		})
	}
}

func TestEncodePathSegments(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{"simple path", "folder/file.txt", "folder/file.txt"},
		{"spaces", "my folder/my file.txt", "my%20folder/my%20file.txt"},
		{"hash", "folder/file#2.txt", "folder/file%232.txt"},
		{"question mark", "folder/file?.txt", "folder/file%3F.txt"},
		{"percent", "folder/100%.txt", "folder/100%25.txt"},
		{"mixed", "my docs/report #1.pdf", "my%20docs/report%20%231.pdf"},
		{"single segment", "file.txt", "file.txt"},
		{"deep path", "a/b/c/d.txt", "a/b/c/d.txt"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.expected, encodePathSegments(tt.input))
		})
	}
}

func TestGetItemByPath_NotFound(t *testing.T) {
	assertGraphCallError(t, http.StatusNotFound, "req-path-404", "itemNotFound", func(client *Client) error {
		_, err := client.GetItemByPath(t.Context(), driveid.New("d"), "nonexistent/path.txt")
		return err
	}, ErrNotFound)
}

// Validates: R-6.7.22
func TestGetItemByPath_FuzzyParentMismatchReturnsNotFound(t *testing.T) {
	srv := newSingleItemServer(t, `{
		"id": "wrong-parent",
		"name": "file.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "folder",
			"driveId": "d",
			"path": "/drives/d/root:/Documents/v1.0.0"
		}
	}`)
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.GetItemByPath(t.Context(), driveid.New("d"), "Documents/v2.0.0/file.txt")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "Documents/v2.0.0/file.txt")
	assert.Contains(t, err.Error(), "Documents/v1.0.0/file.txt")
}

// Validates: R-6.7.22
func TestGetItemByPath_FallbackLeafMismatchReturnsNotFound(t *testing.T) {
	srv := newSingleItemServer(t, `{
		"id": "wrong-leaf",
		"name": "other.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "folder",
			"driveId": "d"
		}
	}`)
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.GetItemByPath(t.Context(), driveid.New("d"), "Documents/file.txt")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "resolved to \"other.txt\"")
}

// Validates: R-6.7.22
func TestGetItemByPath_PathValidationIsCaseInsensitive(t *testing.T) {
	srv := newSingleItemServer(t, `{
		"id": "case-insensitive",
		"name": "FILE.TXT",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "folder",
			"driveId": "d",
			"path": "/drives/d/root:/Documents"
		}
	}`)
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItemByPath(t.Context(), driveid.New("d"), "documents/file.txt")
	require.NoError(t, err)
	assert.Equal(t, "case-insensitive", item.ID)
}

// Validates: R-2.12.3
func TestGetItemByPath_PathValidationUsesNamespaceKey(t *testing.T) {
	// OneDrive resolves a path under its own name equivalence: full case
	// folding (straße/STRASSE) and NFD spellings, which it stores as
	// uploaded. strings.EqualFold rejected both as "resolved elsewhere".
	srv := newSingleItemServer(t, `{
		"id": "folded",
		"name": "cafe\u0301.txt",
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "folder",
			"driveId": "d",
			"path": "/drives/d/root:/stra\u00dfe"
		}
	}`)
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItemByPath(t.Context(), driveid.New("d"), "STRASSE/caf\u00e9.txt")
	require.NoError(t, err)
	assert.Equal(t, "folded", item.ID)
}

// Validates: R-2.12.3
func TestFindCreatedFolder_MatchesUnderNamespaceKey(t *testing.T) {
	children := []Item{
		{ID: "file", Name: "Stra\u00dfe", IsFolder: false},
		{ID: "folder", Name: "stra\u00dfe", IsFolder: true},
	}

	item, ok := findCreatedFolder(children, "STRASSE")
	require.True(t, ok)
	assert.Equal(t, "folder", item.ID)
}

// Two folders of names OneDrive treats as the created one and none spelled
// as asked are not found, wherever the folder spelled as asked is listed; a
// folder listed twice is one folder.
//
// Validates: R-2.12.3
func TestFindCreatedFolder_TwoFoldedFoldersAreNotFound(t *testing.T) {
	t.Parallel()

	upper := Item{ID: "upper", Name: "DOCS", IsFolder: true}
	title := Item{ID: "title", Name: "Docs", IsFolder: true}
	exact := Item{ID: "exact", Name: "docs", IsFolder: true}

	_, ok := findCreatedFolder([]Item{upper, title}, "docs")
	assert.False(t, ok, "two other spellings")

	item, ok := findCreatedFolder([]Item{upper, title, exact}, "docs")
	require.True(t, ok, "the exact spelling after two others")
	assert.Equal(t, "exact", item.ID)

	item, ok = findCreatedFolder([]Item{upper, upper}, "docs")
	require.True(t, ok, "one folder listed twice")
	assert.Equal(t, "upper", item.ID)
}

// Validates: R-2.12.3
func TestWithoutRepeats_KeepsEachIDOnce(t *testing.T) {
	t.Parallel()

	items := []Item{{ID: "a", Name: "1"}, {ID: "b"}, {ID: "a", Name: "2"}, {Name: "no id"}, {Name: "no id"}}
	kept := WithoutRepeats(items)
	assert.Equal(t, []Item{{ID: "a", Name: "1"}, {ID: "b"}, {Name: "no id"}, {Name: "no id"}}, kept)
	assert.Len(t, items, 5, "the input is not modified")
}

// --- ListChildrenByPathPages tests ---

// listChildrenByPath gathers every page ListChildrenByPathPages hands on.
func listChildrenByPath(ctx context.Context, c *Client, driveID driveid.ID, remotePath string) ([]Item, error) {
	return collectChildPages(func(visit ChildrenPageFunc) error {
		return c.ListChildrenByPathPages(ctx, driveID, remotePath, visit)
	})
}

// Validates: R-1.1
func TestListChildrenByPath_SinglePage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/drives/000000000000000d/root:/Documents:/children", r.URL.Path)
		assert.Equal(t, "200", r.URL.Query().Get("$top"))

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"value": [
				{"id":"a","name":"report.pdf","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"docs","driveId":"d","path":"/drives/d/root:/Documents"},"file":{"mimeType":"application/pdf"}},
				{"id":"b","name":"notes.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"docs","driveId":"d","path":"/drives/d/root:/Documents"},"file":{"mimeType":"text/plain"}},
				{"id":"c","name":"Images","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"docs","driveId":"d","path":"/drives/d/root:/Documents"},"folder":{"childCount":12}}
			]
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := listChildrenByPath(t.Context(), client, driveid.New("d"), "Documents")
	require.NoError(t, err)

	assert.Len(t, items, 3)
	assert.Equal(t, "report.pdf", items[0].Name)
	assert.Equal(t, "notes.txt", items[1].Name)
	assert.Equal(t, "Images", items[2].Name)
	assert.False(t, items[0].IsFolder)
	assert.False(t, items[1].IsFolder)
	assert.True(t, items[2].IsFolder)
}

// Validates: R-1.1.3
func TestListChildrenByPath_MultiPage(t *testing.T) {
	var srv *httptest.Server

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		if !strings.Contains(r.URL.RawQuery, "page=2") {
			// First page — includes nextLink
			writeTestResponsef(t, w, `{
				"value": [
					{"id":"a","name":"first.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"p","driveId":"d","path":"/drives/d/root:/Documents"}}
				],
				"@odata.nextLink": "%s/drives/d/root:/Documents:/children?$top=200&page=2"
			}`, srv.URL)
		} else {
			// Second page — no nextLink
			writeTestResponse(t, w, `{
				"value": [
					{"id":"b","name":"second.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"p","driveId":"d","path":"/drives/d/root:/Documents"}}
				]
			}`)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := listChildrenByPath(t.Context(), client, driveid.New("d"), "Documents")
	require.NoError(t, err)

	assert.Len(t, items, 2)
	assert.Equal(t, "first.txt", items[0].Name)
	assert.Equal(t, "second.txt", items[1].Name)
}

func TestListChildrenByPath_Empty(t *testing.T) {
	assertEmptyGraphSliceCall(t, func(client *Client) ([]Item, error) {
		return listChildrenByPath(t.Context(), client, driveid.New("d"), "EmptyFolder")
	})
}

// --- Path validation tests ---

func TestRemotePathValidation(t *testing.T) {
	tests := []struct {
		name string
		call func(*Client) error
	}{
		{
			name: "GetItemByPath rejects empty path",
			call: func(client *Client) error {
				_, err := client.GetItemByPath(t.Context(), driveid.New("d"), "")
				return err
			},
		},
		{
			name: "GetItemByPath rejects leading slash",
			call: func(client *Client) error {
				_, err := client.GetItemByPath(t.Context(), driveid.New("d"), "/foo/bar.txt")
				return err
			},
		},
		{
			name: "ListChildrenByPathPages rejects empty path",
			call: func(client *Client) error {
				_, err := listChildrenByPath(t.Context(), client, driveid.New("d"), "")
				return err
			},
		},
		{
			name: "ListChildrenByPathPages rejects leading slash",
			call: func(client *Client) error {
				_, err := listChildrenByPath(t.Context(), client, driveid.New("d"), "/Documents")
				return err
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assertInvalidRemotePath(t, tt.call)
		})
	}
}

// --- remoteItem + shared facet tests ---

type sharedOwnerFallbackCase struct {
	name         string
	response     *driveItemResponse
	wantName     string
	wantEmail    string
	wantRemoteID string
	wantDriveID  string
}

func sharedOwnerFallbackCases() []sharedOwnerFallbackCase {
	return []sharedOwnerFallbackCase{
		{
			name: "level 1: remoteItem.shared.sharedBy wins",
			response: withTopLevelSharedOwner(
				withRemoteCreatedBy(
					withRemoteOwner(
						withRemoteSharedBy(
							sharedFolderResponse("item-1", "source-item-id", "source-drive-id"),
							"Sharer", "sharer@example.com",
						),
						"Owner", "owner@example.com",
					),
					"Creator", "creator@example.com",
				),
				"TopLevel", "toplevel@example.com",
			),
			wantName:     "Sharer",
			wantEmail:    "sharer@example.com",
			wantRemoteID: "source-item-id",
			wantDriveID:  driveid.New("source-drive-id").String(),
		},
		{
			name: "level 2: remoteItem.shared.owner when no sharedBy",
			response: withTopLevelSharedOwner(
				withRemoteCreatedBy(
					withRemoteOwner(
						sharedFolderResponse("item-2", "src-id", "src-drive"),
						"Owner", "owner@example.com",
					),
					"Creator", "creator@example.com",
				),
				"TopLevel", "toplevel@example.com",
			),
			wantName:     "Owner",
			wantEmail:    "owner@example.com",
			wantRemoteID: "src-id",
			wantDriveID:  driveid.New("src-drive").String(),
		},
		{
			name: "level 3: remoteItem.createdBy when no shared facet",
			response: withTopLevelSharedOwner(
				withRemoteCreatedBy(
					sharedFolderResponse("item-3", "src-id", "src-drive"),
					"Creator", "creator@example.com",
				),
				"TopLevel", "toplevel@example.com",
			),
			wantName:     "Creator",
			wantEmail:    "creator@example.com",
			wantRemoteID: "src-id",
			wantDriveID:  driveid.New("src-drive").String(),
		},
		{
			name: "level 4: top-level shared.owner (no remoteItem identity)",
			response: withTopLevelSharedOwner(
				sharedFolderResponse("item-4", "source-item-id", "source-drive-id"),
				"John Doe", "john@example.com",
			),
			wantName:     "John Doe",
			wantEmail:    "john@example.com",
			wantRemoteID: "source-item-id",
			wantDriveID:  driveid.New("source-drive-id").String(),
		},
		{
			name: "createdBy displayName only (no email - search endpoint pattern)",
			response: withRemoteCreatedBy(
				sharedFolderResponse("item-5", "src-id", "src-drive"),
				"Creator Only", "",
			),
			wantName:     "Creator Only",
			wantRemoteID: "src-id",
			wantDriveID:  driveid.New("src-drive").String(),
		},
	}
}

func TestToItem_SharedOwner_FallbackChain(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	for _, tt := range sharedOwnerFallbackCases() {
		t.Run(tt.name, func(t *testing.T) {
			item := tt.response.toItem(logger)

			assert.Equal(t, tt.wantName, item.SharedOwnerName)
			assert.Equal(t, tt.wantEmail, item.SharedOwnerEmail)
			assert.Equal(t, tt.wantRemoteID, item.RemoteItemID)
			assert.Equal(t, tt.wantDriveID, item.RemoteDriveID)
			assert.True(t, item.RemoteIsFolder)
			assert.True(t, item.IsFolder)
		})
	}
}

func TestToItem_RemoteItemFolderOnNonFolderPlaceholder(t *testing.T) {
	raw := `{
		"id": "shortcut-placeholder",
		"name": "Shared Project",
		"size": 0,
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"parentReference": {
			"id": "parent",
			"driveId": "recipient-drive",
			"path": "/drives/recipient-drive/root:"
		},
		"remoteItem": {
			"id": "owner-folder",
			"parentReference": {
				"driveId": "owner-drive"
			},
			"folder": {
				"childCount": 7
			}
		}
	}`

	var dir driveItemResponse
	require.NoError(t, json.Unmarshal([]byte(raw), &dir))

	item := dir.toItem(slog.New(slog.DiscardHandler))

	assert.False(t, item.IsFolder)
	assert.True(t, item.RemoteIsFolder)
	assert.Equal(t, "owner-folder", item.RemoteItemID)
	assert.Equal(t, driveid.New("owner-drive").String(), item.RemoteDriveID)
}

func TestToItem_NilRemoteItem(t *testing.T) {
	// Regular items have no remoteItem — fields should be empty.
	raw := `{
		"id": "regular-item",
		"name": "file.txt",
		"size": 1024,
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"file": {"mimeType": "text/plain"}
	}`

	var dir driveItemResponse
	require.NoError(t, json.Unmarshal([]byte(raw), &dir))

	logger := slog.New(slog.DiscardHandler)
	item := dir.toItem(logger)

	assert.Empty(t, item.RemoteItemID)
	assert.Empty(t, item.RemoteDriveID)
	assert.Empty(t, item.SharedOwnerName)
	assert.Empty(t, item.SharedOwnerEmail)
}

func TestToItem_NilSharedOwner(t *testing.T) {
	// shared facet present but owner is nil (edge case).
	raw := `{
		"id": "item-partial-shared",
		"name": "Partial",
		"size": 0,
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"shared": {}
	}`

	var dir driveItemResponse
	require.NoError(t, json.Unmarshal([]byte(raw), &dir))

	logger := slog.New(slog.DiscardHandler)
	item := dir.toItem(logger)

	assert.Empty(t, item.SharedOwnerName)
	assert.Empty(t, item.SharedOwnerEmail)
}

func TestToItem_RemoteItem_NilParentReference(t *testing.T) {
	// remoteItem present but parentReference is nil.
	raw := `{
		"id": "item-remote-no-parent",
		"name": "Remote",
		"size": 0,
		"createdDateTime": "2024-01-01T00:00:00Z",
		"lastModifiedDateTime": "2024-01-01T00:00:00Z",
		"remoteItem": {
			"id": "remote-id"
		}
	}`

	var dir driveItemResponse
	require.NoError(t, json.Unmarshal([]byte(raw), &dir))

	logger := slog.New(slog.DiscardHandler)
	item := dir.toItem(logger)

	assert.Equal(t, "remote-id", item.RemoteItemID)
	assert.Empty(t, item.RemoteDriveID)
}

// --- CopyItem tests ---

// Validates: R-1.8
func TestCopyItem_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/drives/000000000000000d/items/item-to-copy/copy", r.URL.Path)

		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		var req copyItemRequest
		if !assert.NoError(t, json.Unmarshal(body, &req)) {
			return
		}
		assert.Equal(t, "dest-folder-id", req.ParentReference.ID)
		assert.Equal(t, "copy-of-file.txt", req.Name)

		w.Header().Set("Location", "https://operations.contoso.sharepoint.com/status/abc")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	result, err := client.CopyItem(t.Context(), driveid.New("d"), "item-to-copy", "dest-folder-id", "copy-of-file.txt")
	require.NoError(t, err)

	assert.Equal(t, "https://operations.contoso.sharepoint.com/status/abc", result.MonitorURL)
}

func TestCopyItem_NoName(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		var req copyItemRequest
		if !assert.NoError(t, json.Unmarshal(body, &req)) {
			return
		}
		assert.Empty(t, req.Name)
		assert.Equal(t, "dest-id", req.ParentReference.ID)

		w.Header().Set("Location", "https://operations.contoso.sharepoint.com/status/def")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	result, err := client.CopyItem(t.Context(), driveid.New("d"), "item-1", "dest-id", "")
	require.NoError(t, err)

	assert.Equal(t, "https://operations.contoso.sharepoint.com/status/def", result.MonitorURL)
}

func TestCopyItem_PersonalMonitorHost(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "https://my.microsoftpersonalcontent.com/personal/status/ghi")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	result, err := client.CopyItem(t.Context(), driveid.New("d"), "item-1", "dest-id", "name.txt")
	require.NoError(t, err)

	assert.Equal(t, "https://my.microsoftpersonalcontent.com/personal/status/ghi", result.MonitorURL)
}

func TestCopyItem_MissingLocationHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.CopyItem(t.Context(), driveid.New("d"), "item-1", "dest-id", "name.txt")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "missing Location header")
}

func TestCopyItem_NotFound(t *testing.T) {
	assertGraphCallError(t, http.StatusNotFound, "req-copy-404", "itemNotFound", func(client *Client) error {
		_, err := client.CopyItem(t.Context(), driveid.New("d"), "nonexistent", "dest-id", "name.txt")
		return err
	}, ErrNotFound)
}

func TestCopyItem_TransientDestinationVisibilityRetry(t *testing.T) {
	var attempts int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		current := atomic.AddInt32(&attempts, 1)
		if current < 3 {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("request-id", fmt.Sprintf("req-copy-retry-%d", current))
			w.WriteHeader(http.StatusNotFound)
			writeTestResponse(t, w, `{
				"error": {
					"code": "itemNotFound",
					"message": "Failed to verify the existence of destination location"
				}
			}`)
			return
		}

		w.Header().Set("Location", "https://operations.contoso.sharepoint.com/status/retried")
		w.WriteHeader(http.StatusAccepted)
	}))
	defer srv.Close()

	client := newNoRetryTestClient(t, srv.URL)
	client.policies.copyDestination = testRetryPolicy()

	result, err := client.CopyItem(t.Context(), driveid.New("d"), "item-to-copy", "dest-folder-id", "copy-of-file.txt")
	require.NoError(t, err)

	assert.Equal(t, int32(3), atomic.LoadInt32(&attempts))
	assert.Equal(t, "https://operations.contoso.sharepoint.com/status/retried", result.MonitorURL)
}

func TestPollCopyStatus_Completed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"status": "completed",
			"percentageComplete": 100.0,
			"resourceId": "new-item-id"
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	status, err := client.PollCopyStatus(t.Context(), srv.URL+"/monitor/abc")
	require.NoError(t, err)

	assert.Equal(t, "completed", status.Status)
	assert.InDelta(t, 100.0, status.PercentageComplete, 0.0)
	assert.Equal(t, "new-item-id", status.ResourceID)
}

func TestPollCopyStatus_InProgress(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"status": "inProgress",
			"percentageComplete": 45.5,
			"resourceId": ""
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	status, err := client.PollCopyStatus(t.Context(), srv.URL+"/monitor/def")
	require.NoError(t, err)

	assert.Equal(t, "inProgress", status.Status)
	assert.InDelta(t, 45.5, status.PercentageComplete, 0.0)
	assert.Empty(t, status.ResourceID)
}

func TestPollCopyStatus_Failed(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"status": "failed",
			"percentageComplete": 0,
			"resourceId": ""
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	status, err := client.PollCopyStatus(t.Context(), srv.URL+"/monitor/fail")
	require.NoError(t, err)

	assert.Equal(t, "failed", status.Status)
}

// Validates: R-6.6.26
//
// A failed monitor request is not decoded as a status document, which would
// give an empty Status and hide the HTTP failure from the caller.
func TestPollCopyStatus_NonSuccessStatusReturnsGraphError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		writeTestResponse(t, w, `{"error":{"code":"itemNotFound","message":"monitor expired"}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	status, err := client.PollCopyStatus(t.Context(), srv.URL+"/monitor/gone")
	require.Error(t, err)
	assert.Nil(t, status)
	require.ErrorIs(t, err, ErrNotFound)

	var graphErr *GraphError
	require.ErrorAs(t, err, &graphErr)
	assert.Equal(t, http.StatusNotFound, graphErr.StatusCode)
}

// Validates: R-6.8.17, R-6.8.18
//
// The monitor URL carries a credential, so a retry of the poll names it in
// the transport's log by its description only; and the poll carries the
// User-Agent like every other request. It used to bypass doPreAuth and did
// neither.
func TestPollCopyStatus_RetryLogNeverNamesTheMonitorURL(t *testing.T) {
	const credential = "monitor-credential-token"

	var polls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "test-agent", r.Header.Get("User-Agent"))
		if polls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{"status":"completed","percentageComplete":100,"resourceId":"copied-1"}`)
	}))
	defer srv.Close()

	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	httpClient := &http.Client{Transport: &retry.RetryTransport{
		Inner: http.DefaultTransport, Policy: testRetryPolicy(), Logger: logger, Sleep: noopSleep,
	}}
	client := MustNewClient(srv.URL, httpClient, staticToken("test-token"), logger, "test-agent")

	status, err := client.PollCopyStatus(t.Context(), srv.URL+"/monitor/"+credential)
	require.NoError(t, err)
	assert.Equal(t, "completed", status.Status)
	assert.Equal(t, "copied-1", status.ResourceID)
	assert.Equal(t, int32(2), polls.Load(), "the 503 was retried")
	assert.NotContains(t, logs.String(), credential)
}

// --- ListChildrenRecursive tests ---

func TestListChildrenRecursive_FlatFolder(t *testing.T) {
	// Folder with only files, no subfolders.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Contains(t, r.URL.Path, "/drives/000000000000000d/items/folder-root/children")

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"value": [
				{"id":"f1","name":"a.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"folder-root","driveId":"d"},"file":{"mimeType":"text/plain"},"size":100},
				{"id":"f2","name":"b.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"folder-root","driveId":"d"},"file":{"mimeType":"text/plain"},"size":200}
			]
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListChildrenRecursive(t.Context(), driveid.New("d"), "folder-root")
	require.NoError(t, err)

	assert.Len(t, items, 2)
	assert.Equal(t, "a.txt", items[0].Name)
	assert.Equal(t, "b.txt", items[1].Name)
}

// Validates: R-1.1
func TestListChildrenRecursive_NestedFolders(t *testing.T) {
	// Root has file + subfolder; subfolder has a file.
	// Server dispatches based on parent ID in the path.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		if strings.Contains(r.URL.Path, "/items/root-folder/children") {
			writeTestResponse(t, w, `{
				"value": [
					{"id":"f1","name":"file1.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"root-folder","driveId":"d"},"file":{"mimeType":"text/plain"}},
					{"id":"sub1","name":"subdir","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"root-folder","driveId":"d"},"folder":{"childCount":1}}
				]
			}`)
		} else if strings.Contains(r.URL.Path, "/items/sub1/children") {
			writeTestResponse(t, w, `{
				"value": [
					{"id":"f2","name":"nested.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"sub1","driveId":"d"},"file":{"mimeType":"text/plain"}}
				]
			}`)
		} else {
			assert.Failf(t, "unexpected request path", "path=%s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListChildrenRecursive(t.Context(), driveid.New("d"), "root-folder")
	require.NoError(t, err)

	// Should include the subfolder itself + all files (3 total).
	assert.Len(t, items, 3)

	// Verify we got all items (order may vary due to recursion).
	ids := make(map[string]bool)
	for _, item := range items {
		ids[item.ID] = true
	}

	assert.True(t, ids["f1"], "should contain file1")
	assert.True(t, ids["sub1"], "should contain subfolder")
	assert.True(t, ids["f2"], "should contain nested file")
}

func TestListChildrenRecursive_DeeplyNested(t *testing.T) {
	// root -> sub1 -> sub2 -> file.txt (3 levels deep)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		switch {
		case strings.Contains(r.URL.Path, "/items/root-folder/children"):
			writeTestResponse(t, w, `{
				"value": [
					{"id":"sub1","name":"level1","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"root-folder","driveId":"d"},"folder":{"childCount":1}}
				]
			}`)
		case strings.Contains(r.URL.Path, "/items/sub1/children"):
			writeTestResponse(t, w, `{
				"value": [
					{"id":"sub2","name":"level2","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"sub1","driveId":"d"},"folder":{"childCount":1}}
				]
			}`)
		case strings.Contains(r.URL.Path, "/items/sub2/children"):
			writeTestResponse(t, w, `{
				"value": [
					{"id":"f1","name":"deep.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"sub2","driveId":"d"},"file":{"mimeType":"text/plain"}}
				]
			}`)
		default:
			assert.Failf(t, "unexpected request path", "path=%s", r.URL.Path)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListChildrenRecursive(t.Context(), driveid.New("d"), "root-folder")
	require.NoError(t, err)

	// sub1, sub2, and deep.txt
	assert.Len(t, items, 3)
}

func TestListChildrenRecursive_EmptyFolder(t *testing.T) {
	assertEmptyGraphSliceCall(t, func(client *Client) ([]Item, error) {
		return client.ListChildrenRecursive(t.Context(), driveid.New("d"), "empty-folder")
	})
}

func TestListChildrenRecursive_WithPagination(t *testing.T) {
	// Root folder children are paginated across two pages.
	var srv *httptest.Server

	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)

		if strings.Contains(r.URL.Path, "/items/root-folder/children") && !strings.Contains(r.URL.RawQuery, "page=2") {
			writeTestResponsef(t, w, `{
				"value": [
					{"id":"f1","name":"file1.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"root-folder","driveId":"d"},"file":{"mimeType":"text/plain"}}
				],
				"@odata.nextLink": "%s/drives/d/items/root-folder/children?$top=200&page=2"
			}`, srv.URL)
		} else if strings.Contains(r.URL.RawQuery, "page=2") {
			writeTestResponse(t, w, `{
				"value": [
					{"id":"f2","name":"file2.txt","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"root-folder","driveId":"d"},"file":{"mimeType":"text/plain"}}
				]
			}`)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListChildrenRecursive(t.Context(), driveid.New("d"), "root-folder")
	require.NoError(t, err)

	assert.Len(t, items, 2)
	assert.Equal(t, "f1", items[0].ID)
	assert.Equal(t, "f2", items[1].ID)
}

func TestListChildrenRecursive_ErrorPropagation(t *testing.T) {
	// Root has a subfolder; listing the subfolder's children returns an error.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/items/root-folder/children") {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			writeTestResponse(t, w, `{
				"value": [
					{"id":"sub1","name":"subdir","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"root-folder","driveId":"d"},"folder":{"childCount":1}}
				]
			}`)
		} else {
			w.Header().Set("request-id", "req-err")
			w.WriteHeader(http.StatusInternalServerError)
			writeTestResponse(t, w, `{"error":{"code":"internalError","message":"something broke"}}`)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.ListChildrenRecursive(t.Context(), driveid.New("d"), "root-folder")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "500")
}

func TestListChildrenRecursive_MaxDepth(t *testing.T) {
	// Each folder contains one subfolder — will exceed depth 2.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		// Always return a single subfolder, creating infinite depth.
		writeTestResponse(t, w, `{
			"value": [
				{"id":"sub","name":"deep","createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z","parentReference":{"id":"p","driveId":"d"},"folder":{"childCount":1}}
			]
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	client.maxRecursionDepth = 2

	_, err := client.ListChildrenRecursive(t.Context(), driveid.New("d"), "root-folder")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "exceeded max depth")
	assert.Contains(t, err.Error(), "2")
}

// ---------------------------------------------------------------------------
// ListItemPermissions + EvaluateWriteAccess tests
// ---------------------------------------------------------------------------

func TestListItemPermissions_ReadOnly(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Contains(t, r.URL.Path, "/permissions")

		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{"value": [{"id": "perm-1", "roles": ["read"]}]}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	perms, err := client.ListItemPermissions(t.Context(), driveid.New("drive-1"), "item-1")
	require.NoError(t, err)
	require.Len(t, perms, 1)
	assert.Equal(t, []string{"read"}, perms[0].Roles)
	assert.Equal(t, PermissionWriteAccessReadOnly, EvaluateWriteAccess(perms, ""))
}

func TestListItemPermissions_Writable(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{"value": [{"id": "perm-1", "roles": ["read", "write"], "link": {"type": "edit"}}]}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	perms, err := client.ListItemPermissions(t.Context(), driveid.New("drive-1"), "item-1")
	require.NoError(t, err)
	require.Len(t, perms, 1)
	assert.Equal(t, PermissionWriteAccessWritable, EvaluateWriteAccess(perms, ""))
}

func TestListItemPermissions_Error(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		writeTestResponse(t, w, `{"error":{"code":"itemNotFound","message":"not found"}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.ListItemPermissions(t.Context(), driveid.New("drive-1"), "item-1")
	require.Error(t, err)
}

// Without the caller's address, only rows whose grantees carry no address
// and sharing-link rows count as the caller's; an owner row alone proves
// nothing.
func TestEvaluateWriteAccess_WithoutAccountEmail(t *testing.T) {
	tests := []struct {
		name  string
		perms []Permission
		want  PermissionWriteAccess
	}{
		{"empty", nil, PermissionWriteAccessInconclusive},
		{"read only", []Permission{{Roles: []string{"read"}}}, PermissionWriteAccessReadOnly},
		{"write", []Permission{{Roles: []string{"write"}}}, PermissionWriteAccessWritable},
		{"owner", []Permission{{Roles: []string{"owner"}}}, PermissionWriteAccessInconclusive},
		{"mixed read and write", []Permission{{Roles: []string{"read"}}, {Roles: []string{"write"}}}, PermissionWriteAccessWritable},
		{"member only", []Permission{{Roles: []string{"member"}}}, PermissionWriteAccessInconclusive},
		{"owner in mixed", []Permission{{Roles: []string{"read", "owner"}}}, PermissionWriteAccessInconclusive},
		{"view link", []Permission{{Roles: []string{"read"}, Link: &permissionLink{Type: "view"}}}, PermissionWriteAccessReadOnly},
		{"edit link", []Permission{{Roles: []string{"read"}, Link: &permissionLink{Type: "edit"}}}, PermissionWriteAccessWritable},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, EvaluateWriteAccess(tt.perms, ""))
		})
	}
}

func TestEvaluateWriteAccess_IgnoresOwnerPermissionForDifferentUser(t *testing.T) {
	var resp listPermissionsResponse
	require.NoError(t, json.Unmarshal([]byte(`{
		"value": [
			{
				"id": "view-link",
				"roles": ["read"],
				"link": {"scope": "anonymous", "type": "view", "webUrl": "https://1drv.ms/f/example"}
			},
			{
				"id": "owner-membership",
				"roles": ["owner"],
				"grantedToV2": {
					"siteUser": {
						"displayName": "Owner User",
						"email": "owner@example.com",
						"id": "4"
					}
				},
				"link": {"webUrl": "https://1drv.ms/f/example-owner"}
			}
		]
	}`), &resp))

	assert.Equal(t, PermissionWriteAccessReadOnly, EvaluateWriteAccess(resp.Value, "recipient@example.com"))
	assert.Equal(t, PermissionWriteAccessInconclusive, EvaluateWriteAccess(resp.Value, ""))
}

func TestEvaluateWriteAccess_IgnoresWriteGrantForDifferentUser(t *testing.T) {
	perms := []Permission{
		{
			Roles: []string{"read"},
			GrantedToV2: &permissionIdentitySet{
				User: &sharedUserFacet{Email: "recipient@example.com"},
			},
		},
		{
			Roles: []string{"write"},
			GrantedToV2: &permissionIdentitySet{
				User: &sharedUserFacet{Email: "other@example.com"},
			},
		},
	}

	assert.Equal(t, PermissionWriteAccessReadOnly, EvaluateWriteAccess(perms, "recipient@example.com"))
	assert.Equal(t, PermissionWriteAccessInconclusive, EvaluateWriteAccess(perms, ""))
}

func TestEvaluateWriteAccess_MatchingGrantedToWriteIsWritable(t *testing.T) {
	perms := []Permission{
		{
			Roles: []string{"write"},
			GrantedToV2: &permissionIdentitySet{
				SiteUser: &sharedUserFacet{Email: "recipient@example.com"},
			},
		},
	}

	assert.Equal(t, PermissionWriteAccessWritable, EvaluateWriteAccess(perms, "recipient@example.com"))
}

// --- ListRecycleBinItems tests ---

func TestListRecycleBinItems_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Contains(t, r.URL.Path, "/drives/000000000000000d/special/recyclebin/children")
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{
			"value": [
				{
					"id": "deleted-1",
					"name": "old-file.txt",
					"size": 1024,
					"createdDateTime": "2024-01-01T00:00:00Z",
					"lastModifiedDateTime": "2024-01-01T00:00:00Z",
					"deleted": {},
					"file": {"mimeType": "text/plain"}
				},
				{
					"id": "deleted-2",
					"name": "old-folder",
					"createdDateTime": "2024-01-01T00:00:00Z",
					"lastModifiedDateTime": "2024-01-01T00:00:00Z",
					"deleted": {},
					"folder": {"childCount": 3}
				}
			]
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	items, err := client.ListRecycleBinItems(t.Context(), driveid.New("d"))
	require.NoError(t, err)
	require.Len(t, items, 2)
	assert.Equal(t, "deleted-1", items[0].ID)
	assert.Equal(t, "old-file.txt", items[0].Name)
	assert.True(t, items[0].IsDeleted)
	assert.Equal(t, "deleted-2", items[1].ID)
	assert.True(t, items[1].IsFolder)
	assert.True(t, items[1].IsDeleted)
}

func TestListRecycleBinItems_Empty(t *testing.T) {
	assertEmptyGraphSliceCall(t, func(client *Client) ([]Item, error) {
		return client.ListRecycleBinItems(t.Context(), driveid.New("d"))
	})
}

func TestListRecycleBinItems_NotFound(t *testing.T) {
	assertGraphCallError(t, http.StatusNotFound, "req-rb-404", "itemNotFound", func(client *Client) error {
		_, err := client.ListRecycleBinItems(t.Context(), driveid.New("d"))
		return err
	}, ErrNotFound)
}

// --- RestoreItem tests ---

func TestRestoreItem_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method)
		assert.Equal(t, "/drives/000000000000000d/items/deleted-1/restore", r.URL.Path)
		// The request has always gone out body-less and declared JSON.
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Zero(t, r.ContentLength)
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{
			"id": "restored-1",
			"name": "old-file.txt",
			"size": 1024,
			"createdDateTime": "2024-01-01T00:00:00Z",
			"lastModifiedDateTime": "2024-01-01T00:00:00Z",
			"parentReference": {"id": "root-id", "driveId": "d"},
			"file": {"mimeType": "text/plain"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.RestoreItem(t.Context(), driveid.New("d"), "deleted-1")
	require.NoError(t, err)
	require.NotNil(t, item)
	assert.Equal(t, "restored-1", item.ID)
	assert.Equal(t, "old-file.txt", item.Name)
}

func TestRestoreItem_NotFound(t *testing.T) {
	assertGraphCallError(t, http.StatusNotFound, "req-restore-404", "itemNotFound", func(client *Client) error {
		_, err := client.RestoreItem(t.Context(), driveid.New("d"), "nonexistent")
		return err
	}, ErrNotFound)
}

func TestRestoreItem_Conflict(t *testing.T) {
	assertGraphCallError(t, http.StatusConflict, "req-restore-409", "nameAlreadyExists", func(client *Client) error {
		_, err := client.RestoreItem(t.Context(), driveid.New("d"), "conflict-item")
		return err
	}, ErrConflict)
}

// Regression: Graph rejects a path-addressed URL over its maxUrlLength (a
// 346-character path on a Personal drive), far below OneDrive's 400-character
// path limit, so a deep folder could be created and then never resolved: its
// children failed to sync with "graph: bad request" forever.
//
// Validates: R-2.11.7
func TestGetItemByPath_LongPathResolvesInChunks(t *testing.T) {
	segment := strings.Repeat("x", 45)
	segments := make([]string, 8)
	for i := range segments {
		segments[i] = segment
	}
	longPath := strings.Join(segments, "/")
	require.Greater(t, len(longPath), maxPathAddressedLength)

	var routes []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		routes = append(routes, r.URL.EscapedPath())
		assert.LessOrEqual(t, len(r.URL.EscapedPath()), maxPathAddressedLength+80, "no request carries the whole path")
		w.Header().Set("Content-Type", "application/json")
		id := fmt.Sprintf("item-%d", len(routes))
		parentPath := "/drive/root:/" + strings.Join(segments[:len(segments)-1], "/")
		writeTestResponse(t, w, `{"id":"`+id+`","name":"`+segment+`","folder":{"childCount":0},
			"createdDateTime":"2024-01-01T00:00:00Z","lastModifiedDateTime":"2024-01-01T00:00:00Z",
			"parentReference":{"id":"p","driveId":"d","path":"`+parentPath+`"}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.GetItemByPath(t.Context(), driveid.New("d"), longPath)
	require.NoError(t, err)

	require.Len(t, routes, 2)
	assert.True(t, strings.HasPrefix(routes[0], "/drives/000000000000000d/root:/"), routes[0])
	assert.True(t, strings.HasPrefix(routes[1], "/drives/000000000000000d/items/item-1:/"), routes[1])
	assert.Equal(t, "item-2", item.ID)
}

// A path too long for one request is listed by ID only once GetItemByPath has
// held the folder its chunks resolve to at that path: an answer from another
// path lists nothing and is not found, as for any read by path.
//
// Validates: R-2.11.7, R-6.7.22
func TestListChildrenByPath_LongPathListsNoFolderAnsweredFromAnotherPath(t *testing.T) {
	t.Parallel()

	segment := strings.Repeat("x", 45)
	segments := make([]string, 8)
	for i := range segments {
		segments[i] = segment
	}
	longPath := strings.Join(segments, "/")
	require.Greater(t, len(longPath), maxPathAddressedLength)

	var listings atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/children") {
			listings.Add(1)
			writeTestResponse(t, w, `{"value":[]}`)
			return
		}
		elsewhere := "/drive/root:/elsewhere/" + strings.Join(segments[:len(segments)-1], "/")
		writeTestResponse(t, w, `{"id":"folder","name":"`+segment+`","folder":{"childCount":0},
			"parentReference":{"id":"p","driveId":"d","path":"`+elsewhere+`"}}`)
	}))
	t.Cleanup(srv.Close)

	err := newTestClient(t, srv.URL).ListChildrenByPathPages(t.Context(), driveid.New("d"), longPath, func([]Item) bool { return true })
	require.ErrorIs(t, err, ErrNotFound)
	assert.Zero(t, listings.Load(), "the folder answered from another path is not listed")
}

func TestPathAddressChunks(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"a/b/c"}, pathAddressChunks("a/b/c", 240))
	assert.Equal(t, []string{"aa/bb", "cc"}, pathAddressChunks("aa/bb/cc", 5))
	assert.Equal(t, []string{"toolong", "a"}, pathAddressChunks("toolong/a", 3), "a single long segment stands alone")
	assert.Equal(t, []string{"caf%C3%A9"}, pathAddressChunks("café", 240), "chunks are measured encoded")
}

// Validates: R-2.10.64
func TestUpdateFileSystemInfo_Pre1900NotFoundIsRangeError(t *testing.T) {
	// relabelTimestampRangeError stays as a defense for a pre-1900 time that
	// reaches the wire; the client itself never sends one any more.
	err := relabelTimestampRangeError(&GraphError{StatusCode: http.StatusNotFound, RequestID: "req-fsi-1899", Err: ErrNotFound},
		time.Date(1899, 12, 31, 23, 59, 59, 0, time.UTC))
	require.ErrorIs(t, err, ErrTimestampOutOfRange)
	require.NotErrorIs(t, err, ErrNotFound, "a live item must never read as gone")
	var graphErr *GraphError
	require.ErrorAs(t, err, &graphErr)
	assert.Equal(t, http.StatusNotFound, graphErr.StatusCode, "the wire status is kept for diagnosis")
	assert.Equal(t, "req-fsi-1899", graphErr.RequestID)

	// From 1900 on, a 404 is an ordinary not-found.
	srv := newGraphErrorServer(t, http.StatusNotFound, "req-fsi-404", "itemNotFound", nil)
	t.Cleanup(srv.Close)
	_, err = newTestClient(t, srv.URL).UpdateFileSystemInfo(t.Context(), driveid.New("d"), "gone-item", EarliestFileSystemTime())
	require.ErrorIs(t, err, ErrNotFound)
}

// Validates: R-6.7.34
func TestFileSystemInfo_ClampsPre1900AndNeverSendsZero(t *testing.T) {
	var bodies []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		bodies = append(bodies, string(body))
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{"id":"item-1","name":"a","uploadUrl":"https://uploads.contoso.sharepoint.com/x","expirationDateTime":"2030-01-01T00:00:00Z","file":{}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.UpdateFileSystemInfo(t.Context(), driveid.New("d"), "item-1", time.Date(1601, 1, 1, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	_, err = client.CreateUploadSessionForItem(t.Context(), driveid.New("d"), "item-1", "", 10, time.Date(1850, 6, 1, 0, 0, 0, 0, time.UTC))
	require.NoError(t, err)
	_, err = client.CreateUploadSessionForItem(t.Context(), driveid.New("d"), "item-1", "", 10, time.Time{})
	require.NoError(t, err)
	_, err = client.UpdateFileSystemInfo(t.Context(), driveid.New("d"), "item-1", time.Time{})
	require.Error(t, err)

	// Live probe L-26: before 1900 OneDrive answers a misleading 404, and
	// 0001-01-01 is silently replaced by the current time.
	require.Len(t, bodies, 3)
	assert.Contains(t, bodies[0], `"lastModifiedDateTime":"1900-01-01T00:00:00Z"`)
	assert.Contains(t, bodies[1], `"lastModifiedDateTime":"1900-01-01T00:00:00Z"`)
	assert.NotContains(t, bodies[2], "fileSystemInfo", "the zero time is never sent")
}

// Validates: R-6.7.34
func TestToItem_PrefersFileSystemInfoModifiedTime(t *testing.T) {
	var dir driveItemResponse
	require.NoError(t, json.Unmarshal([]byte(`{"id":"i","name":"a.txt",
		"lastModifiedDateTime":"2026-10-25T12:00:00Z",
		"fileSystemInfo":{"lastModifiedDateTime":"2019-03-04T05:06:07Z"},"file":{}}`), &dir))

	// The top level is the server's time, which a rename bumps.
	item := dir.toItem(slog.Default())
	assert.Equal(t, time.Date(2019, 3, 4, 5, 6, 7, 0, time.UTC), item.ModifiedAt.UTC())

	var bare driveItemResponse
	require.NoError(t, json.Unmarshal([]byte(`{"id":"i","lastModifiedDateTime":"2026-10-25T12:00:00Z","file":{}}`), &bare))
	assert.Equal(t, time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC), bare.toItem(slog.Default()).ModifiedAt.UTC())
}

// Validates: R-6.7.32
//
// The permissions listing used to decode one page and stop. A write grant on
// a later page then went unseen, and the caller read the item as read-only.
func TestListItemPermissions_FollowsNextLinkAcrossPages(t *testing.T) {
	const secondPagePath = "/drives/drive-1/items/item-1/permissions-page-2"

	var requestedPaths []string

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestedPaths = append(requestedPaths, r.URL.Path)
		w.Header().Set("Content-Type", "application/json")

		if r.URL.Path == secondPagePath {
			writeTestResponse(t, w, `{"value": [{"id": "perm-2", "roles": ["write"]}]}`)
			return
		}

		writeTestResponsef(t, w, `{"value": [{"id": "perm-1", "roles": ["read"]}], "@odata.nextLink": %q}`,
			srv.URL+secondPagePath)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	perms, err := client.ListItemPermissions(t.Context(), driveid.New("drive-1"), "item-1")
	require.NoError(t, err)

	require.Len(t, perms, 2)
	assert.Equal(t, []string{"read"}, perms[0].Roles)
	assert.Equal(t, []string{"write"}, perms[1].Roles)
	assert.Equal(t, PermissionWriteAccessWritable, EvaluateWriteAccess(perms, ""),
		"the write grant on the second page must be seen")
	firstPagePath := "/drives/" + driveid.New("drive-1").String() + "/items/item-1/permissions"
	assert.Equal(t, []string{firstPagePath, secondPagePath}, requestedPaths,
		"the absolute nextLink must be followed at its own path, not appended to the base URL")
}

// Validates: R-6.7.32
func TestListItemPermissions_NextLinkOutsideBaseURLIsRefused(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{"value": [{"id": "perm-1", "roles": ["read"]}],
			"@odata.nextLink": "https://evil.example.com/drives/drive-1/items/item-1/permissions?page=2"}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	_, err := client.ListItemPermissions(t.Context(), driveid.New("drive-1"), "item-1")
	require.Error(t, err, "a continuation off the Graph base URL must not be followed")
	assert.Contains(t, err.Error(), "does not match base URL")
	assert.Equal(t, int32(1), requests.Load())
}

// A timestamp from 1900 on is what OneDrive stores and what the client itself
// sends for old files, so it must read back as a date, not as unknown.
//
// Validates: R-2.10.64
func TestParseTimestamp_AcceptsDatesFrom1900(t *testing.T) {
	t.Parallel()

	logger := slog.New(slog.DiscardHandler)
	const field = "fileSystemInfo.lastModifiedDateTime"

	got := parseTimestamp("1901-12-13T20:45:52Z", field, "item", logger)
	assert.Equal(t, time.Date(1901, time.December, 13, 20, 45, 52, 0, time.UTC), got)

	assert.True(t, parseTimestamp("1899-12-31T23:59:59Z", field, "item", logger).IsZero(),
		"before 1900 is outside what OneDrive stores")
	assert.True(t, parseTimestamp("2101-01-01T00:00:00Z", field, "item", logger).IsZero())
}
