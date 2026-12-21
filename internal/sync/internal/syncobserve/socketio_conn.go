package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"time"

	"github.com/coder/websocket"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

type socketIOReadResult struct {
	packet string
	err    error
}

func (s *socketIOWakeSource) connect(
	ctx context.Context,
	endpoint *graph.SocketIOEndpoint,
) (*socketIOConn, time.Time, string, error) {
	if endpoint == nil {
		return nil, time.Time{}, "", errors.New("socket.io endpoint response is nil")
	}

	wsURL, err := socketIONotificationURLToWebsocketURL(endpoint.NotificationURL)
	if err != nil {
		return nil, time.Time{}, "", err
	}

	conn, resp, err := s.dialFunc(ctx, wsURL, &websocket.DialOptions{
		CompressionMode: websocket.CompressionDisabled,
	})
	if resp != nil && resp.Body != nil {
		defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on
	}
	if err != nil {
		return nil, time.Time{}, "", socketIODialError(err)
	}
	conn.SetReadLimit(socketIOReadLimit)

	sid, err := s.completeHandshake(ctx, conn)
	if err != nil {
		if closeErr := conn.Close(websocket.StatusProtocolError, "handshake failed"); closeErr != nil {
			return nil, time.Time{}, "", errors.Join(err, fmt.Errorf("socket.io closing failed handshake: %w", closeErr))
		}

		return nil, time.Time{}, "", err
	}

	refreshAt := s.refreshDeadline(endpoint)
	return &socketIOConn{conn: conn}, refreshAt, sid, nil
}

// socketIODialError returns a websocket dial failure without the URL that
// was dialed. net/http embeds the request URL in *url.Error, and the
// websocket URL keeps the notification URL's snthgk credential; the failure
// is logged on the first retry and copied into the lifecycle event, so the
// URL is dropped here, before either. The host and the cause survive, which
// is enough to tell which service failed.
func socketIODialError(err error) error {
	var urlErr *url.Error
	if !errors.As(err, &urlErr) {
		return fmt.Errorf("socket.io dialing websocket: %w", err)
	}

	host := "[REDACTED_URL]"
	if parsed, parseErr := url.Parse(urlErr.URL); parseErr == nil && parsed.Host != "" {
		host = parsed.Host
	}

	return fmt.Errorf("socket.io dialing websocket %s: %s: %w", host, urlErr.Op, urlErr.Err)
}

func (s *socketIOWakeSource) completeHandshake(ctx context.Context, conn *websocket.Conn) (string, error) {
	handshakeCtx, cancel := context.WithTimeout(ctx, s.handshakeTimeout)
	defer cancel()

	open, err := readEngineOpenPacket(handshakeCtx, conn)
	if err != nil {
		return "", err
	}

	for _, frame := range []string{"40", "40/notifications"} {
		if err := conn.Write(ctx, websocket.MessageText, []byte(frame)); err != nil {
			return "", fmt.Errorf("socket.io sending connect frame: %w", err)
		}
	}

	return open.SID, nil
}

func (s *socketIOWakeSource) runConnection(
	ctx context.Context,
	conn *socketIOConn,
	endpointID string,
	refreshAt time.Time,
	wakes chan<- struct{},
) error {
	readCtx, cancelRead := context.WithCancel(ctx)
	readResults := make(chan socketIOReadResult, 1)
	conn.readerDone = make(chan struct{})
	// The arguments are read here, as a go statement reads them.
	ws, readerDone := conn.conn, conn.readerDone
	s.clock.Go(func() { s.readPackets(readCtx, ws, readResults, readerDone) })
	// The connection ends in order: the close frame first, so the server sees
	// a normal closure (a canceled read drops the connection without one),
	// then the reader's cancel and the wait for it, so no reader outlives its
	// connection. During shutdown the run's cancel has already ended the read.
	defer func() {
		s.closeConnection(ctx, conn)
		cancelRead()
		<-conn.readerDone
	}()

	// The refresh deadline was computed on s.clock, so the timer runs on it
	// too: the endpoint is refreshed before it expires on the same clock that
	// read its expiry.
	var refreshDue chan struct{}
	if !refreshAt.IsZero() {
		delay := max(refreshAt.Sub(s.clock.Now()), 0)
		refreshDue = make(chan struct{})
		refresh := s.clock.AfterFunc(delay, func() { close(refreshDue) })
		defer refresh.Stop()
	}

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-refreshDue:
			return errSocketIORefreshRequired
		case result := <-readResults:
			if result.err != nil {
				return result.err
			}

			s.notePacket(conn, result.packet)
			action, err := handleSocketIOPacket(ctx, conn.conn, result.packet, wakes)
			if err != nil {
				return err
			}
			if action.notificationWake {
				s.logger.Debug("socket.io notification wakes the remote check",
					slog.String("drive_id", s.driveID.String()))
				s.emitLifecycleEvent(SocketIOLifecycleEvent{
					Type:       SocketIOLifecycleEventNotificationWake,
					EndpointID: endpointID,
				})
			}
			if action.wakeCoalesced {
				s.logger.Debug("socket.io notification joins a wake already waiting",
					slog.String("drive_id", s.driveID.String()))
				s.emitLifecycleEvent(SocketIOLifecycleEvent{
					Type:       SocketIOLifecycleEventWakeCoalesced,
					EndpointID: endpointID,
				})
			}
		}
	}
}

// notePacket counts a packet and logs what kind it is. Its content is never
// logged: a connect packet carries the session ID that authorizes the
// connection, and the rest whatever the server put there. Pings, which arrive
// around the clock, are only counted.
func (s *socketIOWakeSource) notePacket(conn *socketIOConn, packet string) {
	kind, event := describeSocketIOPacket(packet)
	if kind == socketIOPacketPing || kind == socketIOPacketPong {
		conn.pings++
		return
	}
	conn.packets++
	attrs := []any{
		slog.String("drive_id", s.driveID.String()),
		slog.String("kind", kind),
		slog.Int("bytes", len(packet)),
	}
	if event != "" {
		attrs = append(attrs, slog.String("event", event))
	}
	s.logger.Debug("socket.io packet received", attrs...)
}

// readPackets reads the connection's text packets into out until a read fails
// or ctx ends, and closes done as it returns.
func (s *socketIOWakeSource) readPackets(
	ctx context.Context,
	conn *websocket.Conn,
	out chan<- socketIOReadResult,
	done chan<- struct{},
) {
	defer close(done)
	// A panic ends the connection the way a failed read does, and the wake
	// source with it (runIteration): reconnecting would only repeat the bug.
	defer func() {
		if r := recover(); r != nil {
			panicErr := panicguard.Recovered(s.logger, "while reading socket.io packets", r,
				slog.String("drive_id", s.driveID.String()))
			select {
			case out <- socketIOReadResult{err: panicErr}:
			case <-ctx.Done():
			}
		}
	}()

	for {
		typ, payload, err := conn.Read(ctx)
		if err != nil {
			select {
			case out <- socketIOReadResult{err: fmt.Errorf("socket.io reading packet: %w", err)}:
			case <-ctx.Done():
			}
			return
		}
		if typ != websocket.MessageText {
			continue
		}

		select {
		case out <- socketIOReadResult{packet: string(payload)}:
		case <-ctx.Done():
			return
		}
	}
}

// closeConnection sends the close frame and waits, within the library's
// bounds, for the server's answer. A failure on a connection that already
// broke, or during shutdown, changes nothing and is only noted.
func (s *socketIOWakeSource) closeConnection(ctx context.Context, conn *socketIOConn) {
	if closeErr := conn.conn.Close(websocket.StatusNormalClosure, "watch stop"); closeErr != nil && !syncdomain.RunEnded(ctx, closeErr) {
		s.logger.Debug("socket.io close failed",
			slog.String("drive_id", s.driveID.String()),
			slog.Any("error", closeErr),
		)
	}
}
