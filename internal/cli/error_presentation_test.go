package cli

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"syscall"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

func graphNotFound() error {
	return &graph.GraphError{StatusCode: http.StatusNotFound, RequestID: "req-1", Message: "Item not found", Err: graph.ErrNotFound}
}

// Validates: R-6.6.26
func TestCommandErrorText_RemoteFailuresNameThePathAndNextStep(t *testing.T) {
	t.Parallel()

	err := newRemoteOpError("resolving", "/docs/a.txt", fmt.Errorf("resolve item path %q: %w", "docs/a.txt", graphNotFound()))

	text := commandErrorText(err, false)
	assert.Equal(t, "Error: /docs/a.txt was not found on OneDrive. Run 'onedrive-go ls /docs' to see what is there.", text)
	assert.NotContains(t, text, "req-1", "request IDs belong in --verbose details")
	assert.NotContains(t, text, "graph:")

	verbose := commandErrorText(err, true)
	assert.Contains(t, verbose, "\nDetails: resolving \"/docs/a.txt\": resolve item path", "--verbose keeps the full chain")
}

// Validates: R-6.6.26
func TestCommandErrorText_RemoteFailureClasses(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{"forbidden", newRemoteOpError("listing", "/team", &graph.GraphError{StatusCode: 403, Err: graph.ErrForbidden}), "OneDrive denied access to /team."},
		{"locked", newRemoteOpError("deleting", "/a.docx", &graph.GraphError{StatusCode: 423, Err: graph.ErrLocked}), "/a.docx is locked on OneDrive"},
		{
			"accepted, not shown", newRemoteOpError("moving", "/a.txt", &graph.ChangeNotReadBackError{Change: "move", Answer: graphNotFound()}),
			"OneDrive accepted the change to /a.txt but does not show it.",
		},
		{"throttled", &graph.GraphError{StatusCode: 429, Err: graph.ErrThrottled}, "OneDrive is limiting requests right now."},
		{"server", &graph.GraphError{StatusCode: 503, Err: graph.ErrServerError}, "temporary server problem"},
		{"quota", newRemoteOpError("uploading", "/big.iso", &graph.GraphError{StatusCode: http.StatusInsufficientStorage, Err: graph.ErrServerError}), "Your OneDrive storage is full."},
		{"move conflict", newRemoteOpError("moving", "/a.txt", &graph.GraphError{StatusCode: 409, Err: graph.ErrConflict}), "The destination for /a.txt already exists on OneDrive. Pass --force to replace it."},
		{"no path", fmt.Errorf("wrapped: %w", graphNotFound()), "Error: the item was not found on OneDrive."},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Contains(t, commandErrorText(tt.err, false), tt.want)
		})
	}
}

// Validates: R-6.6.26
func TestCommandErrorText_LocalFileFailuresDoNotStutter(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("stating local path: %w", fmt.Errorf("stating /home/u/x: %w", &fs.PathError{Op: "stat", Path: "/home/u/x", Err: fs.ErrNotExist}))

	assert.Equal(t, "Error: /home/u/x does not exist.", commandErrorText(err, false))
}

// Validates: R-6.6.26, R-2.10.60, R-2.10.61, R-2.10.62
func TestCommandErrorText_LocalFilesystemConditionsArePlain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "enospc",
			err:  fmt.Errorf("downloading: %w", &fs.PathError{Op: "write", Path: "/home/u/big.iso", Err: syscall.ENOSPC}),
			want: "Error: The local disk is full (or below the min_free_space reserve). Free up space, then run the command again.",
		},
		{
			name: "read-only filesystem",
			err:  fmt.Errorf("creating: %w", &fs.PathError{Op: "open", Path: "/mnt/ro/a.txt", Err: syscall.EROFS}),
			want: "Error: /mnt/ro/a.txt is on a read-only filesystem. Remount it read-write, then run the command again.",
		},
		{
			name: "file too large for filesystem",
			err:  fmt.Errorf("writing: %w", &fs.PathError{Op: "write", Path: "/media/usb/movie.mkv", Err: syscall.EFBIG}),
			want: "Error: The file is too large for the filesystem holding /media/usb/movie.mkv.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, commandErrorText(tt.err, false))
		})
	}
}

// A download's hidden partial file is named by its folder in the sentences
// that are about the folder (permission denied for a partial that does not
// exist, read-only, too large), and a partial that is missing is not called
// a missing folder: the error itself is printed, naming the partial once.
//
// Validates: R-6.6.26
func TestCommandErrorText_APartialFileIsNamedByItsFolderOnlyWhereThatIsTrue(t *testing.T) {
	t.Parallel()

	const folder = "/home/u/Docs"
	partial := folder + "/.onedrive-go.notes.txt~v0123456789ab.partial"
	failed := func(errno syscall.Errno) error {
		return fmt.Errorf("reopening the download: %w", &fs.PathError{Op: "open", Path: partial, Err: errno})
	}

	assert.Equal(t, "Error: Permission denied for "+folder+". Check its file permissions.", commandErrorText(failed(syscall.EACCES), false))
	assert.Equal(t, "Error: "+folder+" is on a read-only filesystem. Remount it read-write, then run the command again.",
		commandErrorText(failed(syscall.EROFS), false))
	assert.Equal(t, "Error: The file is too large for the filesystem holding "+folder+".", commandErrorText(failed(syscall.EFBIG), false))
	assert.Equal(t, "Error: reopening the download: open "+partial+": no such file or directory",
		commandErrorText(failed(syscall.ENOENT), false))
}

// Validates: R-6.6.27
func TestCommandErrorText_TimeoutIsReported(t *testing.T) {
	t.Parallel()

	err := fmt.Errorf("waiting for sign-in: %w", context.DeadlineExceeded)

	assert.Equal(t, "Error: The operation timed out. Run the command again.", commandErrorText(err, false))
}

// Validates: R-6.6.27
func TestCommandErrorText_UsageErrorPointsAtHelp(t *testing.T) {
	t.Parallel()

	err := &usageError{commandPath: "onedrive-go get", err: errors.New("accepts between 1 and 2 arg(s), received 0")}

	assert.Equal(t,
		"Error: accepts between 1 and 2 arg(s), received 0\nRun 'onedrive-go get --help' for usage.",
		commandErrorText(err, false))
}

// Validates: R-6.6.27
func TestMainWithWriters_UsageErrorsExitTwo(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	for _, args := range [][]string{
		{"get"},
		{"ls", "--frobnicate"},
		{"--quiet", "--verbose", "ls", "/"},
	} {
		var stdout, stderr bytes.Buffer
		exitCode := mainWithWriters(args, &stdout, &stderr)

		assert.Equal(t, exitUsage, exitCode, "%v", args)
		assert.Contains(t, stderr.String(), "--help' for usage.", "%v", args)
		assert.Empty(t, stdout.String(), "%v", args)
	}
}

// Every command states how many arguments it takes, and one that takes none
// refuses them: ignored, `resume <drive>` would resume every drive and
// `recycle-bin empty <id>` would empty the whole bin.
// Validates: R-6.6.27
func TestCommandTree_NoCommandIgnoresAnArgument(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	surplus := []string{"surplus-1", "surplus-2", "surplus-3"}
	var walk func(cmd *cobra.Command, path []string)
	walk = func(cmd *cobra.Command, path []string) {
		for _, child := range cmd.Commands() {
			// cobra's own; `help` answers an unknown topic itself.
			if child.Name() == "help" || child.Name() == "completion" {
				continue
			}

			childPath := append(slices.Clone(path), child.Name())
			var stdout, stderr bytes.Buffer
			exitCode := mainWithWriters(append(slices.Clone(childPath), surplus...), &stdout, &stderr)

			assert.Equal(t, exitUsage, exitCode, "%v", childPath)
			assert.Contains(t, stderr.String(), "--help' for usage.", "%v", childPath)
			assert.Empty(t, stdout.String(), "%v", childPath)
			walk(child, childPath)
		}
	}
	walk(newRootCmdWithWriters(io.Discard, io.Discard), nil)
}

// Validates: R-6.6.27
func TestMainWithWriters_AGroupPrintsItsHelp(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	for _, args := range [][]string{{"drive"}, {"drive", "--help"}, {"help", "drive"}, {"drive", "bogus", "--help"}} {
		var stdout, stderr bytes.Buffer
		exitCode := mainWithWriters(args, &stdout, &stderr)

		assert.Equal(t, 0, exitCode, "%v", args)
		assert.Contains(t, stdout.String(), "Available Commands:", "%v", args)
		assert.Empty(t, stderr.String(), "%v", args)
	}
}

// Validates: R-6.6.27
func TestWriteCommandError_JournalLinesCarryErrPriority(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, writeCommandError(&buf, "Error: one\nRun 'x --help' for usage."))
	require.Equal(t, "Error: one\nRun 'x --help' for usage.\n", buf.String(), "a plain writer is not the journal")
}

// Validates: R-6.6.28
func TestBulkTransferError_NamesEachFailureAndFails(t *testing.T) {
	t.Parallel()

	require.NoError(t, bulkTransferError(nil, "download", nil))

	var stderr bytes.Buffer
	err := bulkTransferError(&CLIContext{Logger: slog.New(slog.DiscardHandler), StatusWriter: &stderr}, "download", []string{"a.txt: boom", "b.txt: bang"})
	require.EqualError(t, err, "2 items failed to download")
	assert.Equal(t, "Failed: a.txt: boom\nFailed: b.txt: bang\n", stderr.String())

	require.EqualError(t, bulkTransferError(nil, "upload", []string{"x"}), "1 item failed to upload",
		"--json mode keeps failures in the document but still fails the command")
}

// Validates: R-6.6.22
func TestCommandErrorText_TransportFailuresArePlain(t *testing.T) {
	t.Parallel()

	reset := fmt.Errorf("listing %q: %w", "/", &url.Error{Op: "Get", URL: "https://graph.microsoft.com/v1.0/me", Err: io.ErrUnexpectedEOF})
	assert.Equal(t,
		"Error: the connection to OneDrive was interrupted. Check your network connection, then run the command again.",
		commandErrorText(reset, false))

	slow := &url.Error{Op: "Get", URL: "https://graph.microsoft.com/v1.0/me", Err: context.DeadlineExceeded}
	assert.Contains(t, commandErrorText(slow, false), "OneDrive did not answer in time")

	localTimeout := fmt.Errorf("reading: %w", os.ErrDeadlineExceeded)
	assert.NotContains(t, commandErrorText(localTimeout, false), "OneDrive", "only transport errors are described as OneDrive problems")
}

// Validates: R-6.6.26
func TestCommandErrorText_SignInCodeOutcomes(t *testing.T) {
	t.Parallel()

	assert.Contains(t, commandErrorText(fmt.Errorf("device login: %w", graph.ErrLoginCodeExpired), false), "sign-in code expired")
	assert.Contains(t, commandErrorText(fmt.Errorf("browser login: %w", graph.ErrLoginDeclined), false), "canceled or declined")
}

// http2StreamError has the shape and text of net/http's unexported HTTP/2
// stream error, which callers can only recognize by its text.
type http2StreamError struct{}

func (http2StreamError) Error() string {
	return "stream error: stream ID 7; INTERNAL_ERROR; received from peer"
}

type headerTimeoutError struct{}

func (headerTimeoutError) Error() string   { return "net/http: timeout awaiting response headers" }
func (headerTimeoutError) Timeout() bool   { return true }
func (headerTimeoutError) Temporary() bool { return true }

// Every transport failure, before or during the response, is one plain line
// rather than the whole wrapped chain; a local error that io.Copy returned
// during the same download is not blamed on OneDrive.
//
// Validates: R-6.6.22
func TestCommandErrorText_EveryTransportFailureIsPlain(t *testing.T) {
	t.Parallel()

	before := func(cause error) error {
		return fmt.Errorf("listing %q: %w", "/", &url.Error{Op: "Get", URL: "https://graph.microsoft.com/v1.0/me", Err: cause})
	}
	during := func(cause error) error {
		return fmt.Errorf("downloading %q: graph: streaming download content: %w", "/a.txt", &graph.ResponseReadError{Err: cause})
	}

	const interrupted = "Error: the connection to OneDrive was interrupted. Check your network connection, then run the command again."
	const slow = "Error: OneDrive did not answer in time. Check your network connection, then run the command again."

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"EOF before the response":            {before(io.EOF), interrupted},
		"unexpected EOF while downloading":   {during(io.ErrUnexpectedEOF), interrupted},
		"HTTP/2 stream reset":                {before(http2StreamError{}), interrupted},
		"HTTP/2 stream reset mid-download":   {during(http2StreamError{}), interrupted},
		"connection reset mid-download":      {during(syscall.ECONNRESET), interrupted},
		"response-header timeout":            {before(headerTimeoutError{}), slow},
		"timeout a round tripper wrapped":    {before(fmt.Errorf("round trip: %w", context.DeadlineExceeded)), slow},
		"read timeout while downloading":     {during(os.ErrDeadlineExceeded), slow},
		"TLS alert":                          {before(tls.AlertError(40)), ""},
		"unknown certificate authority":      {before(x509.UnknownAuthorityError{}), ""},
		"certificate for the wrong hostname": {before(x509.HostnameError{Host: "graph.microsoft.com", Certificate: &x509.Certificate{}}), ""},
	} {
		got := commandErrorText(tc.err, false)
		if tc.want == "" {
			assert.Contains(t, got, "Error: the secure connection to OneDrive failed (", name)
			assert.NotContains(t, got, "listing", name)
			continue
		}
		assert.Equal(t, tc.want, got, name)
	}

	disk := fmt.Errorf("downloading %q: graph: streaming download content: %w", "/a.txt",
		&fs.PathError{Op: "write", Path: "/tmp/a.txt", Err: syscall.ENOSPC})
	assert.NotContains(t, commandErrorText(disk, false), "OneDrive", "a local write failure is not a OneDrive problem")
}

// The graph client's own marks for a silent answer and a lost connection are
// read by their type, in the shapes the client gives them (pinned against a
// real server in graph's TestGetItem_AConnectionLost* tests and its response
// body tests): a stalled answer has no Timeout and, over HTTP/2, the text of
// a closed body, and a lost connection needs no "http2: " text to be known.
// An HTTP/2 stream or connection error net/http does not export is still
// known by its text.
//
// Validates: R-6.6.22
func TestCommandErrorText_AStalledAnswerAndALostConnectionAreKnownByType(t *testing.T) {
	t.Parallel()

	const interrupted = "Error: the connection to OneDrive was interrupted. Check your network connection, then run the command again."
	const slow = "Error: OneDrive did not answer in time. Check your network connection, then run the command again."

	// stalled is how graph's response body explains a read its stall timer
	// ended by closing the body: the closed body's error is kept as text only.
	stalled := func(closedBodyText string) error {
		return fmt.Errorf("listing %q: %w", "/", &graph.ResponseReadError{
			Err: fmt.Errorf("%w: no data moved for 2m0s (%v)", graph.ErrResponseStalled, errors.New(closedBodyText)), //nolint:errorlint // the closed body's error is text only, as the transport keeps it
		})
	}
	lostBefore := fmt.Errorf("listing %q: dispatching request: %w", "/", fmt.Errorf("%w: %w", graph.ErrConnectionLost,
		&url.Error{Op: "Get", URL: "https://graph.microsoft.com/v1.0/me", Err: errors.New("client connection lost")}))
	lostDuring := fmt.Errorf("downloading %q: %w", "/a.txt",
		&graph.ResponseReadError{Err: fmt.Errorf("%w: %w", graph.ErrConnectionLost, errors.New("client connection lost"))})
	goAway := fmt.Errorf("listing %q: %w", "/", &url.Error{
		Op: "Get", URL: "https://graph.microsoft.com/v1.0/me",
		Err: errors.New("http2: server sent GOAWAY and closed the connection; LastStreamID=1, ErrCode=NO_ERROR, debug=\"\""),
	})

	for name, tc := range map[string]struct {
		err  error
		want string
	}{
		"stalled answer over HTTP/1":  {stalled("http: read on closed response body"), slow},
		"stalled answer over HTTP/2":  {stalled("http2: response body closed"), slow},
		"lost connection before":      {lostBefore, interrupted},
		"lost connection during body": {lostDuring, interrupted},
		"HTTP/2 GOAWAY":               {goAway, interrupted},
		"HTTP/2 stream reset":         {fmt.Errorf("listing %q: %w", "/", &graph.ResponseReadError{Err: http2StreamError{}}), interrupted},
	} {
		assert.Equal(t, tc.want, commandErrorText(tc.err, false), name)
	}
}

// A canceled or declined sign-in, or an expired sign-in code, is one plain
// line that says to run login again, never the wrapped sentinel chain.
//
// Validates: R-6.6.26
func TestCommandErrorText_SignInOutcomesSayRunLoginAgain(t *testing.T) {
	t.Parallel()

	assert.Equal(t,
		"Error: sign-in was canceled or declined. Run 'onedrive-go login' again.",
		commandErrorText(fmt.Errorf("authenticate account: browser login: %w", graph.ErrLoginDeclined), true))
	assert.Equal(t,
		"Error: the sign-in code expired before sign-in finished. Run 'onedrive-go login' again to get a new code.",
		commandErrorText(fmt.Errorf("authenticate account: device login: %w", graph.ErrLoginCodeExpired), true))
}

// Validates: R-6.6.26
//
// A read-only window answers 403 like a denied item, but it passes by
// itself: the user is told to wait, not to check who may open the item.
func TestCommandErrorText_AReadOnlyWindowIsNotADeniedItem(t *testing.T) {
	t.Parallel()

	text := commandErrorText(newRemoteOpError("listing", "/Docs", &graph.GraphError{
		StatusCode: http.StatusForbidden, Code: "accessDenied", InnerCodes: []string{"serviceReadOnly"}, Err: graph.ErrForbidden,
	}), false)

	assert.Equal(t, "Error: OneDrive is temporarily read-only for this account. Try again later.", text)
}

// Validates: R-6.6.26
//
// A sync that cannot open its own control socket has a problem on this
// computer: the message named OneDrive as out of reach.
//
// Validates: R-6.6.28
func TestCommandErrorText_AControlSocketThatCannotBeOpenedIsNoNetworkProblem(t *testing.T) {
	t.Parallel()

	refused := &net.OpError{Op: "listen", Net: "unix", Err: os.NewSyscallError("bind", syscall.EACCES)}
	text := commandErrorText(fmt.Errorf("listen on control socket: %w", refused), false)

	assert.NotContains(t, text, "OneDrive")
	assert.Contains(t, text, "permission denied")
}

// The control socket is local: its failures name the running sync, never
// OneDrive or the network.
func TestCommandErrorText_AControlSocketFailureNamesTheRunningSync(t *testing.T) {
	t.Parallel()

	refused := &net.OpError{Op: "dial", Net: "unix", Err: os.NewSyscallError("connect", syscall.EACCES)}
	tests := []struct {
		name string
		err  error
		want string
	}{
		{
			name: "no permission", err: refused,
			want: "Error: A running sync's control socket could not be used: permission denied. " +
				"Run the command as the user who started that sync, or stop that sync first.",
		},
		{
			name: "no answer in time", err: context.DeadlineExceeded,
			want: "Error: A running sync did not answer in time. Try again in a moment, or stop that sync first.",
		},
		{
			name: "the sync's own refusal", err: &controlDaemonError{code: synccontrol.ErrorInternal, message: "capture failed"},
			want: "Error: probe control owner: internal_error: capture failed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := fmt.Errorf("probe control owner: %w", controlRequestFailed(tt.err))
			assert.Equal(t, tt.want, commandErrorText(err, false))
		})
	}
}
