package graphtransport

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/retry"
)

func testLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

var errRoundTripUnexpected = errors.New("unexpected round trip")

// Validates: R-6.2.10, R-6.8.8
func TestBootstrapMetadataClient(t *testing.T) {
	t.Parallel()

	client := BootstrapMetadataClient(testLogger(), nil, nil)

	require.NotNil(t, client)
	assert.Zero(t, client.Timeout, "bootstrap metadata client must not use http.Client.Timeout")

	rt, ok := client.Transport.(*retry.RetryTransport)
	require.True(t, ok, "bootstrap metadata client should use RetryTransport")

	perfRT, ok := rt.Inner.(perf.RoundTripper)
	require.True(t, ok, "bootstrap metadata inner transport should be perf.RoundTripper")

	inner, ok := perfRT.Inner.(*http.Transport)
	require.True(t, ok, "bootstrap metadata inner transport should be *http.Transport")
	assert.Equal(t, metadataResponseHeaderTimeout, inner.ResponseHeaderTimeout)
	assert.Nil(t, rt.ThrottleGate, "bootstrap metadata should not share throttle state")
}

// Validates: R-6.8.27
//
// The sign-in service's answers are small, so the auth client bounds the
// whole request as well as the wait for headers: a token endpoint that
// accepts the connection and never answers fails the request instead of
// holding every Graph request of the account behind the token source.
func TestAuthClient_BoundsEveryRequest(t *testing.T) {
	t.Parallel()

	// The deadlines the requirement names, spelled out so a change to the
	// production constants has to change the requirement too.
	const (
		requiredRequestTimeout = 60 * time.Second
		requiredHeaderTimeout  = 30 * time.Second
	)

	client := AuthClient()

	require.NotNil(t, client)
	assert.Equal(t, requiredRequestTimeout, client.Timeout)

	transport, ok := client.Transport.(*http.Transport)
	require.True(t, ok, "the auth client talks to the sign-in service directly, without retry or perf wrappers")
	assert.Equal(t, requiredHeaderTimeout, transport.ResponseHeaderTimeout)
	assert.Equal(t, tlsHandshakeTimeout, transport.TLSHandshakeTimeout)
	assert.NotSame(t, AuthClient().Transport, client.Transport, "each auth client owns its transport")
}

// Validates: R-6.2.10, R-6.8.7, R-6.8.8
func TestSyncClientSet_NoRetryTransport(t *testing.T) {
	t.Parallel()

	clients := SyncClientSet()

	require.NotNil(t, clients.Meta)
	require.NotNil(t, clients.Transfer)
	assert.Zero(t, clients.Meta.Timeout, "sync metadata client must not use http.Client.Timeout")
	assert.Zero(t, clients.Transfer.Timeout, "sync transfer client must not use http.Client.Timeout")
	_, hasRetryTransport := clients.Meta.Transport.(*retry.RetryTransport)
	assert.False(t, hasRetryTransport, "sync metadata should not use RetryTransport")

	metaPerfRT, ok := clients.Meta.Transport.(perf.RoundTripper)
	require.True(t, ok, "sync metadata transport should be perf.RoundTripper")

	metaTransport, ok := metaPerfRT.Inner.(*http.Transport)
	require.True(t, ok, "sync metadata inner transport should be *http.Transport")
	assert.Equal(t, metadataResponseHeaderTimeout, metaTransport.ResponseHeaderTimeout)

	transferPerfRT, ok := clients.Transfer.Transport.(perf.RoundTripper)
	require.True(t, ok, "sync transfer transport should be perf.RoundTripper")

	transferTransport, ok := transferPerfRT.Inner.(*http.Transport)
	require.True(t, ok, "sync transfer inner transport should be *http.Transport")
	assert.Equal(t, transferResponseHeaderTimeout, transferTransport.ResponseHeaderTimeout)
}

// Validates: R-6.2.10
func TestBuildTransport_PanicsWhenDefaultTransportIsNotHTTPTransport(t *testing.T) {
	original := http.DefaultTransport
	http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errRoundTripUnexpected
	})
	t.Cleanup(func() {
		http.DefaultTransport = original
	})

	require.PanicsWithValue(t,
		"BUG: http.DefaultTransport is not *http.Transport",
		func() {
			_ = buildTransport(metadataResponseHeaderTimeout)
		},
	)
}

// Validates: R-6.8.8
func TestInteractiveMetadataClient_TransportRetryDeadlineIsRetryable(t *testing.T) {
	t.Parallel()

	retryTransport, ok := InteractiveMetadataClient(testLogger(), &retry.ThrottleGate{}, nil, nil).Transport.(*retry.RetryTransport)
	require.True(t, ok)

	var attempts int
	retryTransport.Inner = roundTripFunc(func(_ *http.Request) (*http.Response, error) {
		attempts++
		if attempts == 1 {
			return nil, context.DeadlineExceeded
		}

		return &http.Response{
			StatusCode: http.StatusOK,
			Body:       http.NoBody,
			Header:     make(http.Header),
		}, nil
	})
	retryTransport.Policy = retry.Policy{
		MaxAttempts: 2,
		Base:        time.Millisecond,
		Max:         time.Millisecond,
		Multiplier:  1,
		Jitter:      0,
	}
	retryTransport.Sleep = func(_ context.Context, _ time.Duration) error { return nil }

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://example.com", http.NoBody)
	require.NoError(t, err)

	resp, err := retryTransport.RoundTrip(req)
	require.NoError(t, err)
	require.NotNil(t, resp)
	assert.Equal(t, 2, attempts, "transport timeout should be retried while request context is still live")
	require.NoError(t, resp.Body.Close())
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

// Validates: R-6.8.20
func TestTransferTransport_PingsIdleHTTP2Connections(t *testing.T) {
	t.Parallel()

	transport := transferTransport()

	// TCP keepalive cannot see an HTTP/2 peer that stopped answering on a
	// live connection; without pings such a transfer hung forever.
	require.NotNil(t, transport.HTTP2)
	assert.Equal(t, http2SendPingTimeout, transport.HTTP2.SendPingTimeout)
	assert.Equal(t, http2PingTimeout, transport.HTTP2.PingTimeout)
}
