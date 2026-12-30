package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/url"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/tonimelisma/onedrive-go/internal/synctree"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// presentedError carries a user-facing message while keeping the underlying
// error reachable through errors.Is/As, so classification (auth, network,
// shutdown) still works after a message has been composed for display.
type presentedError struct {
	message string
	err     error
}

func (e *presentedError) Error() string { return e.message }

func (e *presentedError) Unwrap() error { return e.err }

func newPresentedError(message string, err error) error {
	if message == "" {
		return err
	}

	return &presentedError{message: message, err: err}
}

// remoteOpError names the OneDrive path a command was working on when it
// failed, so main can say "/docs/a.txt was not found on OneDrive" instead of
// printing the whole wrapped chain. Error() keeps the familiar
// `<action> "<path>": <cause>` text for --verbose details and logs. The path
// is a OneDrive path or a shared item's ID (sharedTargetPrefix).
type remoteOpError struct {
	action string
	path   string
	err    error
}

func (e *remoteOpError) Error() string {
	return e.action + " " + strconv.Quote(e.path) + ": " + e.err.Error()
}

func (e *remoteOpError) Unwrap() error { return e.err }

func newRemoteOpError(action, remotePath string, err error) error {
	return &remoteOpError{action: action, path: remotePath, err: err}
}

// usageError marks a command-line mistake (unknown command or flag, wrong
// argument count, conflicting flags). main prints it with a pointer to --help
// and exits exitUsage (2), the conventional usage-error status.
type usageError struct {
	commandPath string
	err         error
}

func (e *usageError) Error() string { return e.err.Error() }

func (e *usageError) Unwrap() error { return e.err }

// networkErrorReason recognizes "could not reach the server" failures and
// names the concrete cause, or returns "" for anything else, a running
// sync's control socket included: that is on this computer.
func networkErrorReason(err error) string {
	service := failedService(err)

	var dnsErr *net.DNSError
	if errors.As(err, &dnsErr) {
		return "can't reach " + service + " (could not look up " + dnsErr.Name + ")"
	}

	var opErr *net.OpError
	if errors.As(err, &opErr) {
		if opErr.Net == "unix" {
			return ""
		}
		cause := innermostErrorText(opErr)
		if opErr.Op == "proxyconnect" || strings.Contains(err.Error(), "proxyconnect") {
			return "can't reach " + service + " through the configured proxy (" + cause + ")"
		}
		return "can't reach " + service + " (" + cause + ")"
	}

	return transportErrorReason(err, service)
}

// failedService names the service whose request failed: Microsoft sign-in
// when the graph client marked the failure as a request to the sign-in
// service (a token refresh, or a login flow's request), OneDrive otherwise.
func failedService(err error) string {
	var signIn *graph.SignInRequestError
	if errors.As(err, &signIn) {
		return "Microsoft sign-in"
	}

	return "OneDrive"
}

// transportErrorReason covers network failures after the connection was
// made: timeouts (including a response-header timeout), TLS problems, and
// connections that dropped or were reset, HTTP/2 stream resets included. The
// graph client's own marks are read by type first: a body that went silent
// for the stall window (graph.ErrResponseStalled) has no Timeout and, over
// HTTP/2, a closed body's text, so it would otherwise read as interrupted or
// as nothing at all; a connection whose health-check ping went unanswered
// (graph.ErrConnectionLost) is interrupted. It only applies to errors that came from the HTTP transport: a *url.Error
// (before the response) or a *graph.ResponseReadError (while reading it). So
// a local file timeout, or a disk error io.Copy returned during a download,
// is never described as a network problem. service names the one whose
// request failed (failedService).
func transportErrorReason(err error, service string) string {
	var urlErr *url.Error
	var readErr *graph.ResponseReadError
	fromURL := errors.As(err, &urlErr)
	if !fromURL && !errors.As(err, &readErr) {
		return ""
	}

	switch {
	case errors.Is(err, graph.ErrResponseStalled),
		fromURL && urlErrorTimedOut(urlErr), !fromURL && isTimeout(readErr.Err):
		return service + " did not answer in time"
	case isTLSFailure(err):
		return "the secure connection to " + service + " failed (" + innermostErrorText(err) + ")"
	case errors.Is(err, graph.ErrConnectionLost), isDroppedConnection(err):
		return "the connection to " + service + " was interrupted"
	default:
		return ""
	}
}

// urlErrorTimedOut reports whether a request failed on a timeout. A
// *url.Error's own Timeout asks only the error it holds directly, so a round
// tripper that wrapped the deadline it hit would hide it, and the failure
// would be reported without naming the service. The chain below is read too.
func urlErrorTimedOut(urlErr *url.Error) bool {
	return urlErr.Timeout() || isTimeout(urlErr.Err)
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

func isTLSFailure(err error) bool {
	var certErr *tls.CertificateVerificationError
	var recordErr tls.RecordHeaderError
	var alertErr tls.AlertError
	var authorityErr x509.UnknownAuthorityError
	var hostnameErr x509.HostnameError
	var invalidErr x509.CertificateInvalidError

	return errors.As(err, &certErr) || errors.As(err, &recordErr) || errors.As(err, &alertErr) ||
		errors.As(err, &authorityErr) || errors.As(err, &hostnameErr) || errors.As(err, &invalidErr)
}

// isDroppedConnection recognizes a connection that ended mid-exchange. net/http
// does not export its HTTP/2 stream and connection errors (a stream reset, a
// GOAWAY, a connection closed under the request), so those, and only those,
// are recognized by their fixed "stream error:" and "http2: " text; the
// graph client's lost connection and stalled answer are read by type before
// this runs (transportErrorReason).
func isDroppedConnection(err error) bool {
	if errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNABORTED) || errors.Is(err, syscall.EPIPE) {
		return true
	}

	text := err.Error()

	return strings.Contains(text, "stream error:") || strings.Contains(text, "http2: ")
}

// remoteFailureSubject returns the path a command recorded for its failure
// (or "the item") and, when the path has a parent, a hint to list it. A
// shared item's selector has no parent a list could show: 'ls' of what
// path.Dir makes of it lists the user's own drive, where the item is not.
func remoteFailureSubject(err error) (*remoteOpError, string, string) {
	var op *remoteOpError
	if !errors.As(err, &op) {
		return nil, "the item", ""
	}

	hint := ""
	if parent := path.Dir(op.path); parent != op.path && !strings.HasPrefix(op.path, sharedTargetPrefix) {
		hint = " Run 'onedrive-go ls " + parent + "' to see what is there."
	}

	return op, op.path, hint
}

// unnamedPathSubject names a path in a sentence when the command recorded none.
const unnamedPathSubject = "the path"

// pathAnswersDisagreeText is the sentence for a path whose answers from
// OneDrive name different folders for it (graph.ErrPathAnswersDisagree),
// whether a read or listing met it or a visibility wait ran out on it
// (driveops.PathNotVisibleError carries it as its cause). It names the path
// once and never the folders' item IDs, which only --verbose's details show.
// It does not say whether anything changed: a wait that confirms a delete, a
// move or a new folder meets the disagreement after the change landed, while
// put's wait for its folder meets it before anything was sent, and the
// sentence is the same for both.
func pathAnswersDisagreeText(err error, op *remoteOpError) string {
	subject := unnamedPathSubject
	var notVisible *driveops.PathNotVisibleError
	switch {
	case op != nil:
		subject = op.path
	case errors.As(err, &notVisible):
		subject = notVisible.Path
	}

	return "OneDrive's answers for " + subject + " do not agree on which folder holds it. " +
		"This usually settles within a few minutes: wait, then check it and run the command again."
}

func notImplementedMessage(err error) string {
	var graphErr *graph.GraphError
	if errors.As(err, &graphErr) && graphErr.Message != "" {
		return graphErr.Message
	}

	return "the request is not supported"
}

// signInRequiredReason is the few words for an account that must sign in.
const signInRequiredReason = "sign-in required"

// oneDriveStateReason says in a few words, for a note or a line that already
// names its subject, that OneDrive itself is not serving right now, "" for an
// answer about the request. A read-only window arrives as a 403 and a refusal
// of what OneDrive cannot do as a 5xx, so the status alone does not tell.
func oneDriveStateReason(err error) string {
	switch {
	case errors.Is(err, graph.ErrProviderReadOnly):
		return "OneDrive is temporarily read-only"
	case errors.Is(err, graph.ErrThrottled):
		return "OneDrive is limiting requests"
	case errors.Is(err, graph.ErrServerError) && !graph.IsNotSupported(err):
		return "OneDrive had a temporary server problem"
	default:
		return ""
	}
}

// remoteFailureText turns the OneDrive failures a user can understand into
// one sentence with a next step, naming the path when the command recorded
// one. It returns "" for failures it does not recognize.
func remoteFailureText(err error) string {
	op, subject, parentHint := remoteFailureSubject(err)
	movesOrCopies := op != nil && (strings.HasPrefix(op.action, "moving") || strings.HasPrefix(op.action, "copying"))

	switch {
	case graph.IsQuotaExhausted(err):
		return "Your OneDrive storage is full. Free up space or add storage, then run the command again."
	case errors.Is(err, graph.ErrPathAnswersDisagree):
		return pathAnswersDisagreeText(err, op)
	case errors.Is(err, graph.ErrNotFound):
		return subject + " was not found on OneDrive." + parentHint
	// Before ErrForbidden: a read-only window answers 403 too.
	case errors.Is(err, graph.ErrProviderReadOnly):
		return "OneDrive is temporarily read-only for this account. Try again later."
	case errors.Is(err, graph.ErrForbidden):
		return "OneDrive denied access to " + subject + ". Check that this account can open it."
	case errors.Is(err, graph.ErrConflict) && movesOrCopies:
		return "The destination for " + subject + " already exists on OneDrive. Pass --force to replace it."
	case errors.Is(err, graph.ErrConflict):
		return subject + " already exists on OneDrive or was changed at the same time. Check it and run the command again."
	case errors.Is(err, graph.ErrLocked):
		return subject + " is locked on OneDrive, usually because it is open in another app. Try again later."
	case errors.Is(err, graph.ErrThrottled):
		return "OneDrive is limiting requests right now. Wait a few minutes, then run the command again."
	case graph.IsNotSupported(err):
		// 501 is OneDrive refusing the request, not an outage: retrying
		// "in a few minutes" cannot help, so pass on what it said.
		return "OneDrive cannot do this for " + subject + ": " + notImplementedMessage(err)
	case errors.Is(err, graph.ErrServerError):
		return "OneDrive had a temporary server problem. Try again in a few minutes."
	default:
		return changeOutcomeText(err, subject)
	}
}

// changeOutcomeText is remoteFailureText for a change that met another one, or
// that OneDrive made and does not show.
func changeOutcomeText(err error, subject string) string {
	var unread *graph.ChangeNotReadBackError
	switch {
	case errors.As(err, &unread):
		return "OneDrive accepted the change to " + subject + " but does not show it. Check it there before you run the command again."
	case errors.Is(err, graph.ErrPreconditionFailed), errors.Is(err, driveops.ErrUploadSessionInvalidated):
		// Only put sends a condition: the eTag of the file it is to replace.
		return subject + " changed on OneDrive while it was being uploaded, so it was not replaced. " +
			"Check it there, then run the command again to replace it."
	default:
		return ""
	}
}

// localFailureText recognizes local filesystem failures a user can fix: a
// full disk (including the sync state database failing with SQLITE_FULL), a
// read-only filesystem, a file the filesystem cannot hold, and missing or
// unreadable files. The errno meaning comes from driveops' shared table. A
// download's hidden partial file is named by its folder, the one the user
// knows, where the folder is at fault: a read-only filesystem, a file too
// large for it, or a permission denied while the partial does not exist. A
// partial that exists and denies permission is itself at fault and is named.
// A partial that is missing has no plain sentence, since its folder is
// there, and the error itself is printed.
func localFailureText(err error) string {
	if syncstore.IsLocalDiskFull(err) {
		return "The local disk is full (or below the min_free_space reserve). Free up space, then run the command again."
	}

	// The path is named as the user gave it (a relative "ro/b.txt" stays
	// relative), as the --verbose details name it.
	subject := localpath.FailedPath(err)
	if subject == "" {
		return ""
	}
	if synctree.IsOwnedTransferArtifactName(filepath.Base(subject)) {
		if errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		if _, statErr := localpath.Lstat(subject); statErr != nil || !errors.Is(err, fs.ErrPermission) {
			subject = filepath.Dir(subject)
		}
	}

	switch driveops.ClassifyLocalError(err) {
	case driveops.LocalErrorReadOnly:
		return subject + " is on a read-only filesystem. Remount it read-write, then run the command again."
	case driveops.LocalErrorFileTooLarge:
		return "The file is too large for the filesystem holding " + subject + "."
	case driveops.LocalErrorOther,
		driveops.LocalErrorNoSpace,
		driveops.LocalErrorBusy,
		driveops.LocalErrorCrossDevice,
		driveops.LocalErrorNameTooLong:
	}

	switch {
	case errors.Is(err, fs.ErrNotExist):
		return subject + " does not exist."
	case errors.Is(err, fs.ErrPermission):
		return "Permission denied for " + subject + ". Check its file permissions."
	default:
		return ""
	}
}

// unknownDriveText says how to restore a drive whose record holds no OneDrive
// drive ID (driveops.UnknownDriveError), "" for any other failure.
func unknownDriveText(err error) string {
	var unknown *driveops.UnknownDriveError
	if !errors.As(err, &unknown) {
		return ""
	}

	return "onedrive-go doesn't know the drive ID OneDrive gave " + unknown.Drive.String() +
		". To set it up again, run: " + setUpDriveCommand(unknown)
}

// setUpDriveCommand is the command that records the drive ID of unknown.Drive:
// a sign-in for an account's own drive, `drive add` for any other. The address
// is only a hint which account to sign in with, and is left out when the catalog
// has none.
func setUpDriveCommand(unknown *driveops.UnknownDriveError) string {
	if unknown.Drive.IsPersonal() || unknown.Drive.IsBusiness() {
		if unknown.AccountEmail == "" {
			return "onedrive-go login"
		}

		return "onedrive-go login --account " + unknown.AccountEmail
	}

	return "onedrive-go drive add " + shellQuoteArg(unknown.Drive.String())
}

// commandErrorText is what main prints for a failed command: one plain line
// for the failures a user can understand or fix, the error itself otherwise.
// details adds the full chain for --verbose/--debug.
func commandErrorText(err error, details bool) string {
	if authMessage := authErrorMessage(err); authMessage != "" {
		return authMessage
	}

	var usage *usageError
	if errors.As(err, &usage) {
		return "Error: " + usage.err.Error() + "\nRun '" + usage.commandPath + " --help' for usage."
	}

	// A stdout the sync could not write to is said as such: the cause under
	// it (ENOSPC on a stdout redirected to a full disk) would otherwise
	// read as the sync's own disk filling up.
	var output *syncOutputError
	if errors.As(err, &output) {
		return "Error: " + output.Error()
	}

	var control *controlRequestError
	if errors.As(err, &control) {
		return withErrorDetails("Error: "+controlFailureText(err), err, details)
	}

	plain := networkErrorReason(err)
	if plain != "" {
		plain += ". Check your network connection, then run the command again."
	}
	if plain == "" && errors.Is(err, context.DeadlineExceeded) {
		plain = "The operation timed out. Run the command again."
	}
	if plain == "" {
		plain = remoteFailureText(err)
	}
	if plain == "" {
		plain = unknownDriveText(err)
	}
	if plain == "" {
		plain = localFailureText(err)
	}

	if plain == "" {
		return "Error: " + err.Error()
	}

	return withErrorDetails("Error: "+plain, err, details)
}

// withErrorDetails adds the full chain to text for --verbose/--debug.
func withErrorDetails(text string, err error, details bool) string {
	if details {
		text += "\nDetails: " + err.Error()
	}

	return text
}

// controlFailureText words a failed request to the running sync. The sync's
// own refusal and a request the user canceled are passed on as they are.
func controlFailureText(err error) string {
	var refused *controlDaemonError
	switch {
	case controlOwnerDidNotAnswer(err):
		return "A running sync did not answer in time. Try again in a moment, or stop that sync first."
	case errors.As(err, &refused), errors.Is(err, context.Canceled):
		return err.Error()
	case errors.Is(err, fs.ErrPermission):
		return "A running sync's control socket could not be used: permission denied. " +
			"Run the command as the user who started that sync, or stop that sync first."
	default:
		return "The running sync did not answer (" + innermostErrorText(err) + "). Check that it is still running, then run the command again."
	}
}
