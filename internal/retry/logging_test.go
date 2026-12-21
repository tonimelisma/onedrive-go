package retry_test

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-6.6.42
func TestRetryTransport_RecordsWhyItRetriesOrDoesNot(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		method  string
		body    io.Reader
		message string
		attrs   map[string]string
	}{
		{
			name:    "a read is sent again",
			method:  http.MethodGet,
			message: "retrying after HTTP error",
			attrs:   map[string]string{"status": "503", "attempt": "1", "max_attempts": "4", "url": "preauth:test"},
		},
		{
			name:    "a change is not sent twice",
			method:  http.MethodPost,
			message: "not retrying the request",
			attrs: map[string]string{
				"status": "503", "url": "preauth:test", "reason": "a second send could apply the change twice",
			},
		},
		{
			name:    "a body read once is not sent again",
			method:  http.MethodPut,
			body:    io.MultiReader(strings.NewReader("x")),
			message: "not retrying the request",
			attrs: map[string]string{
				"status": "503", "url": "preauth:test", "reason": "the request body cannot be read again",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			capture, logger := synctest.NewLogCapture()
			rt := &retry.RetryTransport{
				Inner: roundTripFunc(func(*http.Request) (*http.Response, error) {
					return makeResponse(http.StatusServiceUnavailable, nil), nil
				}),
				Policy: testPolicy(),
				Logger: logger,
				Sleep:  noopSleep,
			}
			req, err := http.NewRequestWithContext(t.Context(), tc.method, "http://example.com/s3cr3tcredential", tc.body)
			require.NoError(t, err)
			resp, err := rt.RoundTrip(retry.WithRequestLogTarget(req, "preauth:test"))
			require.NoError(t, err)
			closeTestResponse(t, resp)

			records := capture.Records()
			require.NotEmpty(t, records)
			assert.Equal(t, tc.message, records[0].Message)
			for key, want := range tc.attrs {
				assert.Equal(t, want, records[0].Attrs[key], key)
			}
			for _, record := range records {
				for _, value := range record.Attrs {
					assert.NotContains(t, value, "s3cr3tcredential")
				}
			}
		})
	}
}
