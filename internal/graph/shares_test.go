package graph

import (
	"bytes"
	"encoding/base64"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/retry"
)

func TestResolveShareURL_Success(t *testing.T) {
	rawURL := "https://1drv.ms/t/c/example/abcdef?e=xyz"
	expectedToken := "u!" + base64.RawURLEncoding.EncodeToString([]byte(rawURL))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method)
		assert.Equal(t, "/shares/"+expectedToken+"/driveItem", r.URL.Path)

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "owner-item-123",
			"name": "Shared Document.docx",
			"size": 42,
			"createdDateTime": "2026-04-03T00:00:00Z",
			"lastModifiedDateTime": "2026-04-03T00:00:00Z",
			"parentReference": {"id": "parent", "driveId": "b!AbC12345678901"},
			"file": {"mimeType": "application/vnd.openxmlformats-officedocument.wordprocessingml.document"}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.ResolveShareURL(t.Context(), rawURL)
	require.NoError(t, err)

	assert.Equal(t, "owner-item-123", item.ID)
	assert.Equal(t, "shared document.docx", strings.ToLower(item.Name))
	assert.Equal(t, "b!abc12345678901", item.RemoteDriveID)
	assert.Equal(t, "owner-item-123", item.RemoteItemID)
}

func TestResolveShareURL_PreservesRemoteItemIdentity(t *testing.T) {
	rawURL := "https://contoso.sharepoint.com/:x:/g/personal/alice/example"

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{
			"id": "receiver-wrapper",
			"name": "Shared Folder",
			"createdDateTime": "2026-04-03T00:00:00Z",
			"lastModifiedDateTime": "2026-04-03T00:00:00Z",
			"folder": {"childCount": 1},
			"parentReference": {"id": "wrapper-parent", "driveId": "wrapper-drive"},
			"remoteItem": {
				"id": "real-item-456",
				"parentReference": {"driveId": "real-drive-7890000"}
			}
		}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	item, err := client.ResolveShareURL(t.Context(), rawURL)
	require.NoError(t, err)

	assert.Equal(t, "real-drive-7890000", item.RemoteDriveID)
	assert.Equal(t, "real-item-456", item.RemoteItemID)
}

func TestResolveShareURL_Invalid(t *testing.T) {
	client := newTestClient(t, "http://unused")

	_, err := client.ResolveShareURL(t.Context(), "not a url")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "not a OneDrive sharing link")
	assert.Contains(t, err.Error(), "must start with https://")
}

// assertNoShareLink checks a log or error text for the tests' sharing link: a sharing link opens
// its item for anybody who has it, and its encoded form is the link.
func assertNoShareLink(t *testing.T, text string) {
	t.Helper()

	assert.NotContains(t, text, "s!secret", "the sharing link itself")
	assert.NotContains(t, text, base64.RawURLEncoding.EncodeToString([]byte("https://1drv.ms/f/s!secret")), "its encoded form")
}

// Validates: R-4.7.9
func TestResolveShareURL_NoLogOrErrorCarriesTheSharingLink(t *testing.T) {
	t.Parallel()

	for name, handler := range map[string]http.HandlerFunc{
		"success":         func(w http.ResponseWriter, _ *http.Request) { writeTestResponse(t, w, `{"id":"item-1"}`) },
		"not found":       func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNotFound) },
		"retried":         func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) },
		"lost connection": func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(handler)
			defer srv.Close()

			var logged bytes.Buffer
			logger := slog.New(slog.NewTextHandler(&logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			transport := &retry.RetryTransport{Inner: ownHTTPClient(t).Transport, Policy: testRetryPolicy(), Logger: logger, Sleep: noopSleep}
			client := mustNewClient(normalizeTestBaseURL(srv.URL), &http.Client{Transport: transport},
				staticToken("test-token"), logger, "test-agent")

			_, err := client.ResolveShareURL(t.Context(), "https://1drv.ms/f/s!secret")
			if err != nil {
				assertNoShareLink(t, err.Error())
			}
			assertNoShareLink(t, logged.String())
			assert.Contains(t, logged.String(), "/shares/[REDACTED]/driveItem", "the request is still named")
		})
	}
}
