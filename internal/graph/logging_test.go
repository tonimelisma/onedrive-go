package graph

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// anyValue in a wantRecord asks only that the attribute is there.
const anyValue = "*"

// loggedSecret is in every credential the logging tests let a server hand
// out or a caller pass in: no record may hold it.
const loggedSecret = "s3cr3tcredential"

// wantRecord is a record a test expects: its message, and the attributes it
// must carry (others are allowed).
type wantRecord struct {
	message string
	attrs   map[string]string
}

// requireRecords asserts that the records hold each wanted one, in order.
func requireRecords(t *testing.T, records []synctest.CapturedRecord, wanted []wantRecord) {
	t.Helper()

	next := 0
	for i := range records {
		if next < len(wanted) && recordMatches(&records[i], wanted[next]) {
			next++
		}
	}
	if next < len(wanted) {
		require.Failf(t, "a record is missing", "wanted %+v after %d others, in:\n%s", wanted[next], next, recordLines(records))
	}
}

func recordMatches(record *synctest.CapturedRecord, want wantRecord) bool {
	if record.Message != want.message {
		return false
	}
	for key, value := range want.attrs {
		got, ok := record.Attrs[key]
		if !ok || (value != anyValue && got != value) {
			return false
		}
	}

	return true
}

func recordLines(records []synctest.CapturedRecord) string {
	var lines strings.Builder
	for i := range records {
		fmt.Fprintf(&lines, "%s %s %v\n", records[i].Level, records[i].Message, records[i].Attrs)
	}

	return lines.String()
}

// loggingServer answers the requests of the logging tests; every
// pre-authenticated URL it hands out points back at itself and holds
// loggedSecret.
func loggingServer(t *testing.T) *httptest.Server {
	t.Helper()

	mux := http.NewServeMux()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("request-id", "req-1")
		mux.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	secretURL := srv.URL + "/preauth/" + loggedSecret
	answer := func(status int, body string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			_, drainErr := io.Copy(io.Discard, r.Body)
			assert.NoError(t, drainErr)
			w.WriteHeader(status)
			_, writeErr := io.WriteString(w, body)
			assert.NoError(t, writeErr)
		}
	}
	const drive = "/drives/000000000000000a"
	mux.HandleFunc("GET "+drive+"/items/file", answer(http.StatusOK,
		`{"id":"file","name":"a.txt","size":5,"eTag":"e1","file":{},"@microsoft.graph.downloadUrl":"`+secretURL+`"}`))
	mux.HandleFunc("GET "+drive+"/items/empty", answer(http.StatusOK, `{"id":"empty","name":"b.txt","eTag":"e2","file":{}}`))
	mux.HandleFunc("GET "+drive+"/items/listed/children", answer(http.StatusOK, `{"value":[{"id":"file","name":"a.txt"}]}`))
	mux.HandleFunc("DELETE "+drive+"/items/", answer(http.StatusNoContent, ""))
	mux.HandleFunc("GET /preauth/", answer(http.StatusOK, "hello"))
	mux.HandleFunc("PUT /preauth/", answer(http.StatusCreated, `{"id":"file","name":"a.txt","size":5,"file":{}}`))
	mux.HandleFunc("POST "+drive+"/items/file/createUploadSession", answer(http.StatusOK, `{"uploadUrl":"`+secretURL+`"}`))
	mux.HandleFunc("POST "+drive+"/items/parent/children", answer(http.StatusCreated, `{"id":"empty","name":"b.txt","file":{}}`))
	mux.HandleFunc("GET "+drive+"/root/delta", answer(http.StatusOK,
		`{"value":[],"@odata.nextLink":"https://elsewhere.example/x","@odata.deltaLink":""}`))
	mux.HandleFunc("GET "+drive+"/items/refused", answer(http.StatusUnauthorized, `{"error":{"code":"unauthenticated"}}`))
	mux.HandleFunc("GET /shares/", answer(http.StatusOK,
		`{"id":"shared","name":"s","file":{},"parentReference":{"path":"/shares/u!`+loggedSecret+`/items"}}`))
	mux.HandleFunc("GET "+drive+"/root/subscriptions/socketIo", answer(http.StatusOK,
		`{"id":"`+loggedSecret+`","notificationUrl":"`+srv.URL+`/?snthgk=`+loggedSecret+`"}`))
	mux.HandleFunc("POST "+drive+"/items/file/copy", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", secretURL+"/monitor")
		w.WriteHeader(http.StatusAccepted)
	})
	mux.HandleFunc("GET /preauth/"+loggedSecret+"/monitor", answer(http.StatusOK,
		`{"status":"completed","percentageComplete":100,"resourceId":"copy"}`))

	return srv
}

type loggingCase struct {
	name string
	run  func(ctx context.Context, c *Client) error
	fail bool
	want []wantRecord
}

// readLoggingCases are the operations that change nothing on OneDrive.
func readLoggingCases() []loggingCase {
	drive := driveid.New("a")
	received := func(target string) wantRecord {
		return wantRecord{"HTTP response received", map[string]string{
			"url": target, "status": "200", "request_id": "req-1", "duration": anyValue,
		}}
	}

	return []loggingCase{
		{
			name: "a folder listing",
			run: func(ctx context.Context, c *Client) error {
				_, err := c.ListChildren(ctx, drive, "listed")
				return err
			},
			want: []wantRecord{
				{"listing children", map[string]string{"parent_id": "listed"}},
				{"listed children complete", map[string]string{"total_items": "1", "pages": "1", "duration": anyValue}},
			},
		},
		{
			name: "an item read",
			run:  func(ctx context.Context, c *Client) error { _, err := c.GetItem(ctx, drive, "file"); return err },
			want: []wantRecord{
				{"getting item", map[string]string{"item_id": "file"}},
				{"preparing request", map[string]string{"method": "GET", "url": anyValue}},
				received(anyValue),
				{"got item", map[string]string{"item_id": "file", "name": "a.txt", "size": "5", "item_etag": "e1"}},
			},
		},
		{
			name: "a download",
			run: func(ctx context.Context, c *Client) error {
				_, err := c.Download(ctx, drive, "file", io.Discard)
				return err
			},
			want: []wantRecord{
				{"downloading item", map[string]string{"item_id": "file"}},
				received("preauth:download"),
				{"streaming download content", map[string]string{"route": routeDownloadURL, "offset": "0", "item_size": "5"}},
				{"download complete", map[string]string{"item_id": "file", "bytes_written": "5", "duration": anyValue}},
			},
		},
		{
			name: "a delta page whose next link leads elsewhere",
			run:  func(ctx context.Context, c *Client) error { _, err := c.Delta(ctx, drive, ""); return err },
			want: []wantRecord{
				{"fetching delta page", map[string]string{"initial_sync": "true"}},
				{"fetched delta page", map[string]string{"drive_id": drive.String(), "raw_count": "0", "duration": anyValue}},
				{"the delta page's next link does not resolve", map[string]string{"error": anyValue}},
			},
		},
		{
			name: "a 401 no refresh can answer",
			fail: true,
			run:  func(ctx context.Context, c *Client) error { _, err := c.GetItem(ctx, drive, "refused"); return err },
			want: []wantRecord{
				{"HTTP response received", map[string]string{"status": "401"}},
				{"not retrying after 401", map[string]string{"reason": anyValue}},
				{"request failed", map[string]string{"status": "401"}},
			},
		},
		{
			name: "a request that never leaves",
			fail: true,
			run: func(ctx context.Context, c *Client) error {
				ended, cancel := context.WithCancel(ctx)
				cancel()
				_, err := c.GetItem(ended, drive, "file")
				return err
			},
			want: []wantRecord{{"request not sent", map[string]string{"method": "GET", "error": anyValue}}},
		},
		{
			name: "a sharing link",
			run: func(ctx context.Context, c *Client) error {
				_, err := c.ResolveShareURL(ctx, "https://1drv.ms/"+loggedSecret)
				return err
			},
			want: []wantRecord{
				{"parentReference.path missing root marker, ignoring", map[string]string{"path": anyValue}},
				{"resolved a sharing link", map[string]string{"remote_item_id": "shared"}},
			},
		},
		{
			name: "a notification endpoint",
			run:  func(ctx context.Context, c *Client) error { _, err := c.SocketIOEndpoint(ctx, drive); return err },
			want: []wantRecord{{"fetched the notification endpoint", map[string]string{"drive_id": drive.String()}}},
		},
	}
}

// writeLoggingCases are the operations that change something on OneDrive.
func writeLoggingCases() []loggingCase {
	drive := driveid.New("a")
	content := bytes.NewReader([]byte("hello"))

	return []loggingCase{
		{
			name: "an overwrite through a session",
			run: func(ctx context.Context, c *Client) error {
				_, err := c.UploadToItem(ctx, drive, "file", "e1", content, content.Size(), time.Now(), nil)
				return err
			},
			want: []wantRecord{
				{"creating upload session for existing item", map[string]string{"item_id": "file", "if_match_etag": "e1"}},
				{"upload session created", nil},
				{"uploading chunk", map[string]string{"offset": "0", "length": "5", "total": "5"}},
				{"HTTP response received", map[string]string{"url": "preauth:upload chunk", "status": "201"}},
				{"final chunk accepted", map[string]string{"item_id": "file", "offset": "0"}},
			},
		},
		{
			name: "a create whose record fails",
			fail: true,
			run: func(ctx context.Context, c *Client) error {
				_, err := c.UploadCreating(ctx, drive, "parent", "b.txt", content, content.Size(), time.Now(), nil,
					func(*Item) error { return errors.New("no record") })
				return err
			},
			want: []wantRecord{
				{"creating file", map[string]string{"parent_id": "parent", "name": "b.txt"}},
				{"created file", map[string]string{"item_id": "empty"}},
				{"deleting item", map[string]string{"item_id": "empty", "if_match_etag": "e2"}},
				{"removed the empty file a failed upload created", map[string]string{"item_id": "empty"}},
			},
		},
		{
			name: "a copy",
			run: func(ctx context.Context, c *Client) error {
				result, err := c.CopyItem(ctx, drive, "file", "parent", "c.txt")
				if err != nil {
					return err
				}
				_, err = c.PollCopyStatus(ctx, result.MonitorURL)
				return err
			},
			want: []wantRecord{
				{"copying item", map[string]string{"item_id": "file"}},
				{"copy accepted, OneDrive finishes it on its own", map[string]string{"item_id": "file"}},
				{"copy status", map[string]string{"status": "completed", "resource_id": "copy"}},
			},
		},
	}
}

// Validates: R-6.6.42
func TestClient_OperationsLeaveTheirStartDecisionAndOutcome(t *testing.T) {
	t.Parallel()

	for _, tc := range slices.Concat(readLoggingCases(), writeLoggingCases()) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			capture, logger := synctest.NewLogCapture()
			client := MustNewClient(loggingServer(t).URL, http.DefaultClient, staticToken(loggedSecret), logger, "test-agent")

			err := tc.run(t.Context(), client)
			if tc.fail {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}

			requireRecords(t, capture.Records(), tc.want)
			assert.NotContains(t, recordLines(capture.Records()), loggedSecret, "a record holds a credential")
			assert.Empty(t, capture.AtLeast(1), "nothing here is for the console")
		})
	}
}

// Validates: R-6.6.42
func TestDispatchRequest_AFailedRoundTripIsRecordedOnce(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	httpClient := &http.Client{Transport: failingRoundTripper{err: errors.New("connection reset")}}
	client := MustNewClient("https://graph.microsoft.com/v1.0", httpClient, staticToken(loggedSecret), logger, "test-agent")

	_, err := client.SimpleUploadToItem(t.Context(), driveid.New("a"), "file", "e1", bytes.NewReader(nil), 0)
	require.Error(t, err)

	requireRecords(t, capture.Records(), []wantRecord{
		{"preparing raw upload request", map[string]string{"size": "0", "if_match_etag": "e1"}},
		{"HTTP request failed", map[string]string{"method": "PUT", "url": anyValue, "duration": anyValue, "error": anyValue}},
	})
	failures := 0
	for _, record := range capture.Records() {
		if record.Attrs["error"] != "" {
			failures++
		}
	}
	assert.Equal(t, 1, failures)
	assert.NotContains(t, recordLines(capture.Records()), loggedSecret)
}

// Validates: R-6.6.42
func TestTokenBridge_ARefreshLeavesItsStartAndOutcome(t *testing.T) {
	t.Parallel()

	capture, logger := synctest.NewLogCapture()
	authHTTP := &http.Client{Timeout: testSignInTimeout, Transport: newSignInStandIn(t, refreshingSignIn(t))}
	ts, err := TokenSourceFromPath(writeExpiredSignIn(t), authHTTP, logger)
	require.NoError(t, err)

	token, err := ts.Token(t.Context())
	require.NoError(t, err)
	refresher, ok := ts.(forceRefresher)
	require.True(t, ok)
	_, err = refresher.ForceRefresh(t.Context())
	require.NoError(t, err)
	_, err = refresher.ForceRefresh(t.Context())
	require.NoError(t, err)

	requireRecords(t, capture.Records(), []wantRecord{
		{"loaded saved token", map[string]string{"expired": "true"}},
		{"taking the sign-in lock to refresh the access token", map[string]string{"forced": "false", "expiry": anyValue}},
		{"reading the sign-in file before the refresh", map[string]string{"locked": "true", "waited": anyValue}},
		{"access token refreshed", map[string]string{"refresh_token_replaced": "true", "duration": anyValue}},
		{"refreshed sign-in", map[string]string{"path": anyValue}},
		{"taking the sign-in lock to refresh the access token", map[string]string{"forced": "true"}},
		{"not forcing another token refresh: the last one is recent", map[string]string{"age": anyValue}},
	})
	for _, secret := range []string{token, rotatedRefreshToken, savedRefreshToken} {
		assert.NotContains(t, recordLines(capture.Records()), secret, "a record holds a token")
	}
}

// A sign-in service answer without an OAuth error code puts its whole body in
// oauth2's error text, tokens it holds included.
//
// Validates: R-6.6.42, R-6.8.17
func TestSignInRequestError_TextHoldsNoToken(t *testing.T) {
	t.Parallel()

	for _, key := range []string{"access_token", "refresh_token", "id_token", "device_code"} {
		body := `{"` + key + `":"` + loggedSecret + `"}`
		cause := &oauth2.RetrieveError{Response: &http.Response{Status: "500 Internal Server Error"}, Body: []byte(body)}

		err := signInFailure(cause)

		assert.NotContains(t, err.Error(), loggedSecret, key)
		assert.Contains(t, err.Error(), "500 Internal Server Error")
		require.ErrorIs(t, err, cause, "callers still classify the cause")
	}
}
