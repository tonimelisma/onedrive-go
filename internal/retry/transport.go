package retry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/perf"
)

// RetryTransport is an http.RoundTripper that wraps an inner transport with
// automatic retry on transient failures (network errors, 429, 5xx) for HTTP
// methods that are safe to replay at the transport boundary. It handles
// exponential backoff, Retry-After headers, optional shared 429 throttle
// coordination, and seekable body rewinding between attempts. It never starts
// a wait that would end after the request context's deadline (waitFits).
//
// The CLI's clients (internal/graphtransport) wrap their transport in a
// RetryTransport so the graph client never needs to know about retries. Sync
// callers use a raw transport: a failed request returns at once, and the engine
// classifies it and tries the work again later (R-6.8.7: workers never block
// on retry backoff).
type RetryTransport struct {
	// Inner is the underlying transport.
	Inner http.RoundTripper

	// Policy controls the retry loop: MaxAttempts, backoff base/max/multiplier.
	Policy Policy

	// Jitter is the source the policy's jitter is drawn from (Policy.Delay):
	// one per process, seeded at its start, so the waits of the transports
	// of one process spread; nil draws none.
	Jitter JitterSource

	// Logger for retry warnings. Must not be nil.
	Logger *slog.Logger

	// Sleep is a context-aware sleep function. Defaults to TimeSleep if nil.
	// Tests override this to avoid real delays.
	Sleep SleepFunc

	// ThrottleGate optionally coordinates Retry-After deadlines across
	// multiple transports that belong to the same caller scope.
	ThrottleGate *ThrottleGate

	// Notices optionally shares the "can't reach OneDrive" and long-wait
	// announcements across every transport of one process, so an outage is
	// announced once rather than once per in-flight request. When nil, the
	// transport uses its own private notices.
	Notices *Notices

	// throttleMu guards throttledUntil, the local transport-scoped throttle
	// deadline used when no shared gate is injected.
	throttleMu     sync.Mutex
	throttledUntil time.Time

	// localNotices backs Notices when the caller injected none.
	localNotices Notices
}

// ThrottledError is what a request gets in place of being sent when an earlier
// 429 told the transport's scope to wait until Until and Until is after the
// request's own deadline: waiting would only end in the deadline's error,
// later. It carries no response because OneDrive was not asked.
type ThrottledError struct {
	Until time.Time
	// SentBefore says an earlier attempt of the request did leave, so what it
	// asked for may have happened.
	SentBefore bool
}

func (e *ThrottledError) Error() string {
	return "retry: OneDrive is limiting requests until " + e.Until.Format(time.RFC3339) +
		", after this request's deadline; not sent"
}

type logTargetKey struct{}

type backoffObserverKey struct{}

type replaySafeKey struct{}

// WithReplaySafe returns a context whose requests the transport may resend
// although their method is not safe to replay in general (POST, PATCH). Only
// an operation whose second application cannot change what the first did
// may use it: a create with conflictBehavior=fail is one, because a replay
// after a first attempt that did commit answers 409 and changes nothing, and
// its callers take that 409 as "the name is taken" and look (R-6.8.21). A
// 503 does not say whether the create committed, so without the marker a
// single transient answer failed the command (live, e2e
// TestE2E_Sync_UploadOnlyDefersRemoteOnlyChanges).
func WithReplaySafe(ctx context.Context) context.Context {
	return context.WithValue(ctx, replaySafeKey{}, true)
}

// WithBackoffObserver returns a context whose requests call observe before
// every retry or throttle wait. A transfer's stall watchdog uses it to stop
// counting while the transport deliberately waits: a Retry-After longer than
// the stall timeout is not a stalled transfer.
func WithBackoffObserver(ctx context.Context, observe func()) context.Context {
	if observe == nil {
		return ctx
	}

	return context.WithValue(ctx, backoffObserverKey{}, observe)
}

// sleepObserved notifies the request's backoff observer, then sleeps.
func sleepObserved(req *http.Request, sleepFn SleepFunc, d time.Duration) error {
	if observe, ok := req.Context().Value(backoffObserverKey{}).(func()); ok {
		observe()
	}

	return sleepFn(req.Context(), d)
}

// WithRequestLogTarget returns req carrying target as the name the transport
// logs for it in place of its URL, which for a pre-authenticated request is a
// credential. An empty target leaves req as it is.
func WithRequestLogTarget(req *http.Request, target string) *http.Request {
	if target == "" {
		return req
	}

	return req.WithContext(context.WithValue(req.Context(), logTargetKey{}, target))
}

// RoundTrip executes the HTTP request with automatic retry on transient
// failures. Implements http.RoundTripper. Thread-safe.
func (rt *RetryTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	sleepFn := rt.Sleep
	if sleepFn == nil {
		sleepFn = TimeSleep
	}

	// waited is the time this request has already waited for.
	var waited time.Time
	for try := (tries{}); ; try.sent++ {
		// A deadline another request's 429 set holds every send, a retry too.
		if err := rt.waitForThrottle(req, sleepFn, waited); err != nil {
			var throttled *ThrottledError
			if errors.As(err, &throttled) {
				throttled.SentBefore = try.sent > 0
			}

			return nil, err
		}

		// Rewind seekable bodies so retries send the full payload.
		// Skipped on the first attempt (nothing to rewind).
		if try.sent > 0 {
			if err := rewindBody(req); err != nil {
				return nil, err
			}

			// Annotate retried requests so servers can distinguish them.
			req.Header.Set("X-Retry-Count", strconv.Itoa(try.sent))
		}

		resp, err := rt.Inner.RoundTrip(req)
		if err != nil {
			retryRequest, finalErr := rt.handleNetworkError(req, err, try, sleepFn)
			if retryRequest {
				try.failed++
				continue
			}

			return nil, finalErr
		}

		// Any HTTP response proves OneDrive is reachable again, which ends the
		// outage the next network failure would otherwise stay silent about.
		rt.notices().markReachable()

		wait, finalResp := rt.handleResponse(req, resp, try)
		if finalResp != nil {
			return finalResp, nil
		}
		waited = time.Now().Add(wait.length)
		if err := sleepObserved(req, sleepFn, wait.length); err != nil {
			return nil, backoffInterrupted(req, err)
		}
		if wait.told {
			try.throttledFor += wait.length
		} else {
			try.failed++
		}
	}
}

// tries is what one request has been through so far.
type tries struct {
	// sent counts the times it was sent, failed those that use up
	// Policy.MaxAttempts.
	sent, failed int
	// throttledFor is how long it waited because a 429 told it to.
	throttledFor time.Duration
}

// throttlePatience is how long a request goes on waiting as 429s tell it to
// before they use up its attempts. A 429 that names its wait refuses the
// client's pace, not the request: many workers wake at once when the wait
// ends, and one that lost that race six times gave up on a file OneDrive would
// have taken a minute later.
const throttlePatience = 30 * time.Minute

// retryLogPrecision rounds Debug-logged backoff delays to what a person can read.
const retryLogPrecision = 100 * time.Millisecond

// LongWaitThreshold is the shortest rate-limit or backoff wait announced at
// Warn. Shorter waits stay at Debug: they pass before a person would wonder
// why the command went quiet.
const LongWaitThreshold = 10 * time.Second

// retriesLeft reports whether a request whose attempts failed that many times
// before the one just made may be sent again. Policy.MaxAttempts counts every
// attempt, the first included.
func (rt *RetryTransport) retriesLeft(failed int) bool {
	return failed+1 < rt.Policy.MaxAttempts
}

// waitFits reports whether a wait of d, starting now, ends before the request
// context's deadline; a context without a deadline always has the time. It is
// the one rule for every wait the transport would start: a Retry-After, the
// backoff ladder and the throttle deadline. No attempt can follow a wait that
// outlasts the deadline, so instead of sleeping into the deadline's error the
// transport returns what it already has, as when the attempts are used up
// (R-6.8.8). A wait that does not fit is recorded at Debug and never
// announced.
func (rt *RetryTransport) waitFits(req *http.Request, d time.Duration, waitingFor string) bool {
	deadline, hasDeadline := req.Context().Deadline()
	if !hasDeadline || time.Now().Add(d).Before(deadline) {
		return true
	}

	rt.Logger.Debug("not waiting past the request's deadline",
		slog.String("method", req.Method),
		slog.String("url", RequestLogTarget(req)),
		slog.String("waiting_for", waitingFor),
		slog.Duration("wait", d.Round(retryLogPrecision)),
		slog.Duration("deadline_in", time.Until(deadline).Round(retryLogPrecision)),
	)

	return false
}

func (rt *RetryTransport) notices() *Notices {
	if rt.Notices != nil {
		return rt.Notices
	}

	return &rt.localNotices
}

func (rt *RetryTransport) handleNetworkError(req *http.Request, err error, try tries, sleepFn SleepFunc) (bool, error) {
	if req.Context().Err() != nil {
		// context.Cause keeps why the request was canceled (a stalled
		// transfer is not a shutdown).
		return false, fmt.Errorf("request canceled: %w", context.Cause(req.Context()))
	}
	if !rt.resendable(req, slog.Any("error", err)) {
		return false, err
	}

	logTarget := RequestLogTarget(req)
	if !rt.retriesLeft(try.failed) {
		// Debug only: the error is returned and the command reports it once,
		// in plain words ("can't reach OneDrive ..."). Logging it here as
		// well printed the same failure twice.
		rt.Logger.Debug("OneDrive still unreachable, giving up",
			slog.String("method", req.Method),
			slog.String("url", logTarget),
			slog.Int("attempts", try.sent+1),
			slog.Any("error", err),
		)

		return false, err
	}

	backoff := rt.Policy.Delay(try.failed, rt.Jitter)
	if !rt.waitFits(req, backoff, "network error backoff") {
		return false, err
	}
	if collector := perf.FromContext(req.Context()); collector != nil {
		collector.RecordHTTPRetry(backoff)
	}

	rt.Logger.Debug("retrying after network error",
		slog.String("method", req.Method),
		slog.String("url", logTarget),
		slog.Int("attempt", try.sent+1),
		slog.Int("max_attempts", rt.Policy.MaxAttempts),
		slog.Duration("retry_in", backoff.Round(retryLogPrecision)),
		slog.Any("error", err),
	)

	// A single blip retries silently (R-6.6.8). Once a second consecutive
	// attempt has failed too, the outage is announced once per process, not
	// once per request: concurrent workers share the notice, and it re-arms
	// only after some request gets a response again.
	if try.failed >= 1 && rt.notices().claimUnreachable() {
		rt.Logger.Warn("can't reach OneDrive, retrying",
			slog.String("retry_in", humanunit.Duration(backoff, humanunit.Wait)),
			slog.Int("attempt", try.sent+1),
			slog.Int("max_attempts", rt.Policy.MaxAttempts),
			slog.Any("error", err),
		)
	}

	if sleepErr := sleepObserved(req, sleepFn, backoff); sleepErr != nil {
		return false, backoffInterrupted(req, sleepErr)
	}

	return true, nil
}

// retryWait is how long a request waits before it is sent again.
type retryWait struct {
	length time.Duration
	// told says a 429 named the wait and it uses up no attempt.
	told bool
}

// handleResponse returns the answer the request ends with, or, when it is to
// be sent again, no answer and the wait before that.
func (rt *RetryTransport) handleResponse(
	req *http.Request, resp *http.Response, try tries,
) (retryWait, *http.Response) {
	// --- 2xx success ---
	if resp.StatusCode >= http.StatusOK && resp.StatusCode < http.StatusMultipleChoices {
		rt.notices().markSucceeded()
		return retryWait{}, resp
	}

	// --- Non-retryable status (4xx except 408/429, 507) → return as-is ---
	if !isRetryable(resp.StatusCode) {
		return retryWait{}, resp
	}
	rt.recordThrottle(resp)
	if !rt.resendable(req, slog.Int("status", resp.StatusCode)) {
		return retryWait{}, resp
	}

	// Retryable but exhausted — terminal failure (R-6.6.8). Debug only: the
	// response is returned, the caller turns it into an error, and the
	// command reports that once.
	wait := rt.retryBackoff(resp, try)
	if !wait.told && !rt.retriesLeft(try.failed) {
		rt.Logger.Debug("request failed after all retries",
			slog.String("method", req.Method),
			slog.String("url", RequestLogTarget(req)),
			slog.Int("attempts", try.sent+1),
			slog.Int("status", resp.StatusCode),
		)
		return retryWait{}, resp
	}

	// --- Retryable status → extract backoff, close body unread, retry ---
	backoff := wait.length
	if !rt.waitFits(req, backoff, "retryable status "+strconv.Itoa(resp.StatusCode)) {
		// The answer goes back with its body unread, as when the attempts
		// are used up.
		return retryWait{}, resp
	}
	if collector := perf.FromContext(req.Context()); collector != nil {
		collector.RecordHTTPRetry(backoff)
	}

	// The answer being retried is closed unread. Reading it would wait on a
	// body that stops after its headers with no bound but the request's
	// context: the caller's bound on a body's silence applies only to the
	// answers that reach it. Over HTTP/2 the close resets only the answer's
	// stream; over HTTP/1 it costs the connection, which a retry after a
	// backoff can afford. A close failure is not terminal for the retry.
	logTarget := RequestLogTarget(req)
	if closeErr := resp.Body.Close(); closeErr != nil {
		rt.Logger.Debug("closing a retried response body failed",
			slog.String("method", req.Method),
			slog.String("url", logTarget),
			slog.Int("status", resp.StatusCode),
			slog.Any("error", closeErr),
		)
	}

	rt.Logger.Debug("retrying after HTTP error",
		slog.String("method", req.Method),
		slog.String("url", logTarget),
		slog.Int("status", resp.StatusCode),
		slog.Int("attempt", try.sent+1),
		slog.Int("max_attempts", rt.Policy.MaxAttempts),
		slog.String("retry_after", resp.Header.Get("Retry-After")),
		slog.Duration("backoff", backoff),
	)

	rt.announceLongWait(resp.StatusCode, backoff)

	return wait, nil
}

// backoffInterrupted reports a wait that ended early. It wraps the request
// context's own error when that is the cause, so the text reads "request
// canceled during backoff: context canceled" instead of stacking the sleep
// helper's wrapper on top.
func backoffInterrupted(req *http.Request, sleepErr error) error {
	if req.Context().Err() != nil {
		return fmt.Errorf("request canceled during backoff: %w", context.Cause(req.Context()))
	}

	return fmt.Errorf("request canceled during backoff: %w", sleepErr)
}

// resendable reports whether a retryable failure of req may be retried by
// sending req again. A refusal is recorded at Debug with outcome, the failure
// that is then final.
func (rt *RetryTransport) resendable(req *http.Request, outcome slog.Attr) bool {
	var reason string
	switch {
	case !retryableRequest(req):
		reason = "a second send could apply the change twice"
	case !requestBodyReplayable(req):
		reason = "the request body cannot be read again"
	default:
		return true
	}

	rt.Logger.Debug("not retrying the request",
		slog.String("method", req.Method),
		slog.String("url", RequestLogTarget(req)),
		slog.String("reason", reason),
		outcome,
	)

	return false
}

// retryableRequest reports whether the transport may resend req: its method
// is safe to replay, or its context says the operation is (WithReplaySafe).
func retryableRequest(req *http.Request) bool {
	if replaySafe, ok := req.Context().Value(replaySafeKey{}).(bool); ok && replaySafe {
		return true
	}

	return retryableRequestMethod(req.Method)
}

func retryableRequestMethod(method string) bool {
	switch method {
	case http.MethodGet,
		http.MethodHead,
		http.MethodOptions,
		http.MethodTrace,
		http.MethodPut,
		http.MethodDelete:
		return true
	default:
		return false
	}
}

// announceLongWait says once per throttling episode that a retry wait is
// long enough for a person to notice the silence (R-6.6.8). Short waits stay
// at Debug through the per-attempt record above.
func (rt *RetryTransport) announceLongWait(status int, wait time.Duration) {
	if wait < LongWaitThreshold || !rt.notices().claimLongWait() {
		return
	}

	msg := "OneDrive is busy, waiting before retrying"
	if status == http.StatusTooManyRequests {
		msg = "OneDrive is limiting requests, waiting before retrying"
	}

	rt.Logger.Warn(msg, slog.String("retry_in", humanunit.Duration(wait, humanunit.Wait)))
}

// waitForThrottle blocks until the active throttle deadline passes, also one
// set while it waits; waited is a time the request has waited for already. It
// is called before every send, to enforce 429 Retry-After across this transport
// or an injected caller-owned gate. A throttle deadline after the request's
// own deadline is not waited for: the request is not sent and gets a
// *ThrottledError.
func (rt *RetryTransport) waitForThrottle(req *http.Request, sleepFn SleepFunc, waited time.Time) error {
	for {
		throttledUntil := rt.throttleDeadline()
		delay := time.Until(throttledUntil)
		if delay <= 0 || !throttledUntil.After(waited) {
			return nil
		}
		if !rt.waitFits(req, delay, "throttle deadline") {
			return &ThrottledError{Until: throttledUntil}
		}

		rt.Logger.Debug("waiting for an earlier rate limit to end",
			slog.String("method", req.Method),
			slog.String("url", RequestLogTarget(req)),
			slog.Duration("wait", delay.Round(retryLogPrecision)),
		)
		rt.announceLongWait(http.StatusTooManyRequests, delay)

		if err := sleepObserved(req, sleepFn, delay); err != nil {
			return backoffInterrupted(req, err)
		}
		waited = throttledUntil
	}
}

// retryBackoff returns the wait before a retryable response's request is sent
// again. A Retry-After takes precedence over the computed backoff: ignoring it
// risks extended throttling by the Graph API.
func (rt *RetryTransport) retryBackoff(resp *http.Response, try tries) retryWait {
	if ra := ResponseRetryAfter(resp, time.Now()); ra > 0 {
		return retryWait{
			length: ra,
			told:   resp.StatusCode == http.StatusTooManyRequests && try.throttledFor < throttlePatience,
		}
	}

	return retryWait{length: rt.Policy.Delay(try.failed, rt.Jitter)}
}

// recordThrottle sets the throttle deadline a 429 names, so that later
// requests wait for it, whether or not this one is sent again.
func (rt *RetryTransport) recordThrottle(resp *http.Response) {
	if resp.StatusCode != http.StatusTooManyRequests {
		return
	}
	now := time.Now()
	wait := ResponseRetryAfter(resp, now)
	if wait <= 0 {
		return
	}

	deadline := now.Add(wait)
	if rt.ThrottleGate != nil {
		rt.ThrottleGate.SetDeadline(deadline)
		return
	}

	rt.throttleMu.Lock()
	defer rt.throttleMu.Unlock()
	if deadline.After(rt.throttledUntil) {
		rt.throttledUntil = deadline
	}
}

// RequestLogTarget is the name a log record gives req: the target
// WithRequestLogTarget set, else its URL. A request whose URL is a credential
// must carry a target before anything logs it.
func RequestLogTarget(req *http.Request) string {
	target, ok := req.Context().Value(logTargetKey{}).(string)
	if ok && target != "" {
		return target
	}

	return req.URL.String()
}

// errBodyNotReplayable reports a retry that would have resent a request
// whose body was already consumed. requestBodyReplayable keeps such requests
// from reaching rewindBody, so this is a fail-safe, not a flow.
var errBodyNotReplayable = errors.New("retry: request body cannot be replayed")

// requestBodyReplayable reports whether a retry can resend the request's full
// body. A body without GetBody that is not seekable was consumed by the first
// attempt: resending it sends zero bytes, and a PUT of zero bytes to
// /content replaced the user's file online with an empty one and reported
// success. Such requests are returned to the caller after one
// attempt instead of being retried.
func requestBodyReplayable(req *http.Request) bool {
	if req.Body == nil || req.Body == http.NoBody || req.GetBody != nil {
		return true
	}

	_, seekable := req.Body.(io.Seeker)

	return seekable
}

// rewindBody resets the request body for retry. Prefers GetBody (set by
// http.NewRequest for bytes.Reader/Buffer/strings.Reader, and by callers for
// io.SectionReader bodies) which creates a fresh reader. Falls back to seeking
// a body that implements io.Seeker. Any other non-empty body cannot be
// replayed, and rewinding it is an error rather than a silent no-op.
func rewindBody(req *http.Request) error {
	if req.Body == nil || req.Body == http.NoBody {
		return nil
	}

	if req.GetBody != nil {
		body, err := req.GetBody()
		if err != nil {
			return fmt.Errorf("retry: getting fresh request body: %w", err)
		}

		req.Body = body

		return nil
	}

	seeker, ok := req.Body.(io.Seeker)
	if !ok {
		return errBodyNotReplayable
	}

	if _, err := seeker.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("retry: rewinding request body: %w", err)
	}

	return nil
}

// isRetryable reports whether the given HTTP status code should be retried:
// the retryable status set of docs/design/retry.md.
func isRetryable(code int) bool {
	switch code {
	case http.StatusRequestTimeout, // 408
		http.StatusTooManyRequests,     // 429
		http.StatusInternalServerError, // 500
		http.StatusBadGateway,          // 502
		http.StatusServiceUnavailable,  // 503
		http.StatusGatewayTimeout:      // 504
		return true
	default:
		// 509 Bandwidth Limit Exceeded (SharePoint).
		const statusBandwidthExceeded = 509
		return code == statusBandwidthExceeded
	}
}

// throttleDeadline is the deadline the transport's requests wait for: the
// injected gate's, or its own when no gate is injected.
func (rt *RetryTransport) throttleDeadline() time.Time {
	if rt.ThrottleGate != nil {
		return rt.ThrottleGate.Deadline()
	}

	rt.throttleMu.Lock()
	defer rt.throttleMu.Unlock()

	return rt.throttledUntil
}
