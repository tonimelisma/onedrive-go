package graph

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// emptyItem replaces the content of an existing file with none, by item ID in
// one PUT: an upload session cannot carry zero bytes. With no body to send it
// is an ordinary authenticated request.
//
// A non-empty ifMatch makes the overwrite conditional: Graph answers 412
// (ErrPreconditionFailed) when the item changed after the caller's
// preflight (L-02), instead of replacing another writer's edit.
func (c *Client) emptyItem(ctx context.Context, driveID driveid.ID, itemID, ifMatch string) (*Item, error) {
	c.logger.Debug("emptying an existing item",
		slog.String("drive_id", driveID.String()),
		slog.String("item_id", itemID),
		slog.String("if_match_etag", ifMatch),
	)

	path, err := itemRoute(driveID, itemID, "/content")
	if err != nil {
		return nil, err
	}

	headers := http.Header{headerContentType: {"application/octet-stream"}}
	if ifMatch != "" {
		headers.Set("If-Match", ifMatch)
	}
	resp, err := c.doRequest(ctx, http.MethodPut, path, nil, headers)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	return c.decodeMutatedItem(ctx, resp.Body, "emptying an item", func(ctx context.Context) (*Item, error) {
		return c.GetItem(ctx, driveID, itemID)
	})
}

// uploadChunkDesc names an upload fragment's request in errors and logs.
const uploadChunkDesc = "upload chunk"

// uploadChunk uploads a chunk of data to an upload session.
// Returns the completed Item plus complete=true on the final chunk (201/200).
// For intermediate chunks (202), it returns complete=false with a nil item.
// offset is the byte offset, length is the chunk size, total is the full file size.
// The session URL is pre-authenticated, so no Authorization header is sent.
// chunk must be an io.ReaderAt — each retry creates a fresh SectionReader to avoid
// racing with the HTTP transport's writeLoop goroutine from a previous attempt.
// progress, when it is not nil, is told the fragment's bytes as they are read
// for sending.
func (c *Client) uploadChunk(
	ctx context.Context, session *UploadSession, chunk io.ReaderAt,
	offset, length, total int64, progress ProgressFunc,
) (*Item, bool, error) {
	sent := newFragmentProgress(progress, offset, total)
	defer sent.stop()

	localPath := namedLocalFile(chunk)
	c.logger.Debug("uploading chunk",
		slog.String("path", localPath),
		slog.Int64("offset", offset),
		slog.Int64("length", length),
		slog.Int64("total", total),
	)

	contentRange := fmt.Sprintf("bytes %d-%d/%d", offset, offset+length-1, total)

	// A fragment whose body stops moving is abandoned after the stall
	// timeout and resumed through the session.
	ctx, watchdog := c.watchTransfer(ctx)
	defer watchdog.stop()

	resp, err := c.doPreAuth(ctx, uploadChunkDesc, func() (*http.Request, error) {
		// Fresh SectionReader per attempt — io.ReaderAt.ReadAt is goroutine-safe,
		// so no race with a previous attempt's transport writeLoop goroutine.
		// An abandoned read is safe for the same reason: it reads into the
		// local I/O goroutine's own buffer, and the next attempt reads the
		// file afresh. The file stays its owner's to close; an *os.File
		// closed while a read is stuck in it releases its descriptor when
		// that read returns.
		reader := sent.body(watchdog.localBody(io.NewSectionReader(chunk, 0, length), localPath))
		uploadURL, urlErr := c.validatedUploadURL(session.UploadURL)
		if urlErr != nil {
			return nil, urlErr
		}

		req, reqErr := http.NewRequestWithContext(ctx, http.MethodPut, uploadURL, reader)
		if reqErr != nil {
			return nil, fmt.Errorf("graph: creating chunk upload request: %w", reqErr)
		}

		req.Header.Set("Content-Range", contentRange)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("User-Agent", c.userAgent)
		req.ContentLength = length

		return req, nil
	})
	if err != nil {
		return nil, false, watchdog.explain(ctx, err)
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	return c.handleChunkResponse(resp, localPath, offset)
}

// handleChunkResponse processes the HTTP response from an upload chunk request.
// doPreAuth guarantees only 2xx responses reach this function — non-2xx
// (including 416 Range Not Satisfiable) are handled by doPreAuth and
// returned as *GraphError with appropriate sentinels (e.g., ErrRangeNotSatisfiable).
// 202 Accepted means intermediate chunk; 200/201 means upload complete with item data.
// localPath and offset name the chunk in the records.
func (c *Client) handleChunkResponse(resp *http.Response, localPath string, offset int64) (*Item, bool, error) {
	switch resp.StatusCode {
	case http.StatusAccepted:
		// Intermediate chunk accepted. Drain body to reuse connection.
		if _, drainErr := io.Copy(io.Discard, resp.Body); drainErr != nil {
			return nil, false, fmt.Errorf("graph: draining chunk response body: %w", drainErr)
		}

		c.logger.Debug("intermediate chunk accepted",
			slog.String("path", localPath),
			slog.Int64("offset", offset),
			slog.String("request_id", resp.Header.Get("request-id")),
		)

		return nil, false, nil

	case http.StatusOK, http.StatusCreated:
		// Upload complete — response should contain the created/updated item.
		// Without it the content has still landed: the caller looks it up.
		item, hasItem, decErr := c.decodeItemBody(resp.Body, "final chunk")
		if decErr != nil {
			return nil, false, decErr
		}

		if !hasItem {
			return nil, false, ErrUploadCompletedWithoutItem
		}

		c.logger.Debug("final chunk accepted",
			slog.String("path", localPath),
			slog.Int64("offset", offset),
			slog.String("item_id", item.ID),
			slog.String("item_name", item.Name),
		)

		return item, true, nil

	default:
		// Unexpected 2xx status (e.g., 204, 206). doPreAuth filters non-2xx.
		// The body is read up to maxErrBodySize; only a body within that
		// bound lets the connection be reused.
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrBodySize))
		if readErr != nil {
			c.logBodyReadFailure(http.MethodPut, preAuthLogTarget(uploadChunkDesc), resp, readErr)

			return nil, false, fmt.Errorf("graph: reading unexpected chunk response body: %w", readErr)
		}

		// The record names the request, the answer's request ID and the
		// body's size and kind, never the body: it is server output, which
		// neither the log nor the returned error carries.
		c.logger.Debug("chunk upload returned unexpected 2xx status",
			slog.String("method", http.MethodPut),
			slog.String("path", preAuthLogTarget(uploadChunkDesc)),
			slog.Int("status", resp.StatusCode),
			slog.String("request_id", resp.Header.Get("request-id")),
			slog.Int("body_bytes", len(body)),
			slog.String("body_kind", errorBodyKind(body)),
		)

		return nil, false, fmt.Errorf("graph: chunk upload unexpected status %d", resp.StatusCode)
	}
}

// UploadToItem overwrites an existing file by item ID. Like Upload, every
// non-empty overwrite goes through a session carrying fileSystemInfo and only
// a zero-byte overwrite is PUT and then PATCHed, with the same
// *MtimeNotAppliedError contract.
//
// A non-empty ifMatch (the eTag the caller's preflight read) makes the
// overwrite conditional on both routes (L-02): a remote edit after the
// preflight answers 412 instead of being replaced.
func (c *Client) UploadToItem(
	ctx context.Context, driveID driveid.ID, itemID, ifMatch string,
	content io.ReaderAt, size int64, mtime time.Time, progress ProgressFunc,
) (*Item, error) {
	if size == 0 {
		item, err := c.emptyItem(ctx, driveID, itemID, ifMatch)
		if err != nil {
			return nil, err
		}

		return c.finalizeSimpleUpload(ctx, driveID, item, mtime)
	}

	return c.chunkedUploadToExistingItem(ctx, driveID, itemID, ifMatch, content, size, mtime, progress)
}

// MtimeNotAppliedError reports a zero-byte upload whose content landed but
// whose follow-on fileSystemInfo PATCH failed. Item is the uploaded item: the
// content is on OneDrive, so callers record it as uploaded rather than
// uploading it again (each retry made one more version), and treat only the
// modified time as not applied.
type MtimeNotAppliedError struct {
	Item *Item
	Err  error
}

func (e *MtimeNotAppliedError) Error() string {
	return "graph: setting mtime after simple upload: " + e.Err.Error()
}

func (e *MtimeNotAppliedError) Unwrap() error {
	return e.Err
}

func (c *Client) finalizeSimpleUpload(
	ctx context.Context,
	driveID driveid.ID,
	item *Item,
	mtime time.Time,
) (*Item, error) {
	// Simple upload (PUT /content) cannot include fileSystemInfo in the
	// request body. Post-upload PATCH preserves local mtime on the server,
	// preventing mtime mismatch on the next sync pass.
	if mtime.IsZero() {
		return item, nil
	}

	patched, patchErr := doDocumentedGraphQuirkRetry(ctx, c, documentedGraphQuirkSpec{
		name:   QuirkSimpleUploadMtimeTransient404,
		policy: c.policies.simpleUploadMtime,
		match:  isTransientSimpleUploadMtimeError,
	}, func() (*Item, error) {
		return c.UpdateFileSystemInfo(ctx, driveID, item.ID, mtime)
	})
	if patchErr != nil {
		return item, &MtimeNotAppliedError{Item: item, Err: patchErr}
	}

	return patched, nil
}

// chunkedUploadToExistingItem uploads content through a session on itemID
// (conditional on ifMatch when set) and cancels the session on any error.
func (c *Client) chunkedUploadToExistingItem(
	ctx context.Context, driveID driveid.ID, itemID, ifMatch string,
	content io.ReaderAt, size int64, mtime time.Time, progress ProgressFunc,
) (*Item, error) {
	session, err := c.CreateUploadSessionForItem(ctx, driveID, itemID, ifMatch, size, mtime)
	if err != nil {
		return nil, err
	}

	item, err := c.uploadAllChunks(ctx, session, content, size, progress)
	if err != nil {
		c.logger.Debug("canceling the upload session after a failed upload",
			slog.String("drive_id", driveID.String()),
			slog.String("item_id", itemID),
			slog.Any("error", err),
		)

		cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), SessionCancelTimeout)
		defer cancel()

		cancelErr := c.CancelUploadSession(cancelCtx, session)
		if cancelErr != nil {
			// Best-effort cleanup the user cannot act on; the upload error
			// returned below is the report.
			c.logger.Debug("failed to cancel upload session after error",
				slog.String("item_id", itemID),
				slog.Any("error", cancelErr),
			)
		}

		return nil, err
	}

	return item, nil
}

// uploadAllChunks uploads all chunks of a file to an upload session.
// Returns the completed Item from the final chunk response.
func (c *Client) uploadAllChunks(
	ctx context.Context, session *UploadSession,
	content io.ReaderAt, size int64, progress ProgressFunc,
) (*Item, error) {
	return c.uploadChunksFrom(ctx, session, content, size, 0, progress)
}

// uploadChunksFrom uploads chunks starting at startOffset. Shared by
// uploadAllChunks (startOffset=0) and ResumeUpload (startOffset=resumeOffset).
func (c *Client) uploadChunksFrom(
	ctx context.Context, session *UploadSession,
	content io.ReaderAt, totalSize, startOffset int64, progress ProgressFunc,
) (*Item, error) {
	if totalSize == 0 {
		return nil, errors.New("graph: cannot upload zero-size file via chunked upload")
	}

	var lastItem *Item

	for offset := startOffset; offset < totalSize; {
		chunkSize := int64(ChunkedUploadChunkSize)
		if offset+chunkSize > totalSize {
			chunkSize = totalSize - offset
		}

		chunk := io.NewSectionReader(content, offset, chunkSize)

		item, complete, err := c.uploadChunk(ctx, session, chunk, offset, chunkSize, totalSize, progress)
		if err != nil {
			if errors.Is(err, ErrRangeNotSatisfiable) {
				recoveredOffset, recoverErr := c.recoverUploadChunkOffset(ctx, session, offset, totalSize)
				if recoverErr != nil {
					// A refused range can mean the bytes are already there:
					// the answer to the first send was lost.
					if offset+chunkSize == totalSize || errors.Is(recoverErr, ErrUploadSessionComplete) {
						return nil, &FinalFragmentError{Err: recoverErr}
					}

					return nil, recoverErr
				}

				offset = recoveredOffset
				if progress != nil {
					progress(offset, totalSize)
				}

				continue
			}

			if offset+chunkSize == totalSize && !errors.Is(err, errRequestNotSent) {
				// The last fragment may have committed even though its answer
				// was lost or slow (a large file's commit can outlast the
				// response-header timeout). The caller looks the item up
				// before uploading again. One that never left cannot
				// have committed anything: its failure is a plain one.
				return nil, fmt.Errorf("graph: uploading final chunk at offset %d: %w", offset,
					&FinalFragmentError{Err: err})
			}

			return nil, fmt.Errorf("graph: uploading chunk at offset %d: %w", offset, err)
		}

		offset += chunkSize

		if progress != nil {
			progress(offset, totalSize)
		}

		if complete {
			lastItem = item
		}
	}

	if lastItem == nil {
		return nil, errors.New("graph: upload completed all chunks but received no final item")
	}

	return lastItem, nil
}

func (c *Client) recoverUploadChunkOffset(
	ctx context.Context, session *UploadSession, currentOffset, totalSize int64,
) (int64, error) {
	c.logger.Debug("upload chunk range mismatch, querying session status",
		slog.Int64("offset", currentOffset),
	)

	status, err := c.QueryUploadSession(ctx, session)
	if err != nil {
		return 0, fmt.Errorf("graph: querying session status after 416 at offset %d: %w", currentOffset, err)
	}

	if len(status.NextExpectedRanges) == 0 {
		return 0, fmt.Errorf("graph: querying session status after 416 at offset %d: %w", currentOffset, ErrUploadSessionComplete)
	}

	recoveredOffset, err := parseNextExpectedRangeStart(status.NextExpectedRanges)
	if err != nil {
		return 0, fmt.Errorf("graph: parsing nextExpectedRanges after 416 at offset %d: %w: %w", currentOffset, ErrUploadSessionUnusable, err)
	}

	if recoveredOffset == totalSize {
		return 0, fmt.Errorf("graph: querying session status after 416 at offset %d: %w", currentOffset, ErrUploadSessionComplete)
	}

	// A recovered offset past the end ended the loop with "no final item"
	// and a confusing error (RCL-044).
	if recoveredOffset > totalSize {
		return 0, fmt.Errorf("%w: nextExpectedRanges %d is past the end of the %d-byte file",
			ErrUploadSessionUnusable, recoveredOffset, totalSize)
	}

	if recoveredOffset <= currentOffset {
		return 0, fmt.Errorf("%w: nextExpectedRanges did not advance after 416: current=%d next=%d",
			ErrUploadSessionUnusable, currentOffset, recoveredOffset)
	}

	session.UploadURL = status.UploadURL
	session.ExpirationTime = status.ExpirationTime

	c.logger.Debug("upload session recovered authoritative offset after 416",
		slog.Int64("current_offset", currentOffset),
		slog.Int64("recovered_offset", recoveredOffset),
	)

	return recoveredOffset, nil
}

// FinalFragmentError marks a failure of an upload's last fragment. The
// server may have committed the file anyway, so the upload is uncertain
// rather than failed.
type FinalFragmentError struct {
	Err error
}

func (e *FinalFragmentError) Error() string { return "final fragment: " + e.Err.Error() }

func (e *FinalFragmentError) Unwrap() error { return e.Err }

// IsFinalFragmentUncertain reports whether err is a final-fragment failure
// whose upload may nevertheless have committed.
func IsFinalFragmentUncertain(err error) bool {
	var finalErr *FinalFragmentError
	return errors.As(err, &finalErr)
}

// UploadFromSession uploads all chunks for an existing upload session.
// Unlike chunkedUploadToExistingItem, the caller manages session lifecycle
// including cancellation on permanent failure. This allows callers to persist
// session state for resume across process restarts.
func (c *Client) UploadFromSession(
	ctx context.Context, session *UploadSession,
	content io.ReaderAt, totalSize int64, progress ProgressFunc,
) (*Item, error) {
	return c.uploadAllChunks(ctx, session, content, totalSize, progress)
}
