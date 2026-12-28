package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// A connection's log says what arrived, never its content: the open and
// connect packets carry the session ID that authorizes the connection, and a
// notification or disconnect whatever the server put in it.
//
// Validates: R-6.8.17, R-6.6.42
func TestSocketIOWakeSource_LogsPacketsWithoutTheirContent(t *testing.T) {
	t.Parallel()

	const secret = "SECRETSID"
	server := newSocketIOTestServer(t, func(conn *websocket.Conn, r *http.Request) error {
		for _, step := range []struct{ write, expect string }{
			{write: `0{"sid":"` + secret + `","pingInterval":25000,"pingTimeout":60000}`},
			{expect: "40"},
			{expect: "40/notifications"},
			{write: `40{"sid":"` + secret + `"}`},
			{write: "2"},
			{expect: "3"},
			{write: `42["notification",{"subscription":"` + secret + `"}]`},
			{write: `41{"reason":"` + secret + `"}`},
		} {
			if step.write != "" {
				if err := writeSocketIOText(r.Context(), conn, step.write); err != nil {
					return err
				}
				continue
			}
			if err := expectSocketIOText(r.Context(), conn, step.expect); err != nil {
				return err
			}
		}
		// Held until the client leaves, so the disconnect packet ends the
		// connection and not the server's close.
		if _, err := readSocketIOText(r.Context(), conn); err == nil {
			return errors.New("the client wrote after the disconnect")
		}

		return nil
	})
	capture, logger := synctest.NewLogCapture()
	var events []syncdomain.EngineDebugEvent
	source := NewSocketIOWakeSourceWithOptions(&syncfixture.MockSocketIOEndpointFetcher{
		Endpoints: []*graph.SocketIOEndpoint{{
			NotificationURL: graph.SocketIONotificationURL(server.URL + "/callback?snthgk=" + secret),
		}},
	}, driveid.New(synctest.TestDriveID), SocketIOWakeSourceOptions{
		Logger:        logger,
		LifecycleHook: func(event syncdomain.EngineDebugEvent) { events = append(events, event) },
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	source.clock = &syncfixture.ScriptedSleepClock{SyncClock: source.clock, SleepFunc: func(context.Context, time.Duration) error {
		cancel()
		return context.Canceled
	}}
	require.NoError(t, synctest.RunWithin(t, ctx, "the wake source to stop after the disconnect", func(runCtx context.Context) error {
		return source.Run(runCtx, make(chan struct{}, 1))
	}))
	assert.True(t, containsLifecycleEvent(events, SocketIOEventConnected))
	assert.NotContains(t, fmt.Sprintf("%+v", events), secret, "the debug events say no more than the log")

	records := capture.Records()
	for _, record := range records {
		assert.NotContains(t, record.Message, secret)
		for key, value := range record.Attrs {
			assert.NotContains(t, value, secret, "%s of %q", key, record.Message)
			assert.NotContains(t, value, "snthgk", "%s of %q", key, record.Message)
		}
	}

	var packets []string
	for _, record := range records {
		if record.Message == "socket.io packet received" {
			assert.Equal(t, slog.LevelDebug, record.Level)
			packets = append(packets, record.Attrs["kind"]+" "+record.Attrs["event"])
		}
	}
	assert.Equal(t, []string{"connect ", "event notification", "disconnect "}, packets, "a ping is not logged")
	assert.True(t, capture.Contains("socket.io connected"))
	assert.True(t, capture.Contains("socket.io notification wakes the remote check"))
	ended := records[len(records)-1]
	for _, record := range records {
		if record.Message == "socket.io connection ended" {
			ended = record
		}
	}
	assert.Equal(t, "socket.io connection ended", ended.Message)
	assert.Equal(t, "1", ended.Attrs["pings"])
	assert.Equal(t, "3", ended.Attrs["packets"])
}
