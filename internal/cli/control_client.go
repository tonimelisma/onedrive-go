package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	synccontrol "github.com/tonimelisma/onedrive-go/internal/synccontrol"

	"github.com/tonimelisma/onedrive-go/internal/config"
)

const (
	controlClientTimeout        = 2 * time.Second
	controlCaptureTimeoutBuffer = 10 * time.Second
	// controlReloadClientMargin covers connecting and scheduling on top of
	// the owner's own waits.
	controlReloadClientMargin = 2 * time.Second
	// controlReloadClientTimeout outlasts every wait the watch owner may
	// spend before it answers a reload, so the client hears busy or
	// reload_in_progress instead of giving up first and guessing.
	controlReloadClientTimeout = synccontrol.LoopAcceptTimeout + synccontrol.ReloadAnswerTimeout +
		synccontrol.ReplyWriteTimeout + controlReloadClientMargin
	// controlConfirmClientTimeout outlasts every wait the watch owner may
	// spend before it answers a confirmation of held deletes: its loop taking
	// the request and naming the drive, then the drive's own loop taking it.
	controlConfirmClientTimeout = 2*synccontrol.LoopAcceptTimeout + synccontrol.ConfirmTakeTimeout +
		synccontrol.ReplyWriteTimeout + controlReloadClientMargin
)

type controlOwnerState string

const (
	controlOwnerStateWatchOwner      controlOwnerState = "watch_owner"
	controlOwnerStateOneShotOwner    controlOwnerState = "oneshot_owner"
	controlOwnerStateNoSocket        controlOwnerState = "no_socket"
	controlOwnerStatePathUnavailable controlOwnerState = "path_unavailable"
	controlOwnerStateProbeFailed     controlOwnerState = "probe_failed"
	// controlOwnerStateUnresponsive is an owner that holds the socket but did
	// not answer the status probe in time: it said busy, or the client's
	// deadline passed. Only a watch owner routes status through a loop that
	// can be busy; a one-shot owner answers status in the handler at once.
	controlOwnerStateUnresponsive controlOwnerState = "unresponsive"
)

// controlOwnerDidNotAnswer reports whether err means a live owner did not
// answer in time: it answered busy, or a deadline passed while it was
// working. Neither means the owner is gone.
func controlOwnerDidNotAnswer(err error) bool {
	var daemonErr *controlDaemonError
	if errors.As(err, &daemonErr) && daemonErr.code == synccontrol.ErrorBusy {
		return true
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded) {
		return true
	}

	// A read the transport timed out (a body cut short by the request's
	// deadline) need not name either sentinel.
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

type controlSocketClient struct {
	transport *http.Transport
	status    synccontrol.StatusResponse
	logger    *slog.Logger
}

type controlOwnerProbe struct {
	state  controlOwnerState
	client *controlSocketClient
}

// controlRequestError is a request to the running sync that failed, on the
// local control socket: commandErrorText words it as that, not as a failure to
// reach OneDrive.
type controlRequestError struct{ err error }

func (e *controlRequestError) Error() string { return e.err.Error() }

func (e *controlRequestError) Unwrap() error { return e.err }

// controlRequestFailed marks err, if there is one, as a controlRequestError.
func controlRequestFailed(err error) error {
	if err == nil {
		return nil
	}

	return &controlRequestError{err: err}
}

type controlDaemonError struct {
	code    synccontrol.ErrorCode
	message string
	// err is what went wrong reading an answer the client could not use
	// (controlResponseReadError), kept so a caller can branch on it; nil for
	// an error the owner itself answered.
	err error
}

func (e *controlDaemonError) Unwrap() error { return e.err }

func (e *controlDaemonError) Error() string {
	if e.code != "" && e.message != "" {
		return fmt.Sprintf("%s: %s", e.code, e.message)
	}
	if e.code != "" {
		return string(e.code)
	}
	return e.message
}

// probeControlOwner finds out whether a sync is running and which kind, and
// logs the answer.
func probeControlOwner(ctx context.Context, logger *slog.Logger) (controlOwnerProbe, error) {
	probe, err := askControlOwner(ctx, logger)
	attrs := []any{slog.String("state", string(probe.state))}
	if probe.client != nil {
		attrs = append(attrs, slog.Any("mounts", probe.client.status.Mounts))
	}
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
	}
	logger.Debug("looked for a running sync", attrs...)
	if probe.state == controlOwnerStatePathUnavailable {
		return probe, err
	}

	return probe, controlRequestFailed(err)
}

// askControlOwner asks whoever holds the control socket what it is.
func askControlOwner(ctx context.Context, logger *slog.Logger) (controlOwnerProbe, error) {
	socketPath, err := config.ControlSocketPath()
	if err != nil {
		return controlOwnerProbe{state: controlOwnerStatePathUnavailable}, fmt.Errorf("control socket path: %w", err)
	}
	transport := newControlSocketTransport(socketPath)
	client := &controlSocketClient{
		transport: transport,
		logger:    logger,
	}

	requestCtx, cancel := context.WithTimeout(ctx, controlClientTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, synccontrol.HTTPBaseURL+synccontrol.PathStatus, http.NoBody)
	if err != nil {
		return controlOwnerProbe{state: controlOwnerStateProbeFailed}, fmt.Errorf("build control status request: %w", err)
	}
	resp, err := client.transport.RoundTrip(req)
	if err != nil {
		if isControlSocketUnavailable(err) {
			return controlOwnerProbe{state: controlOwnerStateNoSocket}, nil
		}

		return controlOwnerProbe{state: probeFailureState(err)}, fmt.Errorf("send control status request: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		answerErr := readControlErrorResponse(resp)
		return controlOwnerProbe{state: probeFailureState(answerErr)},
			fmt.Errorf("unexpected control status response (%s): %w", resp.Status, answerErr)
	}
	var decoded synccontrol.StatusResponse
	decodeErr := json.NewDecoder(resp.Body).Decode(&decoded)
	if closeErr := resp.Body.Close(); closeErr != nil {
		return controlOwnerProbe{state: probeFailureState(closeErr)}, fmt.Errorf("close control status response: %w", closeErr)
	}
	if decodeErr != nil {
		return controlOwnerProbe{state: probeFailureState(decodeErr)}, fmt.Errorf("decode control status response: %w", decodeErr)
	}
	if decoded.OwnerMode == "" {
		return controlOwnerProbe{state: controlOwnerStateProbeFailed}, errors.New("decode control status response: missing owner mode")
	}

	client.status = decoded
	switch decoded.OwnerMode {
	case synccontrol.OwnerModeWatch:
		return controlOwnerProbe{
			state:  controlOwnerStateWatchOwner,
			client: client,
		}, nil
	case synccontrol.OwnerModeOneShot:
		return controlOwnerProbe{
			state:  controlOwnerStateOneShotOwner,
			client: client,
		}, nil
	default:
		return controlOwnerProbe{state: controlOwnerStateProbeFailed}, fmt.Errorf(
			"decode control status response: unknown owner mode %q",
			decoded.OwnerMode,
		)
	}
}

// probeFailureState classifies a status probe that reached a socket but got
// no usable answer: a live owner that did not answer in time, or a failure
// the probe cannot read further into.
func probeFailureState(err error) controlOwnerState {
	if controlOwnerDidNotAnswer(err) {
		return controlOwnerStateUnresponsive
	}

	return controlOwnerStateProbeFailed
}

func newControlSocketTransport(socketPath string) *http.Transport {
	return &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", socketPath)
		},
	}
}

func isControlSocketUnavailable(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED)
}

func isControlSocketGone(err error) bool {
	return isControlSocketUnavailable(err) ||
		errors.Is(err, io.EOF) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.EPIPE) ||
		errors.Is(err, syscall.ECONNRESET)
}

func (c *controlSocketClient) ownerMode() synccontrol.OwnerMode {
	return c.status.OwnerMode
}

// mounts is the set of mounts the running sync has, by mount ID.
func (c *controlSocketClient) mounts() map[string]struct{} {
	mounts := make(map[string]struct{}, len(c.status.Mounts))
	for _, mountID := range c.status.Mounts {
		mounts[mountID] = struct{}{}
	}

	return mounts
}

func (c *controlSocketClient) perfStatus(ctx context.Context) (synccontrol.PerfStatusResponse, error) {
	var response synccontrol.PerfStatusResponse
	if err := c.getJSON(ctx, synccontrol.PathPerfStatus, controlClientTimeout, &response); err != nil {
		return synccontrol.PerfStatusResponse{}, err
	}

	return response, nil
}

func (c *controlSocketClient) capturePerf(
	ctx context.Context,
	request synccontrol.PerfCaptureRequest,
) (synccontrol.PerfCaptureResponse, error) {
	timeout := time.Duration(request.DurationMS)*time.Millisecond + controlCaptureTimeoutBuffer
	if timeout < controlClientTimeout {
		timeout = controlClientTimeout
	}

	payload, encodeErr := encodeControlRequest(request)
	if encodeErr != nil {
		return synccontrol.PerfCaptureResponse{}, encodeErr
	}

	var response synccontrol.PerfCaptureResponse
	if err := c.postJSONInto(ctx, synccontrol.PathPerfCapture, payload, timeout, &response); err != nil {
		return synccontrol.PerfCaptureResponse{}, err
	}

	return response, nil
}

// reload asks a watch owner to apply the config on disk and returns how far
// it got: synccontrol.StatusReloaded when the change is applied, or
// synccontrol.StatusReloadInProgress when the owner took the reload but was
// still applying it when its answer was due. A busy owner and a reload the
// owner could not apply are errors (controlDaemonError).
func (c *controlSocketClient) reload(ctx context.Context) (synccontrol.Status, error) {
	var response synccontrol.MutationResponse
	if err := c.postJSONInto(ctx, synccontrol.PathReload, nil, controlReloadClientTimeout, &response); err != nil {
		return "", err
	}

	return response.Status, nil
}

// confirmDeletes asks a watch owner to apply the held set request names. A
// set the drive no longer holds, a drive that holds none and a busy owner are
// errors (controlDaemonError); nothing is confirmed then.
func (c *controlSocketClient) confirmDeletes(ctx context.Context, request synccontrol.ConfirmDeletesRequest) error {
	payload, encodeErr := encodeControlRequest(request)
	if encodeErr != nil {
		return encodeErr
	}

	var response synccontrol.MutationResponse
	return c.postJSONInto(ctx, synccontrol.PathConfirmDeletes, payload, controlConfirmClientTimeout, &response)
}

func (c *controlSocketClient) getJSON(ctx context.Context, path string, timeout time.Duration, target any) (err error) {
	started := time.Now()
	defer func() {
		c.logRequest(http.MethodGet, path, started, err)
		err = controlRequestFailed(err)
	}()

	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(requestCtx, http.MethodGet, synccontrol.HTTPBaseURL+path, http.NoBody)
	if err != nil {
		return fmt.Errorf("build control request: %w", err)
	}

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("send control request: %w", err)
	}

	return decodeControlJSONResponse(resp, target)
}

// postJSONInto posts payload, a body encodeControlRequest built or nil for
// none, and decodes the owner's answer into target.
func (c *controlSocketClient) postJSONInto(
	ctx context.Context,
	path string,
	payload []byte,
	timeout time.Duration,
	target any,
) (err error) {
	started := time.Now()
	defer func() {
		c.logRequest(http.MethodPost, path, started, err)
		err = controlRequestFailed(err)
	}()

	requestCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, synccontrol.HTTPBaseURL+path, bytes.NewReader(payload))
	if err != nil {
		return fmt.Errorf("build control request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return fmt.Errorf("send control request: %w", err)
	}

	return decodeControlJSONResponse(resp, target)
}

// logRequest records a request to the running sync once it was answered, or
// was not.
func (c *controlSocketClient) logRequest(method, path string, started time.Time, err error) {
	attrs := []any{
		slog.String("method", method),
		slog.String("path", path),
		slog.Int64("duration_ms", time.Since(started).Milliseconds()),
	}
	if err != nil {
		attrs = append(attrs, slog.Any("error", err))
	}
	c.logger.Debug("control request done", attrs...)
}

// readControlErrorResponse reads an owner's `{status, code, message}` error
// answer, closes the body, and returns it as a controlDaemonError. An answer
// that is not that shape is an internal_error carrying what went wrong.
func readControlErrorResponse(resp *http.Response) error {
	var decoded synccontrol.MutationResponse
	decodeErr := json.NewDecoder(resp.Body).Decode(&decoded)
	if err := controlResponseReadError(decodeErr, resp.Body.Close()); err != nil {
		return err
	}
	if decoded.Message == "" {
		decoded.Message = resp.Status
	}

	return &controlDaemonError{
		code:    decoded.Code,
		message: decoded.Message,
	}
}

func decodeControlJSONResponse(resp *http.Response, target any) error {
	if resp.StatusCode >= http.StatusBadRequest {
		return readControlErrorResponse(resp)
	}

	decodeErr := json.NewDecoder(resp.Body).Decode(target)

	return controlResponseReadError(decodeErr, resp.Body.Close())
}

// controlResponseReadError is the internal_error for an owner's answer that
// did not decode or whose body did not close, or nil when both went well. A
// decode failure names the close failure too when there is one, and every
// cause stays reachable with errors.Is and errors.As. A decode cut short by
// the request's deadline is not an internal error: the owner did not answer
// in time (controlOwnerDidNotAnswer), as when the deadline passes before the
// headers. The callers close the body themselves, where the bodyclose linter
// can see it.
func controlResponseReadError(decodeErr, closeErr error) error {
	if decodeErr != nil && controlOwnerDidNotAnswer(decodeErr) {
		if closeErr != nil {
			return fmt.Errorf("decode control response: %w (close: %w)", decodeErr, closeErr)
		}

		return fmt.Errorf("decode control response: %w", decodeErr)
	}

	var message string
	switch {
	case decodeErr != nil && closeErr != nil:
		message = fmt.Sprintf("decode control response: %v (close: %v)", decodeErr, closeErr)
	case decodeErr != nil:
		message = fmt.Sprintf("decode control response: %v", decodeErr)
	case closeErr != nil:
		message = fmt.Sprintf("close control response: %v", closeErr)
	default:
		return nil
	}

	return &controlDaemonError{
		code:    synccontrol.ErrorInternal,
		message: message,
		err:     errors.Join(decodeErr, closeErr),
	}
}
