package graph

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// TestPreAuthURL_NoAuthorizationHeader validates that pre-authenticated URLs
// (download, upload chunk) never receive an Authorization header.
func TestPreAuthURL_NoAuthorizationHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		assert.Empty(t, auth, "pre-auth URL must not have Authorization header")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, "content")
	}))
	defer srv.Close()

	client := newTestClient(t, "http://unused")

	resp, err := client.doPreAuth(t.Context(), "test", func() (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/download", http.NoBody)
		if reqErr != nil {
			return nil, fmt.Errorf("build pre-auth request: %w", reqErr)
		}
		req.Header.Set("User-Agent", client.userAgent)
		return req, nil
	})
	require.NoError(t, err)
	defer resp.Body.Close()
}

// TestHandleChunkResponse_Unexpected2xx validates that a fragment answered
// with a 2xx that is neither 202 nor a completion (here 204 No Content) fails.
func TestHandleChunkResponse_Unexpected2xx(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	fragment := []byte("fragment")
	item, complete, err := client.uploadChunk(t.Context(), &UploadSession{UploadURL: UploadURL(srv.URL + "/upload")},
		bytes.NewReader(fragment), 0, int64(len(fragment)), int64(len(fragment)), nil)
	require.Error(t, err)
	assert.False(t, complete)
	assert.Nil(t, item)
	assert.Contains(t, err.Error(), "unexpected status 204")
}

// TestDelta_HTTP410_TokenExpired validates that an HTTP 410 Gone response
// on delta is classified as ErrGone for token re-enumeration.
func TestDelta_HTTP410_TokenExpired(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("request-id", "gone-req")
		w.WriteHeader(http.StatusGone)
		writeTestResponse(t, w, `{"error":{"code":"resyncRequired"}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	_, err := client.Delta(t.Context(), driveid.New("drive1"), "")
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrGone)
}

// TestUpload_SessionCanceledOnChunkError validates that when an upload chunk
// fails, the session is canceled via DELETE to the pre-auth URL with
// background context (original context may already be canceled).
func TestUpload_SessionCanceledOnChunkError(t *testing.T) {
	var sessionCanceled atomic.Int32
	var srvURL atomic.Value

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && strings.Contains(r.URL.Path, "createUploadSession"):
			// Create session succeeds — use the stored server URL.
			url, ok := srvURL.Load().(string)
			if !assert.True(t, ok) {
				return
			}
			assert.NoError(t, json.NewEncoder(w).Encode(uploadSessionResponse{
				UploadURL:          url + "/upload-session",
				ExpirationDateTime: time.Now().Add(time.Hour).Format(time.RFC3339),
			}))

		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "upload-session"):
			// Chunk upload fails with non-retryable error.
			w.Header().Set("request-id", "chunk-fail")
			w.WriteHeader(http.StatusForbidden)
			writeTestResponse(t, w, `{"error":"forbidden"}`)

		case r.Method == http.MethodDelete && strings.Contains(r.URL.Path, "upload-session"):
			// Session cancel.
			sessionCanceled.Add(1)
			w.WriteHeader(http.StatusNoContent)

		default:
			w.WriteHeader(http.StatusOK)
			assert.NoError(t, json.NewEncoder(w).Encode(driveItemResponse{ID: "parent-1", ETag: createdFileETag}))
		}
	})

	srv := httptest.NewServer(mux)
	defer srv.Close()
	srvURL.Store(srv.URL)

	client := newTestClient(t, srv.URL)

	content := bytes.NewReader(make([]byte, 5*1024*1024))
	_, err := client.Upload(
		t.Context(),
		driveid.New("drive1"), "parent1", "big.txt",
		content, int64(content.Len()), time.Time{}, nil,
	)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrForbidden)
	assert.Equal(t, int32(1), sessionCanceled.Load(),
		"upload session should be canceled on error")
}

// TestUpload_ZeroByteCreateFollowedByMtimePatch validates that a zero-byte
// file is created by body and then PATCHed to set its mtime.
func TestUpload_ZeroByteCreateFollowedByMtimePatch(t *testing.T) {
	var patchCalled atomic.Int32

	mtime := time.Date(2025, 6, 15, 10, 30, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveCreateFile(t, w, r, "new-item") {
			return
		}

		switch {
		case r.Method == http.MethodPut && strings.Contains(r.URL.Path, "content"):
			// Simple upload.
			assert.Equal(t, "application/octet-stream", r.Header.Get("Content-Type"))
			w.WriteHeader(http.StatusCreated)
			assert.NoError(t, json.NewEncoder(w).Encode(driveItemResponse{
				ID:   "new-item",
				Name: "small.txt",
			}))

		case r.Method == http.MethodPatch:
			// Mtime PATCH.
			patchCalled.Add(1)
			var body map[string]any
			assert.NoError(t, json.NewDecoder(r.Body).Decode(&body))

			fsInfo, ok := body["fileSystemInfo"].(map[string]any)
			if !assert.True(t, ok, "PATCH should include fileSystemInfo") {
				return
			}
			assert.Contains(t, fsInfo["lastModifiedDateTime"], "2025-06-15")

			w.WriteHeader(http.StatusOK)
			assert.NoError(t, json.NewEncoder(w).Encode(driveItemResponse{
				ID:   "new-item",
				Name: "small.txt",
			}))

		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	content := bytes.NewReader(nil)

	item, err := client.Upload(
		t.Context(),
		driveid.New("drive1"), "parent1", "small.txt",
		content, int64(content.Len()), mtime, nil,
	)
	require.NoError(t, err)
	assert.Equal(t, "new-item", item.ID)
	assert.Equal(t, int32(1), patchCalled.Load(),
		"mtime PATCH should follow the create")
}

// TestUpload_ZeroByteCreateNoMtime validates that when mtime is zero, no
// PATCH follows the create.
func TestUpload_ZeroByteCreateNoMtime(t *testing.T) {
	var patchCalled atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if serveCreateFile(t, w, r, "new-item") {
			return
		}

		if r.Method == http.MethodPatch {
			patchCalled.Add(1)
		}

		if r.Method == http.MethodPut && strings.Contains(r.URL.Path, "content") {
			w.WriteHeader(http.StatusCreated)
			assert.NoError(t, json.NewEncoder(w).Encode(driveItemResponse{ID: "item-1", Name: "test.txt"}))
			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	content := bytes.NewReader(nil)

	_, err := client.Upload(
		t.Context(),
		driveid.New("drive1"), "parent1", "test.txt",
		content, int64(content.Len()), time.Time{}, nil,
	)
	require.NoError(t, err)
	assert.Equal(t, int32(0), patchCalled.Load(),
		"no PATCH when mtime is zero")
}

// TestUploadChunk_ReaderAtEnablesRetrySafe validates that uploadChunk uses
// io.ReaderAt to create fresh SectionReaders per retry attempt, preventing
// races with previous attempt's transport writeLoop goroutine.
func TestUploadChunk_ReaderAtEnablesRetrySafe(t *testing.T) {
	var attempts atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify Content-Range header format.
		cr := r.Header.Get("Content-Range")
		assert.Contains(t, cr, "bytes 0-")

		// Read entire body to verify data integrity.
		body, readErr := io.ReadAll(r.Body)
		if !assert.NoError(t, readErr) {
			return
		}

		n := attempts.Add(1)
		if n <= 1 {
			// First attempt fails with retryable error.
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		// Second attempt succeeds: verify body is complete (not empty from exhausted reader).
		assert.Len(t, body, 1024, "retry should have full body via fresh SectionReader")
		w.WriteHeader(http.StatusCreated)
		assert.NoError(t, json.NewEncoder(w).Encode(driveItemResponse{ID: "item-1", Name: "file.txt"}))
	}))
	defer srv.Close()

	client := newTestClient(t, "http://unused")

	data := make([]byte, 1024)
	for i := range data {
		data[i] = byte(i % 256)
	}

	session := &UploadSession{UploadURL: UploadURL(srv.URL + "/upload")}
	chunk := bytes.NewReader(data)

	item, complete, err := client.uploadChunk(t.Context(), session, chunk, 0, 1024, 1024, nil)
	require.NoError(t, err)
	assert.True(t, complete)
	require.NotNil(t, item)
	assert.Equal(t, int32(2), attempts.Load(), "should have retried once")
}
