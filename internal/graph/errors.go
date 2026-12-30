// Package graph is the client for the Microsoft Graph API: authentication,
// request construction, Graph quirk normalization and error classification.
// Generic retry and throttle coordination belong to the HTTP transport
// (internal/retry), not to this package.
package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/tokenfile"
)

// Sentinel errors for HTTP status code classification.
// Use errors.Is(err, graph.ErrNotFound) to check.
var (
	ErrBadRequest          = errors.New("graph: bad request")
	ErrUnauthorized        = errors.New("graph: unauthorized")
	ErrForbidden           = errors.New("graph: forbidden")
	ErrNotFound            = errors.New("graph: not found")
	ErrConflict            = errors.New("graph: conflict")
	ErrGone                = errors.New("graph: resource gone")
	ErrPreconditionFailed  = errors.New("graph: precondition failed")
	ErrThrottled           = errors.New("graph: throttled")
	ErrLocked              = errors.New("graph: resource locked")
	ErrMethodNotAllowed    = errors.New("graph: method not allowed")
	ErrRangeNotSatisfiable = errors.New("graph: range not satisfiable")
	ErrServerError         = errors.New("graph: server error")
	ErrNotLoggedIn         = errors.New("graph: not logged in")
	// ErrLoginExpired marks a saved refresh token Microsoft no longer accepts
	// (OAuth invalid_grant: expired after inactivity, revoked, or password
	// changed). It always travels together with ErrUnauthorized.
	ErrLoginExpired = errors.New("graph: saved login expired")
	// ErrLoginDeclined marks an interactive sign-in the user canceled or
	// declined (OAuth access_denied / authorization_declined). Its text is
	// the user-facing message; the raw OAuth detail is logged at Debug.
	ErrLoginDeclined = errors.New("sign-in was canceled or declined")
	// ErrLoginCodeExpired marks a device-code sign-in whose code expired
	// before the user entered it (OAuth expired_token).
	ErrLoginCodeExpired = errors.New("the sign-in code expired before it was entered")
	// ErrLoginInteractionRequired marks Microsoft requiring an interactive
	// sign-in: multi-factor authentication or a sign-in policy
	// (interaction_required, AADSTS50076, AADSTS50079). A silent refresh
	// cannot satisfy it, so during sync it travels with ErrUnauthorized.
	ErrLoginInteractionRequired = errors.New("a new interactive sign-in is required")
	// ErrLoginAppNotAllowed marks the account or its organization not
	// allowing this app to access OneDrive (AADSTS65001 consent not granted,
	// AADSTS65005 the app's requested access is not allowed).
	ErrLoginAppNotAllowed = errors.New("this account or its organization has not allowed onedrive-go to access OneDrive")
	// ErrLoginConsumerNotEnabled marks a personal Microsoft account signing
	// in to an app registration that accepts only work or school accounts
	// ("not enabled for consumers").
	ErrLoginConsumerNotEnabled = errors.New("this app registration does not accept personal Microsoft accounts")

	// ErrAuthTransient marks a 401 that a just-refreshed, valid token still
	// got, with a body that names a server-side authentication fault: "Unable
	// to initialize RPS" or generalException (RCL-114, MS-198). The account is
	// fine (Microsoft just issued that token), so it is a transient outage,
	// never "sign-in required": treating it as fatal made the watch daemon
	// exit on a server blip.
	ErrAuthTransient = errors.New("graph: OneDrive could not check the sign-in (temporary)")

	// ErrPreAuthURLRejected marks a 401 from a pre-authenticated
	// upload or download URL. Those URLs carry their own short-lived
	// credential; a rejection means that URL expired or was revoked, not that
	// the account's sign-in did, so callers refetch the URL (or fail the one
	// file) instead of stopping the run.
	ErrPreAuthURLRejected = errors.New("graph: pre-authenticated URL rejected")

	// ErrMalwareDetected marks content OneDrive's scan flagged as malware: the
	// item carries the malware facet, or a download answered 403
	// malwareDetected or with an X-Virus-Infected header. OneDrive will not
	// serve it, so retrying cannot help, and it is not a permission problem.
	ErrMalwareDetected = errors.New("graph: OneDrive flagged this file as malware and will not download it")

	// ErrTimestampOutOfRange marks a fileSystemInfo timestamp OneDrive does
	// not accept. Personal refuses anything before 1900-01-01T00:00:00Z with a
	// misleading 404 itemNotFound (live probe L-26, 2026-10-25); the client
	// re-labels that 404 so nothing downstream reads it as "the item is gone"
	// and forgets a live item.
	ErrTimestampOutOfRange = errors.New("graph: modification time out of OneDrive's range")

	// ErrProviderReadOnly marks a Microsoft-side read-only window: the service
	// answers, authentication is valid, and the account is fine, but the
	// backing store will not serve the request. It is reported as an outer
	// accessDenied with an inner serviceReadOnly, which is indistinguishable
	// from an ordinary permission failure unless the inner code is inspected.
	//
	// It is deliberately separate from ErrForbidden. Forbidden means "this
	// identity may not do that" and is a stable answer; a read-only window is a
	// temporary property of the service that no client action changes.
	ErrProviderReadOnly = errors.New("graph: provider is in a read-only window")

	// ErrCreateOutcomeUnknown marks a file create that ended without an answer
	// naming its item: no response, a 5xx or 408, a context that ended while
	// the request was out, or a success whose item could not be read. The
	// empty file may exist on OneDrive, or may still appear there. A definite
	// refusal (any other 4xx, 409 and 429 included) never carries it, and
	// neither does a create that never left the client. Sync keeps its create
	// intent on it, so the empty file is recognized as its own (R-5.6.15).
	ErrCreateOutcomeUnknown = errors.New("graph: create outcome unknown")
)

// aadOutcomeError maps an Azure AD / OAuth outcome (the OAuth error code and
// its AADSTS description) to a plain sentinel, or returns nil when the
// outcome is not one the user can act on in plain words. It is the one table
// shared by the device-code, browser and refresh paths, so the same
// AADSTS answer reads the same way wherever it arrives.
func aadOutcomeError(code, description string) error {
	lowerCode := strings.ToLower(code)
	desc := strings.ToUpper(description)

	switch {
	case lowerCode == "interaction_required",
		strings.Contains(desc, "AADSTS50076"),
		strings.Contains(desc, "AADSTS50079"):
		return ErrLoginInteractionRequired
	case strings.Contains(desc, "AADSTS65001"), strings.Contains(desc, "AADSTS65005"):
		return ErrLoginAppNotAllowed
	case strings.Contains(strings.ToLower(description), "not enabled for consumers"):
		return ErrLoginConsumerNotEnabled
	default:
		return nil
	}
}

// graphCodeServiceReadOnly is the inner Graph code for a backend read-only
// window.
const graphCodeServiceReadOnly = "serviceReadOnly"

// graphCodeMalwareDetected is the Graph code for content OneDrive's scan
// flagged; headerVirusInfected is the SharePoint download header for it.
const (
	graphCodeMalwareDetected = "malwareDetected"
	headerVirusInfected      = "X-Virus-Infected"
)

// earliestFileSystemYear is the first year OneDrive Personal accepts in a
// fileSystemInfo timestamp (live probe L-26): 1899-12-31T23:59:59Z returns
// 404, 1900-01-01T00:00:00Z is stored.
const earliestFileSystemYear = 1900

// EarliestFileSystemTime is the earliest fileSystemInfo timestamp OneDrive
// accepts.
func EarliestFileSystemTime() time.Time {
	return time.Date(earliestFileSystemYear, time.January, 1, 0, 0, 0, 0, time.UTC)
}

// relabelTimestampRangeError turns the 404 itemNotFound OneDrive returns for a
// pre-1900 fileSystemInfo timestamp into ErrTimestampOutOfRange, keeping the
// status, request ID and body for diagnosis. Any other error is unchanged.
func relabelTimestampRangeError(err error, sent time.Time) error {
	if !sent.Before(EarliestFileSystemTime()) || !errors.Is(err, ErrNotFound) {
		return err
	}

	var graphErr *GraphError
	if !errors.As(err, &graphErr) {
		return fmt.Errorf("%w (sent %s): %w", ErrTimestampOutOfRange, sent.UTC().Format(time.RFC3339), err)
	}

	relabeled := *graphErr
	relabeled.Err = ErrTimestampOutOfRange
	relabeled.Message = fmt.Sprintf("modification time %s is before %s, which OneDrive does not accept (it answers %q)",
		sent.UTC().Format(time.RFC3339), EarliestFileSystemTime().Format(time.RFC3339), graphErr.Message)

	return &relabeled
}

// GraphError wraps a sentinel error with HTTP status code, request ID,
// and the API error message body for debugging.
type GraphError struct {
	StatusCode int
	RequestID  string
	// Code and InnerCodes are the answer's error code chain, outermost first.
	// They come from the server like Message, and like it are
	// sanitized when the error is built.
	Code       string
	InnerCodes []string
	// Message is the answer's error.message, or the whole body when the
	// answer has none: a body without a Graph error object, or an error
	// object without a message.
	Message string
	Err     error // sentinel, for errors.Is()
	// RetryAfter is the server-mandated wait duration from the Retry-After
	// header on 429/503 responses, read by retry.ResponseRetryAfter (seconds
	// or HTTP-date). Zero when absent or unusable. The engine uses this for
	// scope-based backoff instead of computing its own delay.
	RetryAfter time.Duration
	// AgsDiagnostic is the X-Ms-Ags-Diagnostic response header: the Graph
	// gateway's routing record (server, data center). Microsoft support asks
	// for it next to the request ID when an outage or throttle is escalated.
	AgsDiagnostic string
}

// QuirkRetryAttempt records the observable evidence from one retryable Graph
// quirk attempt. It is attached to QuirkRetryError so callers can log or report
// the exact request IDs and Graph codes that exhausted the bounded quirk budget.
type QuirkRetryAttempt struct {
	Attempt       int    `json:"attempt"`
	StatusCode    int    `json:"statusCode,omitempty"`
	GraphCode     string `json:"graphCode,omitempty"`
	RequestID     string `json:"requestId,omitempty"`
	AgsDiagnostic string `json:"agsDiagnostic,omitempty"`
}

// QuirkEvidence is the narrow reusable projection of bounded documented-quirk
// retry evidence. It intentionally carries facts only; behavior and unwrapping
// remain on QuirkRetryError.
type QuirkEvidence struct {
	Quirk    string              `json:"quirk"`
	Attempts []QuirkRetryAttempt `json:"attempts,omitempty"`
}

// QuirkRetryError wraps the terminal error returned after a bounded documented
// Graph quirk retry budget is exhausted. It preserves the original cause for
// errors.Is / errors.As while exposing the retry evidence for callers that need
// richer degraded-mode logging or incident reporting.
type QuirkRetryError struct {
	Quirk    string              `json:"quirk"`
	Attempts []QuirkRetryAttempt `json:"attempts,omitempty"`
	Err      error               `json:"-"`
}

// Error says, in plain words, what OneDrive kept doing. The quirk name is
// not part of the text: it is on Quirk (and the QuirkLogKey log field) for
// anything that needs to recognize the quirk.
func (e *QuirkRetryError) Error() string {
	if e == nil {
		return "<nil>"
	}

	text := fmt.Sprintf("graph: OneDrive %s, even after %d tries", quirkSymptom(e.Quirk), len(e.Attempts))
	if e.Err == nil {
		return text
	}

	return text + ": " + e.Err.Error()
}

// quirkSymptom describes what a documented quirk looks like from outside.
func quirkSymptom(quirk string) string {
	switch quirk {
	case QuirkDrivesTokenPropagation:
		return "did not yet accept the new sign-in"
	case QuirkCopyDestinationTransient404:
		return "kept reporting the copy's destination folder as missing"
	case QuirkCreateInNewFolder:
		return "kept reporting the new item's folder as missing or just changed"
	case QuirkSimpleUploadMtimeTransient404:
		return "kept reporting the just-uploaded file as missing while setting its modified time"
	case QuirkDownloadMetadataTransient404:
		return "kept reporting the file as missing when starting the download"
	case QuirkRootChildrenTransient404:
		return "kept reporting the drive's top folder as missing"
	default:
		return "kept failing with a known temporary error"
	}
}

func (e *QuirkRetryError) Unwrap() error {
	if e == nil {
		return nil
	}

	return e.Err
}

// ExtractQuirkEvidence projects structured retry evidence from a wrapped
// QuirkRetryError without asking callers to depend on the behavior-bearing
// error type directly.
func ExtractQuirkEvidence(err error) (QuirkEvidence, bool) {
	var quirkErr *QuirkRetryError
	if !errors.As(err, &quirkErr) || quirkErr == nil {
		return QuirkEvidence{}, false
	}

	return QuirkEvidence{
		Quirk:    quirkErr.Quirk,
		Attempts: append([]QuirkRetryAttempt(nil), quirkErr.Attempts...),
	}, true
}

// maxErrorTextCodeBytes bounds the code in an error's text. The code on the
// error itself is not cut.
const maxErrorTextCodeBytes = 128

// Error is the answer in one line: the status, the most specific code when
// the answer named one (as errorTextCode prints it), the request ID when it
// carried one, and the message. buildGraphError uses the whole body as the
// message when the answer has no error.message, so a text without a code does
// not say whether the body was a Graph error object; the debug record of the
// answer (logFailedAnswer) does.
func (e *GraphError) Error() string {
	head := fmt.Sprintf("graph: HTTP %d", e.StatusCode)
	if code := e.MostSpecificCode(); code != "" {
		head += " " + errorTextCode(code)
	}

	if e.RequestID != "" {
		return fmt.Sprintf("%s (request-id: %s): %s", head, e.RequestID, e.Message)
	}

	return head + ": " + e.Message
}

// errorTextCode is code as an error's text prints it: cut to
// maxErrorTextCodeBytes, then quoted (%q) when it holds any byte but an ASCII
// letter, a digit, '_', '.' or '-', so a code the server sent can neither
// break the line nor read as the text's own separators. Every code the client
// compares is plain, and prints as it came.
func errorTextCode(code string) string {
	if len(code) > maxErrorTextCodeBytes {
		code = code[:maxErrorTextCodeBytes]
	}

	for i := range len(code) {
		if !isPlainCodeByte(code[i]) {
			return fmt.Sprintf("%q", code)
		}
	}

	return code
}

// isPlainCodeByte reports whether b may stand unquoted in an error's text.
func isPlainCodeByte(b byte) bool {
	switch {
	case b >= 'a' && b <= 'z', b >= 'A' && b <= 'Z', b >= '0' && b <= '9':
		return true
	default:
		return b == '_' || b == '.' || b == '-'
	}
}

func (e *GraphError) Unwrap() error {
	return e.Err
}

// Is recognizes ErrProviderReadOnly from the inner Graph code so callers can
// branch on provider unavailability without string-matching codes themselves.
// Returning false for other targets lets Unwrap continue to the transport
// sentinel.
func (e *GraphError) Is(target error) bool {
	if errors.Is(target, ErrProviderReadOnly) {
		return e.HasCode(graphCodeServiceReadOnly)
	}

	return false
}

// Graph codes and message fragments that identify a full OneDrive or a
// refused operation regardless of the HTTP status they arrive under.
const (
	graphCodeQuotaLimitReached    = "quotaLimitReached"
	graphCodeInsufficientStorage  = "insufficientStorage"
	graphCodeNotSupported         = "notSupported"
	graphMessageInsufficientSpace = "insufficient space"
)

// IsQuotaExhausted reports whether err is OneDrive saying the drive is full.
// 507 is the documented answer, but OneDrive also reports a full drive as 403
// quotaLimitReached and (on Business) as 500 "Insufficient Space Available",
// so the most specific code and message are checked before the status.
func IsQuotaExhausted(err error) bool {
	var graphErr *GraphError
	if !errors.As(err, &graphErr) {
		return false
	}

	return graphErr.StatusCode == http.StatusInsufficientStorage ||
		graphErr.HasCode(graphCodeQuotaLimitReached) ||
		graphErr.HasCode(graphCodeInsufficientStorage) ||
		strings.Contains(strings.ToLower(graphErr.Message), graphMessageInsufficientSpace)
}

// IsNotSupported reports whether err is OneDrive refusing an operation it
// does not implement for this item: 501, 505, or a notSupported code under
// any status. It is a stable answer about one request, never an outage.
func IsNotSupported(err error) bool {
	var graphErr *GraphError
	if !errors.As(err, &graphErr) {
		return false
	}

	return graphErr.StatusCode == http.StatusNotImplemented ||
		graphErr.StatusCode == http.StatusHTTPVersionNotSupported ||
		graphErr.HasCode(graphCodeNotSupported)
}

// MostSpecificCode returns the innermost non-empty code of the answer's error
// chain, or the outer code when no inner error names one.
func (e *GraphError) MostSpecificCode() string {
	return mostSpecificCode(e.Code, e.InnerCodes)
}

// HasCode reports whether the outer code or any inner code is code, ignoring
// case.
func (e *GraphError) HasCode(code string) bool {
	if strings.EqualFold(e.Code, code) {
		return true
	}

	for i := range e.InnerCodes {
		if strings.EqualFold(e.InnerCodes[i], code) {
			return true
		}
	}

	return false
}

type graphErrorEnvelope struct {
	Error graphErrorNode `json:"error"`
}

type graphErrorNode struct {
	Code            string          `json:"code"`
	Message         string          `json:"message"`
	InnerError      json.RawMessage `json:"innerError"`
	InnerErrorLower json.RawMessage `json:"innererror"`
}

func mostSpecificCode(code string, innerCodes []string) string {
	for i := len(innerCodes) - 1; i >= 0; i-- {
		if innerCodes[i] != "" {
			return innerCodes[i]
		}
	}

	return code
}

// parseGraphErrorBody reads the error member of an answer's body. It returns
// empty values for a body that is not JSON or has no such member.
func parseGraphErrorBody(body []byte) (code, message string, innerCodes []string) {
	var envelope graphErrorEnvelope
	if err := json.Unmarshal(body, &envelope); err != nil {
		return "", "", nil
	}

	code = envelope.Error.Code
	message = envelope.Error.Message
	innerCodes = parseInnerErrorCodes(firstNonEmptyRawMessage(
		envelope.Error.InnerError,
		envelope.Error.InnerErrorLower,
	))

	return code, message, innerCodes
}

// What the body of a failed answer held, as the debug record of the failure
// names it.
const (
	// errorBodyGraphError is a Graph error object: an error member that names
	// a code, a message or an inner code.
	errorBodyGraphError = "graph_error"
	// errorBodyOther is any other body: plain text, HTML, other JSON.
	errorBodyOther = "other"
	// errorBodyEmpty is an answer with no body at all.
	errorBodyEmpty = "empty"
)

// errorBodyKind says which of errorBodyGraphError, errorBodyOther and
// errorBodyEmpty body is, so that an answer without a code reads as a fact of
// the answer and not as a gap in the log.
func errorBodyKind(body []byte) string {
	if len(body) == 0 {
		return errorBodyEmpty
	}

	code, message, innerCodes := parseGraphErrorBody(body)
	if code != "" || message != "" || len(innerCodes) > 0 {
		return errorBodyGraphError
	}

	return errorBodyOther
}

func parseInnerErrorCodes(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}

	var node graphErrorNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return nil
	}

	var codes []string
	if node.Code != "" {
		codes = append(codes, node.Code)
	}

	return append(codes, parseInnerErrorCodes(firstNonEmptyRawMessage(node.InnerError, node.InnerErrorLower))...)
}

func firstNonEmptyRawMessage(values ...json.RawMessage) json.RawMessage {
	for i := range values {
		if len(values[i]) > 0 {
			return values[i]
		}
	}

	return nil
}

// NotShownYet reports whether err, a read of an item a change just made or
// moved, can still turn into the item as OneDrive comes to show the change:
// nothing found, or answers for its path that disagree. Whatever waits for a
// change to be shown reads again on these errors and ends on every other.
func NotShownYet(err error) bool {
	return errors.Is(err, ErrNotFound) || errors.Is(err, ErrPathAnswersDisagree)
}

// ChangeNotReadBackError is a change OneDrive accepted without answering the
// item, which it then did not find when asked for it. That says nothing of
// anything the request named, such as the folder the item goes into, so it is
// not ErrNotFound and Answer is not in its chain.
type ChangeNotReadBackError struct {
	// Change names the change, and Answer is what the read answered.
	Change string
	Answer error
}

func (e *ChangeNotReadBackError) Error() string {
	return fmt.Sprintf("graph: OneDrive accepted a change (%s), but its item is not found when read back: %s", e.Change, e.Answer)
}

// readBackFailure is the failure err of reading back the item of a change that
// OneDrive accepted: a ChangeNotReadBackError when the item is not found.
func readBackFailure(change string, err error) error {
	if errors.Is(err, ErrNotFound) {
		return &ChangeNotReadBackError{Change: change, Answer: err}
	}

	return fmt.Errorf("graph: reading back item after %s: %w", change, err)
}

// classifyStatus maps an HTTP status code to a sentinel error.
// Returns nil for 2xx success codes.
func classifyStatus(code int) error {
	switch code {
	case http.StatusBadRequest:
		return ErrBadRequest
	case http.StatusUnauthorized:
		return ErrUnauthorized
	case http.StatusForbidden:
		return ErrForbidden
	case http.StatusNotFound:
		return ErrNotFound
	case http.StatusConflict:
		return ErrConflict
	case http.StatusGone:
		return ErrGone
	case http.StatusPreconditionFailed:
		return ErrPreconditionFailed
	case http.StatusTooManyRequests:
		return ErrThrottled
	case http.StatusMethodNotAllowed:
		return ErrMethodNotAllowed
	case http.StatusLocked:
		return ErrLocked
	case http.StatusRequestedRangeNotSatisfiable:
		return ErrRangeNotSatisfiable
	default:
		if code >= http.StatusInternalServerError {
			return ErrServerError
		}

		return nil
	}
}

// SignInReason names why err, a failed request, token refresh or load of the
// saved login, needs a new sign-in: there is no saved login, Microsoft expired
// or revoked it, OneDrive rejected a request made with it, or its file holds
// no login. It is empty for every other error, a file that cannot be read
// included, which signing in does not mend. Whoever asks whether an error is a
// sign-in to make asks this.
func SignInReason(err error) authstate.Reason {
	switch {
	case errors.Is(err, ErrNotLoggedIn):
		return authstate.ReasonMissingLogin
	case errors.Is(err, ErrLoginExpired): // always with ErrUnauthorized
		return authstate.ReasonSavedLoginExpired
	case errors.Is(err, ErrUnauthorized):
		return authstate.ReasonSyncAuthRejected
	case errors.Is(err, tokenfile.ErrInvalid):
		return authstate.ReasonInvalidSavedLogin
	default:
		return ""
	}
}
