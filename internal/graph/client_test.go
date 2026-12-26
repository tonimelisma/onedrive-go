package graph

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/retry"
)

// noopSleep is a sleep function that returns immediately, for fast tests.
func noopSleep(_ context.Context, _ time.Duration) error {
	return nil
}

func closeClientTestResponse(t *testing.T, resp *http.Response) {
	t.Helper()
	if resp == nil || resp.Body == nil {
		return
	}

	require.NoError(t, resp.Body.Close())
}

// staticToken is a test TokenSource that returns a fixed token.
type staticToken string

func (t staticToken) Token(context.Context) (string, error) {
	return string(t), nil
}

// failingToken is a test TokenSource that always returns an error.
type failingToken struct{}

func (failingToken) Token(context.Context) (string, error) {
	return "", errors.New("token error")
}

const retryBodyFixture = `{"name":"test-folder","folder":{}}`

// testRetryPolicy is a fast retry policy for tests: 6 total attempts, the
// same count as the production TransportPolicy.
func testRetryPolicy() retry.Policy {
	return retry.Policy{
		MaxAttempts: 6,
		Base:        1 * time.Millisecond,
		Max:         10 * time.Millisecond,
		Multiplier:  2.0,
		Jitter:      0.0,
	}
}

// ownHTTPClient is an HTTP client whose connections are this test's own. Go's
// default transport is every test's: any httptest server that closes also
// closes its idle connections, under the request of whichever test uses one.
func ownHTTPClient(t *testing.T) *http.Client {
	t.Helper()

	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)

	return &http.Client{Transport: transport}
}

// retryHTTPClient wraps an http.Client with a fast RetryTransport for tests.
func retryHTTPClient(inner *http.Client, policy retry.Policy) *http.Client {
	return &http.Client{
		Timeout: inner.Timeout,
		Transport: &retry.RetryTransport{
			Inner:  inner.Transport,
			Policy: policy,
			Logger: slog.Default(),
			Sleep:  noopSleep,
		},
	}
}

// mustNewClient is NewClient for static parameters a test knows are good.
func mustNewClient(
	baseURL string, httpClient *http.Client, token TokenSource,
	logger *slog.Logger, userAgent string,
) *Client {
	client, err := NewClient(baseURL, httpClient, token, logger, userAgent)
	if err != nil {
		panic(err)
	}

	return client
}

// newBareTestClient is a client as the product builds it, for a test that
// sends no request.
func newBareTestClient() *Client {
	return mustNewClient(DefaultBaseURL, &http.Client{}, staticToken("test-token"), slog.New(slog.DiscardHandler), "test-agent")
}

// newTestClient creates a Client with a RetryTransport for fast tests that need retry behavior.
func newTestClient(t *testing.T, url string) *Client {
	t.Helper()

	client := mustNewClient(normalizeTestBaseURL(url), retryHTTPClient(ownHTTPClient(t), testRetryPolicy()), staticToken("test-token"), slog.Default(), "test-agent")
	client.policies.driveDiscovery = testRetryPolicy()
	client.policies.rootChildren = testRetryPolicy()
	client.policies.downloadMetadata = testRetryPolicy()
	client.policies.visibility = testRetryPolicy()
	client.policies.freshParent = testRetryPolicy()

	return client
}

// Closing any httptest server closes the idle connections of Go's default
// transport, so a test client that shared it would lose a request to another
// test that ends at that moment.
func TestTestClientsKeepTheirConnectionsWhenAnotherServerCloses(t *testing.T) {
	t.Parallel()

	for name, newClient := range map[string]func(*testing.T, string) *Client{
		"retry": newTestClient, "no retry": newNoRetryTestClient,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			var connections atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeTestResponse(t, w, `{"id":"user"}`)
			}))
			srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateNew {
					connections.Add(1)
				}
			}
			srv.Start()
			t.Cleanup(srv.Close)
			client := newClient(t, srv.URL)

			_, err := client.Me(t.Context())
			require.NoError(t, err)
			httptest.NewServer(http.NotFoundHandler()).Close()
			_, err = client.Me(t.Context())
			require.NoError(t, err)

			assert.Equal(t, int32(1), connections.Load(), "the second request goes out on the first one's connection")
		})
	}
}

// newNoRetryTestClient creates a Client with no retry — for testing single-request behavior.
func newNoRetryTestClient(t *testing.T, url string) *Client {
	t.Helper()

	client := mustNewClient(normalizeTestBaseURL(url), ownHTTPClient(t), staticToken("test-token"), slog.Default(), "test-agent")

	return client
}

func normalizeTestBaseURL(raw string) string {
	if raw == "http://unused" {
		return "http://localhost"
	}

	return raw
}

// writeTruncatedClientTestBody writes a body the client is expected to stop
// reading partway through, without asserting the write completed.
//
// The 64 KiB error-body cap works by reading only maxErrBodySize and closing,
// so the server's remaining write legitimately fails with a connection reset
// or broken pipe. Asserting on it makes the test fail whenever the client wins
// that race -- which is the behavior under test succeeding, not a fault. It
// flaked exactly this way on the macOS CI leg.
func writeTruncatedClientTestBody(w http.ResponseWriter, body string) {
	//nolint:errcheck // the write is expected to fail once the client hangs up; that is the behavior under test
	w.Write([]byte(body))
}

func TestDo_Success(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{"value":"ok"}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	resp, err := client.do(t.Context(), http.MethodGet, "/me", nil)
	require.NoError(t, err)
	defer resp.Body.Close()

	body, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	assert.JSONEq(t, `{"value":"ok"}`, string(body))
	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func assertValidatedPreAuthURL(
	t *testing.T,
	name string,
	validate func(*Client, string) (string, error),
	setValidator func(*Client, func(*url.URL) error),
	allowedURL string,
	rejectedURL string,
	errorPrefix string,
) {
	t.Helper()

	client := newBareTestClient()

	validated, err := validate(client, allowedURL)
	require.NoError(t, err)
	assert.Equal(t, allowedURL, validated)

	_, err = validate(client, rejectedURL)
	require.Error(t, err)
	assert.Contains(t, err.Error(), errorPrefix)

	custom := newBareTestClient()
	setValidator(custom, func(parsed *url.URL) error {
		require.NotNil(t, parsed)
		assert.Equal(t, "example.com", parsed.Hostname())

		return nil
	})

	validated, err = validate(custom, rejectedURL)
	require.NoError(t, err, name)
	assert.Equal(t, rejectedURL, validated)
}

func TestValidatedUploadURL(t *testing.T) {
	t.Parallel()

	assertValidatedPreAuthURL(
		t,
		"upload",
		func(client *Client, raw string) (string, error) {
			return client.validatedUploadURL(UploadURL(raw))
		},
		func(client *Client, validator func(*url.URL) error) {
			client.validators.uploadURL = validator
		},
		"https://contoso.sharepoint.com/upload",
		"https://example.com/upload",
		"validating upload URL",
	)
}

func TestValidatedCopyMonitorURL(t *testing.T) {
	t.Parallel()

	assertValidatedPreAuthURL(
		t,
		"copy-monitor",
		func(client *Client, raw string) (string, error) {
			return client.validatedCopyMonitorURL(raw)
		},
		func(client *Client, validator func(*url.URL) error) {
			client.validators.copyMonitor = validator
		},
		"https://graph.microsoft.com/v1.0/operations/copy",
		"https://example.com/v1.0/operations/copy",
		"validating copy monitor URL",
	)
}

func TestValidatedCopyMonitorURL_AllowsPersonalCopyMonitorHost(t *testing.T) {
	t.Parallel()

	client := newBareTestClient()

	validated, err := client.validatedCopyMonitorURL("https://my.microsoftpersonalcontent.com/personal/operations/copy")
	require.NoError(t, err)
	assert.Equal(t, "https://my.microsoftpersonalcontent.com/personal/operations/copy", validated)
}

func TestDo_ErrorClassification(t *testing.T) {
	tests := []struct {
		name     string
		status   int
		sentinel error
	}{
		{"bad request", http.StatusBadRequest, ErrBadRequest},
		{"unauthorized", http.StatusUnauthorized, ErrUnauthorized},
		{"forbidden", http.StatusForbidden, ErrForbidden},
		{"not found", http.StatusNotFound, ErrNotFound},
		{"conflict", http.StatusConflict, ErrConflict},
		{"gone", http.StatusGone, ErrGone},
		{"precondition failed", http.StatusPreconditionFailed, ErrPreconditionFailed},
		{"locked", http.StatusLocked, ErrLocked},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("request-id", "test-req-id")
				w.WriteHeader(tt.status)
				writeTestResponse(t, w, `{"error":"something"}`)
			}))
			defer srv.Close()

			// Use no-retry client — these are non-retryable codes.
			client := newNoRetryTestClient(t, srv.URL)
			resp, err := client.do(t.Context(), http.MethodGet, "/test", nil)
			closeClientTestResponse(t, resp)
			require.Error(t, err)
			require.ErrorIs(t, err, tt.sentinel)

			var graphErr *GraphError
			require.ErrorAs(t, err, &graphErr)
			assert.Equal(t, tt.status, graphErr.StatusCode)
			assert.Equal(t, "test-req-id", graphErr.RequestID)
		})
	}
}

func TestDo_ParsesStructuredGraphErrors(t *testing.T) {
	t.Run("top level and nested codes", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("request-id", "test-req-id")
			w.WriteHeader(http.StatusBadRequest)
			writeTestResponse(t, w, `{
				"error": {
					"code": "badRequest",
					"message": "outer message",
					"innerError": {
						"code": "invalidRequest",
						"innerError": {
							"code": "deepCode"
						}
					}
				}
			}`)
		}))
		defer srv.Close()

		client := newNoRetryTestClient(t, srv.URL)
		resp, err := client.do(t.Context(), http.MethodGet, "/test", nil)
		closeClientTestResponse(t, resp)
		require.Error(t, err)

		var graphErr *GraphError
		require.ErrorAs(t, err, &graphErr)
		assert.Equal(t, http.StatusBadRequest, graphErr.StatusCode)
		assert.Equal(t, "badRequest", graphErr.Code)
		assert.Equal(t, []string{"invalidRequest", "deepCode"}, graphErr.InnerCodes)
		assert.Equal(t, "deepCode", graphErr.MostSpecificCode())
		assert.True(t, graphErr.HasCode("badRequest"))
		assert.True(t, graphErr.HasCode("invalidRequest"))
		assert.True(t, graphErr.HasCode("deepCode"))
		assert.False(t, graphErr.HasCode("itemNotFound"))
		assert.Equal(t, "outer message", graphErr.Message)
	})

	t.Run("malformed and non-json responses fall back to raw body", func(t *testing.T) {
		tests := []struct {
			name      string
			body      string
			expectRaw bool
		}{
			{name: "non-json", body: `plain text error body`, expectRaw: true},
			{name: "json without graph envelope", body: `{"error":"something"}`},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("request-id", "test-req-id")
					w.WriteHeader(http.StatusBadRequest)
					writeTestResponse(t, w, tt.body)
				}))
				defer srv.Close()

				client := newNoRetryTestClient(t, srv.URL)
				resp, err := client.do(t.Context(), http.MethodGet, "/test", nil)
				closeClientTestResponse(t, resp)
				require.Error(t, err)

				var graphErr *GraphError
				require.ErrorAs(t, err, &graphErr)
				assert.Empty(t, graphErr.Code)
				assert.Empty(t, graphErr.InnerCodes)
				if tt.expectRaw {
					assert.Equal(t, tt.body, graphErr.Message)
					return
				}

				assert.JSONEq(t, tt.body, graphErr.Message)
			})
		}
	})
}

// Validates: R-6.8.2
func TestDo_RetryOn5xx(t *testing.T) {
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		n := calls.Add(1)
		if n <= 2 {
			w.WriteHeader(http.StatusServiceUnavailable)

			return
		}

		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `ok`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	resp, err := client.do(t.Context(), http.MethodGet, "/retry", nil)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(3), calls.Load())
}

// Validates: R-6.8.1
func TestDo_RetryAfterHandling(t *testing.T) {
	tests := []struct {
		name         string
		retryAfter   string
		wantAttempts int32
	}{
		{
			name:         "numeric Retry-After",
			retryAfter:   "1",
			wantAttempts: 2,
		},
		{
			name:         "malformed Retry-After falls back to backoff",
			retryAfter:   "not-a-number",
			wantAttempts: 2,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n := calls.Add(1)
				if n <= 1 {
					w.Header().Set("Retry-After", tt.retryAfter)
					w.WriteHeader(http.StatusTooManyRequests)

					return
				}

				w.WriteHeader(http.StatusOK)
				writeTestResponse(t, w, `ok`)
			}))
			defer srv.Close()

			client := newTestClient(t, srv.URL)
			resp, err := client.do(t.Context(), http.MethodGet, "/throttle", nil)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			assert.Equal(t, tt.wantAttempts, calls.Load())
		})
	}
}

func TestDo_RetryPolicyDecisions(t *testing.T) {
	tests := []struct {
		name         string
		status       int
		path         string
		wantErr      error
		wantAttempts int32
	}{
		{
			name:         "retryable 5xx exhausts retries",
			status:       http.StatusServiceUnavailable,
			path:         "/fail",
			wantErr:      ErrServerError,
			wantAttempts: 6,
		},
		{
			name:         "non-retryable 4xx does not retry",
			status:       http.StatusNotFound,
			path:         "/missing",
			wantErr:      ErrNotFound,
			wantAttempts: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.WriteHeader(tt.status)
			}))
			defer srv.Close()

			client := newTestClient(t, srv.URL)
			resp, err := client.do(t.Context(), http.MethodGet, tt.path, nil)
			closeClientTestResponse(t, resp)
			require.Error(t, err)
			require.ErrorIs(t, err, tt.wantErr)
			assert.Equal(t, tt.wantAttempts, calls.Load())
		})
	}
}

func TestDo_AuthorizationHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if auth != "Bearer my-secret-token" {
			w.WriteHeader(http.StatusUnauthorized)

			return
		}

		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := mustNewClient(srv.URL, ownHTTPClient(t), staticToken("my-secret-token"), slog.Default(), "test-agent")

	resp, err := client.do(t.Context(), http.MethodGet, "/auth", nil)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestDo_DebugLogsNeverExposeBearerToken(t *testing.T) {
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := mustNewClient(srv.URL, ownHTTPClient(t), staticToken("my-secret-token"), logger, "test-agent")

	resp, err := client.do(t.Context(), http.MethodGet, "/auth", nil)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.NotContains(t, logBuf.String(), "my-secret-token")
}

func TestDo_ContextCancellation(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	client := newNoRetryTestClient(t, srv.URL)
	resp, err := client.do(ctx, http.MethodGet, "/cancel", nil)
	closeClientTestResponse(t, resp)
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, errRequestNotSent, "a request whose context had ended is never sent")
	assert.Zero(t, requests.Load())
}

func TestGraphError_ErrorsIs(t *testing.T) {
	graphErr := &GraphError{
		StatusCode: http.StatusNotFound,
		RequestID:  "abc-123",
		Message:    "item not found",
		Err:        ErrNotFound,
	}

	require.ErrorIs(t, graphErr, ErrNotFound)
	assert.NotErrorIs(t, graphErr, ErrConflict)
}

func TestGraphError_Unwrap(t *testing.T) {
	graphErr := &GraphError{
		StatusCode: http.StatusForbidden,
		Message:    "access denied",
		Err:        ErrForbidden,
	}

	unwrapped := errors.Unwrap(graphErr)
	assert.Equal(t, ErrForbidden, unwrapped)
}

func TestDo_UserAgentHeader(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "test-agent", r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	resp, err := client.do(t.Context(), http.MethodGet, "/ua", nil)
	require.NoError(t, err)
	defer resp.Body.Close()
}

func TestDo_ContentTypeForBody(t *testing.T) {
	tests := []struct {
		name            string
		body            []byte
		wantContentType string
	}{
		{name: "body", body: []byte(`{}`), wantContentType: "application/json"},
		{name: "no body", body: nil, wantContentType: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tt.wantContentType, r.Header.Get("Content-Type"))
				assert.Equal(t, int64(len(tt.body)), r.ContentLength)
				w.WriteHeader(http.StatusOK)
			}))
			defer srv.Close()

			client := newTestClient(t, srv.URL)
			resp, err := client.do(t.Context(), http.MethodPost, "/create", tt.body)
			require.NoError(t, err)
			defer resp.Body.Close()
		})
	}
}

func TestDo_TokenError(t *testing.T) {
	client := mustNewClient("http://localhost", ownHTTPClient(t), failingToken{}, slog.Default(), "test-agent")

	resp, err := client.do(t.Context(), http.MethodGet, "/test", nil)
	closeClientTestResponse(t, resp)
	require.ErrorIs(t, err, errRequestNotSent)
	assert.Contains(t, err.Error(), "token error")
}

// Validates: R-2.10.72
func TestGraphError_ErrorString(t *testing.T) {
	t.Parallel()

	// longCodeBytes is more than the text prints of a code; its byte past
	// the cut is a space, which the text never sees.
	const longCodeBytes = 300
	cutCode := strings.Repeat("a", maxErrorTextCodeBytes)
	longCode := cutCode + " " + strings.Repeat("b", longCodeBytes-maxErrorTextCodeBytes-1)

	tests := []struct {
		name string
		err  *GraphError
		want string
	}{
		{
			name: "a code chain and a request ID name the most specific code",
			err: &GraphError{
				StatusCode: http.StatusBadRequest, RequestID: "req-123", Code: "invalidRequest",
				InnerCodes: []string{"exampleInner", "exampleInnermost"}, Message: "Invalid request", Err: ErrBadRequest,
			},
			want: "graph: HTTP 400 exampleInnermost (request-id: req-123): Invalid request",
		},
		{
			name: "an outer code without a request ID",
			err:  &GraphError{StatusCode: http.StatusNotFound, Code: "itemNotFound", Message: "not found", Err: ErrNotFound},
			want: "graph: HTTP 404 itemNotFound: not found",
		},
		{
			name: "empty inner codes fall back to the outer code",
			err: &GraphError{
				StatusCode: http.StatusForbidden, Code: "accessDenied", InnerCodes: []string{""},
				Message: "denied", Err: ErrForbidden,
			},
			want: "graph: HTTP 403 accessDenied: denied",
		},
		{
			name: "no code, with a request ID",
			err:  &GraphError{StatusCode: http.StatusNotFound, RequestID: "req-123", Message: "not found", Err: ErrNotFound},
			want: "graph: HTTP 404 (request-id: req-123): not found",
		},
		{
			name: "no code and no request ID",
			err:  &GraphError{StatusCode: http.StatusNotFound, Message: "not found", Err: ErrNotFound},
			want: "graph: HTTP 404: not found",
		},
		{
			name: "a code with a space and a colon is quoted",
			err: &GraphError{
				StatusCode: http.StatusBadRequest, RequestID: "req-123", Code: "bad code: here",
				Message: "Invalid request", Err: ErrBadRequest,
			},
			want: `graph: HTTP 400 "bad code: here" (request-id: req-123): Invalid request`,
		},
		{
			name: "a code with a newline is quoted, so it cannot break the line",
			err:  &GraphError{StatusCode: http.StatusBadRequest, Code: "first\nsecond", Message: "Invalid request", Err: ErrBadRequest},
			want: `graph: HTTP 400 "first\nsecond": Invalid request`,
		},
		{
			name: "a code over the bound is cut first, and what is left is checked",
			err:  &GraphError{StatusCode: http.StatusBadRequest, Code: longCode, Message: "Invalid request", Err: ErrBadRequest},
			want: "graph: HTTP 400 " + cutCode + ": Invalid request",
		},
		// The codes the client compares are ASCII letters, so their text
		// is as it came; two of them:
		{
			name: "resourceModified prints as it came",
			err:  &GraphError{StatusCode: http.StatusConflict, Code: "resourceModified", Message: "changed", Err: ErrConflict},
			want: "graph: HTTP 409 resourceModified: changed",
		},
		{
			name: "serviceReadOnly prints as it came",
			err: &GraphError{
				StatusCode: http.StatusForbidden, Code: "accessDenied", InnerCodes: []string{"serviceReadOnly"},
				Message: "read only", Err: ErrForbidden,
			},
			want: "graph: HTTP 403 serviceReadOnly: read only",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.err.Error())
		})
	}
}

func TestClassifyStatus(t *testing.T) {
	tests := []struct {
		code     int
		expected error
	}{
		{http.StatusOK, nil},
		{http.StatusCreated, nil},
		{http.StatusNoContent, nil},
		{http.StatusMovedPermanently, nil},
		{http.StatusFound, nil},
		{http.StatusBadRequest, ErrBadRequest},
		{http.StatusUnauthorized, ErrUnauthorized},
		{http.StatusForbidden, ErrForbidden},
		{http.StatusNotFound, ErrNotFound},
		{http.StatusMethodNotAllowed, ErrMethodNotAllowed},
		{http.StatusConflict, ErrConflict},
		{http.StatusGone, ErrGone},
		{http.StatusPreconditionFailed, ErrPreconditionFailed},
		{http.StatusRequestedRangeNotSatisfiable, ErrRangeNotSatisfiable},
		{http.StatusTooManyRequests, ErrThrottled},
		{http.StatusLocked, ErrLocked},
		{http.StatusInternalServerError, ErrServerError},
		{http.StatusBadGateway, ErrServerError},
		{http.StatusServiceUnavailable, ErrServerError},
		{http.StatusGatewayTimeout, ErrServerError},
	}

	for _, tt := range tests {
		t.Run(http.StatusText(tt.code), func(t *testing.T) {
			assert.Equal(t, tt.expected, classifyStatus(tt.code))
		})
	}
}

func TestNewClient_Defaults(t *testing.T) {
	// An empty user agent gets the default one.
	httpClient := &http.Client{}
	c, err := NewClient("http://localhost", httpClient, staticToken("tok"), slog.New(slog.DiscardHandler), "")
	require.NoError(t, err)
	assert.Same(t, httpClient, c.httpClient)
	assert.Equal(t, UserAgent(""), c.userAgent)
}

// Validates: R-6.8.27
//
// Every caller owns a tuned client, so a nil one is a bug to report, not a
// default to fill in: http.DefaultClient has no timeout at all.
func TestNewClient_NilHTTPClientIsAnError(t *testing.T) {
	c, err := NewClient(DefaultBaseURL, nil, staticToken("tok"), nil, "")
	require.Error(t, err)
	assert.Nil(t, c)
	assert.Contains(t, err.Error(), "HTTP client must not be nil")
}

func TestNewClient_NilTokenSourceReturnsError(t *testing.T) {
	c, err := NewClient("http://localhost", nil, nil, nil, "")
	require.Error(t, err)
	assert.Nil(t, c)
	assert.Contains(t, err.Error(), "token source")
}

func TestDoWithHeaders_SendsExtraHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "deltashowremoteitemsaliasid", r.Header.Get("Prefer"))
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{"value":"ok"}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	headers := http.Header{"Prefer": {"deltashowremoteitemsaliasid"}}

	resp, err := client.doGetWithHeaders(t.Context(), "/test", headers)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestDoWithHeaders_NilHeaders(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)

	resp, err := client.doGetWithHeaders(t.Context(), "/test", nil)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestDoWithHeaders_RetriesWithHeaders(t *testing.T) {
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify the Prefer header is present on every attempt (including retries).
		assert.Equal(t, "deltashowremoteitemsaliasid", r.Header.Get("Prefer"))

		n := calls.Add(1)
		if n <= 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `ok`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	headers := http.Header{"Prefer": {"deltashowremoteitemsaliasid"}}

	resp, err := client.doGetWithHeaders(t.Context(), "/retry", headers)
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(2), calls.Load())
}

func TestDo_RetryWithReplayableBody(t *testing.T) {
	// Verify that replayable mutation bodies are fully readable on retry attempts.

	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if !assert.NoError(t, readErr) {
			return
		}
		assert.JSONEq(t, retryBodyFixture, string(body))

		n := calls.Add(1)
		if n <= 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}

		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `{"id":"created"}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	resp, err := client.do(t.Context(), http.MethodPut, "/content", []byte(retryBodyFixture))
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(2), calls.Load())
}

func TestDo_PostDoesNotUseGenericTransportRetry(t *testing.T) {
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, readErr := io.ReadAll(r.Body)
		if !assert.NoError(t, readErr) {
			return
		}
		assert.JSONEq(t, retryBodyFixture, string(body))
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		writeTestResponse(t, w, `{"error":{"code":"serviceUnavailable","message":"try later"}}`)
	}))
	defer srv.Close()

	client := newTestClient(t, srv.URL)
	resp, err := client.do(t.Context(), http.MethodPost, "/create", []byte(retryBodyFixture))
	closeClientTestResponse(t, resp)
	require.ErrorIs(t, err, ErrServerError)
	assert.Equal(t, int32(1), calls.Load())
}

func TestDo_NetworkError_MaxRetries(t *testing.T) {
	// Point the client at an unreachable address and verify that all retries
	// are exhausted before returning an error.
	client := mustNewClient("http://127.0.0.1:1", retryHTTPClient(ownHTTPClient(t), testRetryPolicy()), staticToken("tok"), slog.Default(), "test-agent")

	resp, err := client.do(t.Context(), http.MethodGet, "/unreachable", nil)
	closeClientTestResponse(t, resp)
	require.Error(t, err)
}

// --- doPreAuth tests ---

func TestDoPreAuth_SuccessFirstTry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Verify no Authorization header is sent.
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Equal(t, "test-agent", r.Header.Get("User-Agent"))
		w.WriteHeader(http.StatusOK)
		writeTestResponse(t, w, `ok`)
	}))
	defer srv.Close()

	client := newTestClient(t, "http://unused")

	resp, err := client.doPreAuth(t.Context(), "test op", func() (*http.Request, error) {
		req, reqErr := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/test", http.NoBody)
		if reqErr != nil {
			return nil, fmt.Errorf("build pre-auth request: %w", reqErr)
		}

		req.Header.Set("User-Agent", "test-agent")

		return req, nil
	})
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
}

func TestDoPreAuth_NonRetryable4xx(t *testing.T) {
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.Header().Set("request-id", "test-req-id")
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	client := newTestClient(t, "http://unused")

	resp, err := client.doPreAuth(t.Context(), "404 test", func() (*http.Request, error) {
		return http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/missing", http.NoBody)
	})
	closeClientTestResponse(t, resp)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNotFound)

	var graphErr *GraphError
	require.ErrorAs(t, err, &graphErr)
	assert.Equal(t, "test-req-id", graphErr.RequestID)

	// No retries for non-retryable 4xx.
	assert.Equal(t, int32(1), calls.Load())
}

func TestDoPreAuth_MakeReqError(t *testing.T) {
	client := newTestClient(t, "http://unused")

	resp, err := client.doPreAuth(t.Context(), "bad factory", func() (*http.Request, error) {
		return nil, errors.New("factory failed")
	})
	closeClientTestResponse(t, resp)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "factory failed")
}

// Validates: R-6.7.30
func TestDo_ErrorBodyCappedAt64KiB(t *testing.T) {
	// Verify that error response bodies are capped at maxErrBodySize (64 KiB)
	// to prevent OOM from malicious/buggy servers.
	bigBody := strings.Repeat("X", 128*1024) // 128 KiB — twice the cap

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		writeTruncatedClientTestBody(w, bigBody)
	}))
	defer srv.Close()

	client := newNoRetryTestClient(t, srv.URL)

	resp, err := client.do(t.Context(), http.MethodGet, "/big-error", nil)
	closeClientTestResponse(t, resp)
	require.Error(t, err)

	var ge *GraphError
	require.ErrorAs(t, err, &ge)
	assert.LessOrEqual(t, len(ge.Message), maxErrBodySize, "error body should be capped at 64 KiB")
	assert.Len(t, ge.Message, maxErrBodySize, "error body should be exactly 64 KiB (truncated)")
}

// Validates: R-6.7.30
func TestDoPreAuth_ErrorBodyCappedAt64KiB(t *testing.T) {
	// Same test but for the pre-auth path.
	bigBody := strings.Repeat("Y", 128*1024)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		writeTruncatedClientTestBody(w, bigBody)
	}))
	defer srv.Close()

	client := newTestClient(t, "http://unused")

	resp, err := client.doPreAuth(t.Context(), "big error", func() (*http.Request, error) {
		return http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+"/big", http.NoBody)
	})
	closeClientTestResponse(t, resp)
	require.Error(t, err)

	var ge *GraphError
	require.ErrorAs(t, err, &ge)
	assert.LessOrEqual(t, len(ge.Message), maxErrBodySize)
}

// Validates: R-6.8.8
func TestDo_CustomPolicy_LimitsAttempts(t *testing.T) {
	t.Parallel()

	t.Run("MaxAttempts=2 retries twice after initial", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			writeTestResponse(t, w, `{"error":"server error"}`)
		}))
		defer srv.Close()

		twoRetryPolicy := retry.Policy{
			MaxAttempts: 3,
			Base:        1 * time.Millisecond,
			Max:         10 * time.Millisecond,
			Multiplier:  2.0,
			Jitter:      0.0,
		}

		client := mustNewClient(srv.URL, retryHTTPClient(ownHTTPClient(t), twoRetryPolicy), staticToken("tok"), slog.Default(), "test-agent")

		resp, err := client.do(t.Context(), http.MethodGet, "/fail", nil)
		closeClientTestResponse(t, resp)
		require.Error(t, err)
		// MaxAttempts counts every attempt: 1 initial + 2 retries = 3 server hits.
		assert.Equal(t, int32(3), attempts.Load(), "MaxAttempts=3 should make 3 total attempts")
	})

	t.Run("NoRetryClient makes exactly 1 attempt", func(t *testing.T) {
		t.Parallel()

		var attempts atomic.Int32

		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			attempts.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
			writeTestResponse(t, w, `{"error":"server error"}`)
		}))
		defer srv.Close()

		client := newNoRetryTestClient(t, srv.URL)

		resp, err := client.do(t.Context(), http.MethodGet, "/fail", nil)
		closeClientTestResponse(t, resp)
		require.Error(t, err)
		assert.Equal(t, int32(1), attempts.Load(), "no-retry client should make exactly 1 attempt")
	})
}

// Validates: R-6.8.6
func TestTerminalError_RetryAfter(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		path           string
		status         int
		retryAfter     string
		date           string // the response's Date field; empty lets the server set it
		body           string
		wantRetryAfter time.Duration
	}{
		{
			// The date form is measured against the response's own Date, not
			// this host's clock.
			name:           "429 with an HTTP-date Retry-After is measured against Date",
			path:           "/throttle-date",
			status:         http.StatusTooManyRequests,
			retryAfter:     "Wed, 11 Nov 2026 10:01:30 GMT",
			date:           "Wed, 11 Nov 2026 10:00:00 GMT",
			body:           `{"error":"throttled"}`,
			wantRetryAfter: 90 * time.Second,
		},
		{
			name:           "503 with seconds beyond a duration saturates instead of wrapping",
			path:           "/unavail-huge",
			status:         http.StatusServiceUnavailable,
			retryAfter:     "9223372037",
			body:           `{"error":"service unavailable"}`,
			wantRetryAfter: time.Duration(math.MaxInt64),
		},
		{
			name:           "429 with Retry-After populates RetryAfter",
			path:           "/throttle",
			status:         http.StatusTooManyRequests,
			retryAfter:     "42",
			body:           `{"error":"throttled"}`,
			wantRetryAfter: 42 * time.Second,
		},
		{
			name:           "503 with Retry-After populates RetryAfter",
			path:           "/unavail",
			status:         http.StatusServiceUnavailable,
			retryAfter:     "10",
			body:           `{"error":"service unavailable"}`,
			wantRetryAfter: 10 * time.Second,
		},
		{
			name:           "500 without Retry-After has zero RetryAfter",
			path:           "/fail",
			status:         http.StatusInternalServerError,
			body:           `{"error":"server error"}`,
			wantRetryAfter: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tt.retryAfter != "" {
					w.Header().Set("Retry-After", tt.retryAfter)
				}
				if tt.date != "" {
					w.Header().Set("Date", tt.date)
				}
				w.WriteHeader(tt.status)
				writeTestResponse(t, w, tt.body)
			}))
			defer srv.Close()

			client := newNoRetryTestClient(t, srv.URL)
			resp, err := client.do(t.Context(), http.MethodGet, tt.path, nil)
			closeClientTestResponse(t, resp)
			require.Error(t, err)

			var graphErr *GraphError
			require.ErrorAs(t, err, &graphErr)
			assert.Equal(t, tt.wantRetryAfter, graphErr.RetryAfter)
		})
	}
}

// switchingToken returns different tokens on successive calls, simulating a
// token refresh. First call returns oldTok, subsequent calls return newTok.
type switchingToken struct {
	oldTok string
	newTok string
	calls  atomic.Int32
}

func (s *switchingToken) Token(context.Context) (string, error) {
	n := s.calls.Add(1)
	if n == 1 {
		return s.oldTok, nil
	}

	return s.newTok, nil
}

// Validates: R-6.8.14
func TestDoOnce_401_RefreshSucceeds(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		method string
	}{
		{name: "body-less GET", method: http.MethodGet},
		// A body-less POST (RestoreItem) is retried like any other request.
		{name: "body-less POST", method: http.MethodPost},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var attempts atomic.Int32

			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				attempts.Add(1)
				auth := r.Header.Get("Authorization")

				if auth == "Bearer refreshed-token" {
					w.WriteHeader(http.StatusOK)
					writeTestResponse(t, w, `{"value":"ok"}`)

					return
				}

				// Old token → 401.
				w.WriteHeader(http.StatusUnauthorized)
				writeTestResponse(t, w, `{"error":"expired"}`)
			}))
			defer srv.Close()

			ts := &switchingToken{oldTok: "expired-token", newTok: "refreshed-token"}
			client := mustNewClient(srv.URL, ownHTTPClient(t), ts, slog.Default(), "test-agent")

			resp, err := client.do(t.Context(), tt.method, "/me", nil)
			require.NoError(t, err)
			defer resp.Body.Close()

			assert.Equal(t, http.StatusOK, resp.StatusCode)
			// 2 server hits: 1st with old token (401), 2nd with refreshed token (200).
			assert.Equal(t, int32(2), attempts.Load())
		})
	}
}

// Validates: R-6.8.14
func TestDoOnce_401_RefreshSucceedsWithBodyAndQueryPreserved(t *testing.T) {
	t.Parallel()

	const (
		expectedQuery   = "conflictBehavior=replace"
		expectedBody    = `{"name":"renamed.txt"}`
		refreshedBearer = "Bearer refreshed-token"
	)

	var attempts atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)

		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}

		assert.Equal(t, http.MethodPatch, r.Method)
		assert.Equal(t, "/items/item-1", r.URL.Path)
		assert.Equal(t, expectedQuery, r.URL.RawQuery)
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.JSONEq(t, expectedBody, string(body))

		if r.Header.Get("Authorization") == refreshedBearer {
			w.WriteHeader(http.StatusOK)
			writeTestResponse(t, w, `{"id":"item-1"}`)

			return
		}

		w.WriteHeader(http.StatusUnauthorized)
		writeTestResponse(t, w, `{"error":"expired"}`)
	}))
	defer srv.Close()

	ts := &switchingToken{oldTok: "expired-token", newTok: "refreshed-token"}
	client := mustNewClient(srv.URL, ownHTTPClient(t), ts, slog.Default(), "test-agent")

	resp, err := client.do(t.Context(), http.MethodPatch, "/items/item-1?"+expectedQuery, []byte(expectedBody))
	require.NoError(t, err)
	defer resp.Body.Close()

	assert.Equal(t, http.StatusOK, resp.StatusCode)
	assert.Equal(t, int32(2), attempts.Load())
}

// Validates: R-6.8.14
func TestDoOnce_401_RefreshStillUnauthorizedReturnsFatal(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts.Add(1)
		if attempts.Load() == 2 {
			assert.Equal(t, "Bearer refreshed-token", r.Header.Get("Authorization"))
		}

		w.WriteHeader(http.StatusUnauthorized)
		writeTestResponse(t, w, `{"error":{"code":"InvalidAuthenticationToken"}}`)
	}))
	defer srv.Close()

	ts := &switchingToken{oldTok: "expired-token", newTok: "refreshed-token"}
	client := mustNewClient(srv.URL, ownHTTPClient(t), ts, slog.Default(), "test-agent")

	resp, err := client.do(t.Context(), http.MethodGet, "/me", nil)
	closeClientTestResponse(t, resp)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrUnauthorized)

	var graphErr *GraphError
	require.ErrorAs(t, err, &graphErr)
	assert.Equal(t, http.StatusUnauthorized, graphErr.StatusCode)
	assert.Equal(t, int32(2), attempts.Load())
}

// Validates: R-6.8.14
func TestDoOnce_401_SameToken_Returns401(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		writeTestResponse(t, w, `{"error":"invalid"}`)
	}))
	defer srv.Close()

	// Static token — second Token() call returns the same value, so no refresh.
	client := mustNewClient(srv.URL, ownHTTPClient(t), staticToken("same-token"), slog.Default(), "test-agent")

	resp, err := client.do(t.Context(), http.MethodGet, "/me", nil)
	closeClientTestResponse(t, resp)
	require.Error(t, err)
	require.ErrorIs(t, err, ErrUnauthorized)

	var graphErr *GraphError
	require.ErrorAs(t, err, &graphErr)
	assert.Equal(t, http.StatusUnauthorized, graphErr.StatusCode)
}

// Validates: R-6.8.14
func TestDo_401RetrySendsTheBytesOfTheFirstRequest(t *testing.T) {
	t.Parallel()

	const (
		staleToken  = "stale-token"
		freshToken  = "fresh-token"
		freshBearer = "Bearer " + freshToken
		alreadyRead = `{"ignored":"prefix"}`
		payload     = `{"name":"renamed.txt"}`
	)

	var (
		mu     sync.Mutex
		bodies []string
	)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err) {
			return
		}
		mu.Lock()
		bodies = append(bodies, string(body))
		mu.Unlock()

		if r.Header.Get("Authorization") == freshBearer {
			w.WriteHeader(http.StatusOK)
			writeTestResponse(t, w, `{"id":"item-1"}`)

			return
		}

		w.WriteHeader(http.StatusUnauthorized)
		writeTestResponse(t, w, `{"error":"expired"}`)
	}))
	defer srv.Close()

	// The body is the tail of a larger buffer, as it was when callers passed a
	// reader that stood past bytes already consumed: the 401 retry then
	// rewound to the buffer's start and sent alreadyRead too. The retry must
	// send exactly the bytes the first attempt sent.
	buffer := []byte(alreadyRead + payload)
	body := buffer[len(alreadyRead):]

	ts := &switchingToken{oldTok: staleToken, newTok: freshToken}
	client := mustNewClient(srv.URL, ownHTTPClient(t), ts, slog.Default(), "test-agent")

	resp, err := client.do(t.Context(), http.MethodPatch, "/items/item-1", body)
	require.NoError(t, err)
	defer resp.Body.Close()

	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{payload, payload}, bodies, "both attempts carry exactly the first request's bytes")
}
