package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// CreateUploadSessionForItem creates a resumable upload session that overwrites
// an existing file identified by item ID. A non-empty ifMatch makes the
// session conditional: Graph answers 412 when the item no longer has that
// eTag (L-02), and a session whose item changes later answers its next
// fragment with 404. A 412 is returned as ErrPreconditionFailed, never
// retried without the condition: an older report says some drives change
// the eTag during session creation itself, but Business is unprobed and an
// unconditional retry could overwrite a concurrent edit.
func (c *Client) CreateUploadSessionForItem(
	ctx context.Context, driveID driveid.ID, itemID, ifMatch string, size int64, mtime time.Time,
) (*UploadSession, error) {
	c.logger.Debug("creating upload session for existing item",
		slog.String("drive_id", driveID.String()),
		slog.String("item_id", itemID),
		slog.Int64("size", size),
		slog.Time("mtime", mtime),
		slog.String("if_match_etag", ifMatch),
	)

	path, err := itemRoute(driveID, itemID, "/createUploadSession")
	if err != nil {
		return nil, err
	}

	item := uploadSessionItem{ConflictBehavior: "replace", FileSystemInfo: c.newFileSystemInfo(mtime)}

	reqBody := createUploadSessionRequest{Item: item}

	bodyBytes, err := json.Marshal(reqBody)
	if err != nil {
		return nil, fmt.Errorf("graph: marshaling upload session request: %w", err)
	}

	resp, err := c.doRequest(ctx, http.MethodPost, path, bodyBytes, ifMatchHeaders(ifMatch))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	session, err := c.parseUploadSessionResponse(resp)
	if err != nil {
		return nil, err
	}
	session.ItemID = itemID

	return session, nil
}

// SessionCancelTimeout bounds the request that cancels an upload session after
// a failed or abandoned upload, on a context detached from the upload's (which
// may be why it failed). It is the one bound for that request, here and in
// the transfer manager. The cancel is best effort: a session nobody cancels
// expires on its own (about 15 minutes) and only holds quota until then. The
// bound is therefore not sized for a provider that refuses slowly: on
// 2026-11-12 Personal answered every session request 401 after about 12 s, and
// such a cancel simply runs out its time.
const SessionCancelTimeout = 10 * time.Second

// CancelUploadSession cancels an in-progress upload session.
// The session URL is pre-authenticated, so no Authorization header is sent.
func (c *Client) CancelUploadSession(ctx context.Context, session *UploadSession) error {
	c.logger.Debug("canceling upload session", slog.String("item_id", session.ItemID))

	resp, err := c.doPreAuth(ctx, "cancel upload session", func() (*http.Request, error) {
		uploadURL, urlErr := c.validatedUploadURL(session.UploadURL)
		if urlErr != nil {
			return nil, urlErr
		}

		req, reqErr := http.NewRequestWithContext(ctx, http.MethodDelete, uploadURL, http.NoBody)
		if reqErr != nil {
			return nil, fmt.Errorf("graph: creating cancel session request: %w", reqErr)
		}

		req.Header.Set("User-Agent", c.userAgent)

		return req, nil
	})
	if err != nil {
		return err
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	// Drain body to reuse connection.
	if _, drainErr := io.Copy(io.Discard, resp.Body); drainErr != nil {
		return fmt.Errorf("graph: draining cancel session response body: %w", drainErr)
	}

	if resp.StatusCode != http.StatusNoContent {
		return fmt.Errorf("graph: cancel upload session failed with status %d", resp.StatusCode)
	}

	c.logger.Debug("upload session canceled", slog.String("item_id", session.ItemID))

	return nil
}

// maxLoggedRanges bounds how many of a session's missing ranges one record
// lists; a resume starts at the first.
const maxLoggedRanges = 3

// QueryUploadSession queries an upload session's status to determine
// which byte ranges have been accepted. Used for resume after interruption.
// The session URL is pre-authenticated, so no Authorization header is sent.
func (c *Client) QueryUploadSession(
	ctx context.Context, session *UploadSession,
) (*UploadSessionStatus, error) {
	c.logger.Debug("querying upload session status", slog.String("item_id", session.ItemID))

	resp, err := c.doPreAuth(ctx, "query upload session", func() (*http.Request, error) {
		uploadURL, urlErr := c.validatedUploadURL(session.UploadURL)
		if urlErr != nil {
			return nil, urlErr
		}

		req, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, uploadURL, http.NoBody)
		if reqErr != nil {
			return nil, fmt.Errorf("graph: creating query session request: %w", reqErr)
		}

		req.Header.Set("User-Agent", c.userAgent)

		return req, nil
	})
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	// doPreAuth guarantees 2xx here. QueryUploadSession expects exactly 200.
	// Other 2xx codes are unexpected but not worth failing on.

	var ssr uploadSessionStatusResponse
	if decErr := json.NewDecoder(resp.Body).Decode(&ssr); decErr != nil {
		return nil, fmt.Errorf("graph: decoding session status response: %w", decErr)
	}

	// Graph's session status response carries only expirationDateTime and
	// nextExpectedRanges (verified live), so an absent uploadUrl means the
	// session keeps the URL it was queried with. Validating the empty field
	// failed every resume with "upload URL must use https", so a crash
	// always restarted the whole file.
	statusURL := UploadURL(ssr.UploadURL)
	if statusURL == "" {
		statusURL = session.UploadURL
	}
	uploadURL, err := c.validatedUploadURL(statusURL)
	if err != nil {
		return nil, err
	}

	expTime, parseErr := time.Parse(time.RFC3339, ssr.ExpirationDateTime)
	if parseErr != nil {
		c.logger.Debug("invalid session status expiration, using zero time",
			slog.String("raw", ssr.ExpirationDateTime),
			slog.Any("error", parseErr),
		)
	}

	status := &UploadSessionStatus{
		UploadURL:          UploadURL(uploadURL),
		ExpirationTime:     expTime,
		NextExpectedRanges: ssr.NextExpectedRanges,
	}

	c.logger.Debug("upload session status",
		slog.String("item_id", session.ItemID),
		slog.Int("pending_ranges", len(status.NextExpectedRanges)),
		slog.Any("next_expected_ranges", status.NextExpectedRanges[:min(len(status.NextExpectedRanges), maxLoggedRanges)]),
		slog.Time("expires", status.ExpirationTime),
	)

	return status, nil
}

// ErrUploadSessionExpired indicates that an upload session is no longer valid:
// its status request was answered 404 (expired, or invalidated by a
// concurrent change, L-02). It travels with that answer. The caller looks the
// item up, then falls back to a fresh upload.
var ErrUploadSessionExpired = errors.New("graph: upload session expired")

// ErrUploadSessionComplete reports a session whose status lists no range
// left to upload: every byte arrived and the server committed, or is
// committing, the item (a crash after the final fragment, or a final fragment
// whose response outlasted its timeout). The caller looks the item up and
// adopts it; nothing is left to send.
var ErrUploadSessionComplete = errors.New("graph: upload session has no ranges left to upload")

// ErrUploadSessionUnusable is a session whose status names no place to go on
// from: a range the client cannot read, one past the end of the file, or the
// very range it has just refused.
var ErrUploadSessionUnusable = errors.New("graph: upload session cannot be continued")

// UploadSessionRefused reports whether the failure of a resumed upload is a
// verdict on its session, so that the same session would fail again: the
// session refused the request (a 4xx that is neither a timeout nor
// throttling), or it is ErrUploadSessionUnusable. A dropped connection, a
// stall, throttling and a server error say nothing about it.
func UploadSessionRefused(err error) bool {
	if errors.Is(err, ErrUploadSessionUnusable) {
		return true
	}
	var graphErr *GraphError
	if !errors.As(err, &graphErr) {
		return false
	}

	switch code := graphErr.StatusCode; code {
	case http.StatusRequestTimeout, http.StatusTooManyRequests:
		return false
	default:
		return code >= http.StatusBadRequest && code < http.StatusInternalServerError
	}
}

// ResumeUpload resumes an interrupted chunked upload from where it left off.
// It queries the session to find the next expected byte offset, then uploads
// the remaining chunks. Returns ErrUploadSessionExpired, wrapped together with
// the status answer, only when that answer is a 404: the session is gone.
// Any other failure of the status request (the URL's own credential refused,
// a server error, a dropped connection) says nothing about the session.
// The caller manages session lifecycle including cancellation on permanent failure.
func (c *Client) ResumeUpload(
	ctx context.Context, session *UploadSession,
	content io.ReaderAt, totalSize int64, progress ProgressFunc,
) (*Item, error) {
	c.logger.Debug("attempting to resume upload session",
		slog.String("path", namedLocalFile(content)),
		slog.String("item_id", session.ItemID),
		slog.Int64("total", totalSize),
	)

	status, err := c.QueryUploadSession(ctx, session)
	if err != nil {
		if isSessionGone(err) {
			return nil, fmt.Errorf("graph: querying session for resume: %w: %w", ErrUploadSessionExpired, err)
		}

		return nil, fmt.Errorf("graph: querying session for resume: %w", err)
	}

	resumeOffset, err := nextUploadOffset(status, totalSize)
	if err != nil {
		return nil, fmt.Errorf("graph: reading the resume offset from the session status: %w", err)
	}

	c.logger.Debug("resuming upload from offset",
		slog.String("path", namedLocalFile(content)),
		slog.Int64("offset", resumeOffset),
		slog.Int64("total", totalSize),
	)

	// Use the session URL from the status response (may differ from original).
	resumeSession := &UploadSession{
		UploadURL:      status.UploadURL,
		ExpirationTime: status.ExpirationTime,
	}

	return c.uploadChunksFrom(ctx, resumeSession, content, totalSize, resumeOffset, progress)
}

// isSessionGone reports whether err is the session status request answered
// 404 by the session URL itself, the one answer that says the session is gone.
func isSessionGone(err error) bool {
	var graphErr *GraphError

	return errors.As(err, &graphErr) && graphErr.StatusCode == http.StatusNotFound
}

// nextUploadOffset is the offset the session's status asks for next, of a
// file of totalSize bytes. ErrUploadSessionComplete says that it asks for
// none, or for the byte after the last one: everything is there.
// ErrUploadSessionUnusable says that it names no byte of this file.
func nextUploadOffset(status *UploadSessionStatus, totalSize int64) (int64, error) {
	if len(status.NextExpectedRanges) == 0 {
		return 0, ErrUploadSessionComplete
	}
	offset, err := parseNextExpectedRangeStart(status.NextExpectedRanges)
	if err != nil {
		return 0, fmt.Errorf("parsing nextExpectedRanges: %w: %w", ErrUploadSessionUnusable, err)
	}
	if offset == totalSize {
		return 0, ErrUploadSessionComplete
	}
	if offset > totalSize {
		return 0, fmt.Errorf("%w: nextExpectedRanges %d is past the end of the %d-byte file",
			ErrUploadSessionUnusable, offset, totalSize)
	}

	return offset, nil
}

func parseNextExpectedRangeStart(ranges []string) (int64, error) {
	if len(ranges) == 0 {
		return 0, errors.New("nextExpectedRanges empty")
	}

	rangeStr := strings.TrimSpace(ranges[0])
	start, _, found := strings.Cut(rangeStr, "-")
	if !found || start == "" {
		return 0, fmt.Errorf("invalid nextExpectedRanges entry %q", rangeStr)
	}

	offset, err := strconv.ParseInt(start, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid nextExpectedRanges entry %q: %w", rangeStr, err)
	}

	if offset < 0 {
		return 0, fmt.Errorf("invalid nextExpectedRanges entry %q: negative offset", rangeStr)
	}

	return offset, nil
}

// parseUploadSessionResponse parses the HTTP response from CreateUploadSession.
func (c *Client) parseUploadSessionResponse(resp *http.Response) (*UploadSession, error) {
	var usr uploadSessionResponse
	if decErr := json.NewDecoder(resp.Body).Decode(&usr); decErr != nil {
		return nil, fmt.Errorf("graph: decoding upload session response: %w", decErr)
	}

	uploadURL, err := c.validatedUploadURL(UploadURL(usr.UploadURL))
	if err != nil {
		return nil, err
	}

	expTime, parseErr := time.Parse(time.RFC3339, usr.ExpirationDateTime)
	if parseErr != nil {
		c.logger.Debug("invalid upload session expiration, using zero time",
			slog.String("raw", usr.ExpirationDateTime),
			slog.Any("error", parseErr),
		)
	}

	session := &UploadSession{
		UploadURL:      UploadURL(uploadURL),
		ExpirationTime: expTime,
	}

	c.logger.Debug("upload session created",
		slog.Time("expires", session.ExpirationTime),
	)

	return session, nil
}
