package driveops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/perf"
)

// UploadOpts configures a single upload operation.
type UploadOpts struct {
	Mtime        time.Time
	Progress     graph.ProgressFunc
	ExpectedHash string
	// PlannedRemoteETag is the eTag the overwritten item had when the
	// upload was planned. An uncertain upload adopts a hashless or enriched
	// item only when its eTag moved on from this one.
	PlannedRemoteETag string
	// IfMatch, when set, makes an overwrite by item ID conditional on this
	// eTag: Graph answers 412 (graph.ErrPreconditionFailed) if the item
	// changed after the caller's preflight read it, so a remote edit made
	// during a long upload is not silently replaced (L-02). Sync
	// passes the eTag its live preflight saw, not PlannedRemoteETag: a
	// planned remote move bumps the eTag before the content upload.
	IfMatch string
	// OnCreated, when set, runs after a new file's empty item exists and
	// before its content is sent, with that item's ID and eTag. Sync records
	// the pending create durably there (R-5.6.15); an error aborts the upload
	// and removes the empty item.
	OnCreated                func(itemID string) error
	HashMismatchError        func(localPath, expectedHash, actualHash string) error
	ValidateSourceBeforeRead func() error
	// Changes, when set, is told true before a request that changes OneDrive is
	// made or its last byte sent, and false when content is sent that changes
	// nothing there yet. An error ends the upload. Calls can repeat.
	Changes func(changes bool) error
}

func (opts *UploadOpts) changes(changes bool) error {
	if opts.Changes == nil {
		return nil
	}

	return opts.Changes(changes)
}

// UploadResult reports the outcome of a successful upload.
type UploadResult struct {
	Item      *graph.Item
	LocalHash string
	Size      int64
	Mtime     time.Time
}

// persistedSessionMinSize is the size above which an upload's session is
// persisted for cross-restart resume. Smaller files still upload through a
// session (for atomic fileSystemInfo), but re-sending at most 4 MiB costs
// less than a session record's bookkeeping.
const persistedSessionMinSize = 4 * 1024 * 1024

type validatingReaderAt struct {
	io.ReaderAt
	opts *UploadOpts
	size int64
}

var _ graph.PacedContent = validatingReaderAt{}

// AwaitRead implements graph.PacedContent: the read of the last byte is what changes
// OneDrive.
func (r validatingReaderAt) AwaitRead(off, n int64) error { return r.opts.changes(off+n >= r.size) }

func (r validatingReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if err := r.AwaitRead(off, int64(len(p))); err != nil {
		return 0, err
	}
	if r.opts.ValidateSourceBeforeRead != nil {
		if err := r.opts.ValidateSourceBeforeRead(); err != nil {
			return 0, fmt.Errorf("validating upload source before read: %w", err)
		}
	}

	n, err := r.ReaderAt.ReadAt(p, off)
	if err != nil {
		return n, fmt.Errorf("reading upload source at offset %d: %w", off, err)
	}

	return n, nil
}

// uploadMtime is the modification time an upload, a create or an overwrite,
// sets on OneDrive: the caller's, or else the local file's own.
func uploadMtime(info os.FileInfo, opts UploadOpts) time.Time {
	if opts.Mtime.IsZero() {
		return info.ModTime()
	}

	return opts.Mtime
}

func uploadHashMismatchError(opts UploadOpts, localPath, actualHash string) error {
	if opts.HashMismatchError != nil {
		return opts.HashMismatchError(localPath, opts.ExpectedHash, actualHash)
	}

	return fmt.Errorf("upload source hash changed: expected %s got %s", opts.ExpectedHash, actualHash)
}

func validateUploadSourceBeforeRead(opts UploadOpts) error {
	if opts.ValidateSourceBeforeRead == nil {
		return nil
	}

	return opts.ValidateSourceBeforeRead()
}

func validateUploadExpectedHash(opts UploadOpts, localPath, localHash string) error {
	if opts.ExpectedHash == "" || localHash == opts.ExpectedHash {
		return nil
	}

	return uploadHashMismatchError(opts, localPath, localHash)
}

// send sends the upload's content: through a recorded session when the file is
// large enough to resume, otherwise in one call of the Graph client.
func (tm *TransferManager) send(ctx context.Context, up *upload) (*graph.Item, error) {
	if up.sent.size > persistedSessionMinSize && tm.sessionStore != nil {
		return tm.persistedSessionUpload(ctx, up)
	}

	tm.logger.Debug("uploading without a resumable record",
		slog.String("path", up.localPath),
		slog.Int64("size", up.sent.size),
		slog.Bool("session_store", tm.sessionStore != nil),
	)

	var (
		item *graph.Item
		err  error
		to   = up.target
	)
	switch {
	case to.itemID != "":
		item, err = tm.uploads.UploadToItem(
			ctx, to.driveID, to.itemID, up.opts.IfMatch, up.content, up.sent.size, up.sent.mtime, up.opts.Progress)
	case up.opts.OnCreated != nil:
		item, err = tm.uploads.UploadCreating(
			ctx, to.driveID, to.parentID, to.name, up.content, up.sent.size, up.sent.mtime, up.opts.Progress,
			func(created *graph.Item) error { return up.opts.OnCreated(created.ID) })
	default:
		item, err = tm.uploads.Upload(
			ctx, to.driveID, to.parentID, to.name, up.content, up.sent.size, up.sent.mtime, up.opts.Progress)
	}

	return tm.uploadedItemOrError(up.localPath, item, err)
}

// uploadedItemOrError separates "the content landed but the mtime did not"
// from a failed upload. Failing that upload re-sent content that was already
// on OneDrive, one more version per attempt, and still never set the mtime.
func (tm *TransferManager) uploadedItemOrError(localPath string, item *graph.Item, err error) (*graph.Item, error) {
	if err == nil {
		return item, nil
	}

	var mtimeErr *graph.MtimeNotAppliedError
	if errors.As(err, &mtimeErr) && mtimeErr.Item != nil {
		tm.logger.Warn("uploaded the file, but OneDrive didn't accept its modified time",
			slog.String("path", localPath),
			slog.Any("error", mtimeErr.Err),
		)

		return mtimeErr.Item, nil
	}

	return nil, fmt.Errorf("sending the file: %w", err)
}

// recordUpload logs one finished upload, a create or an overwrite, of sent as
// item, and counts it in the command's performance collector, when ctx carries
// one.
func (tm *TransferManager) recordUpload(
	ctx context.Context, localPath string, sent uploadedContent, item *graph.Item, startedAt time.Time,
) {
	elapsed := time.Since(startedAt)
	tm.logger.Debug("upload complete",
		slog.String("path", localPath),
		slog.String("item_id", item.ID),
		slog.Int64("size", sent.size),
		slog.String("local_hash", sent.quickXorHash),
		slog.String("remote_hash", item.QuickXorHash),
		slog.String("item_etag", item.ETag),
		slog.Duration("duration", elapsed),
	)
	collector := perf.FromContext(ctx)
	if collector == nil {
		return
	}

	collector.RecordTransfer(perf.TransferKindUpload, sent.size, elapsed)
	collector.AddCommandItems(1)
	collector.AddCommandBytes(sent.size)
}

// prepareUploadSource stats localPath, checks the source and the size limit,
// hashes the file, checks the expected hash and the source again, and opens
// the file for the upload, in that order. It returns the file with what the
// upload sends of it under name.
// The caller closes the returned file. localpath names the path in a failure
// of the file; no failure here names it again.
func (tm *TransferManager) prepareUploadSource(
	ctx context.Context, name, localPath string, opts UploadOpts,
) (*os.File, uploadedContent, error) {
	info, err := localpath.Stat(localPath)
	if err != nil {
		return nil, uploadedContent{}, err //nolint:wrapcheck // localpath names the stat and the path
	}
	if validationErr := validateUploadSourceBeforeRead(opts); validationErr != nil {
		return nil, uploadedContent{}, validationErr
	}

	size := info.Size()
	if size > MaxOneDriveFileSize {
		return nil, uploadedContent{}, fileTooLargeForOneDriveError(size)
	}

	// Hash the file first (opens, reads, closes internally). The hash is
	// needed before upload starts for session record matching. The file is
	// then re-opened below for the actual upload. This double-open is
	// intentional: hashing consumes an io.Reader sequentially, while upload
	// requires io.ReaderAt for random-access (session-based resume).
	hashStarted := time.Now()
	localHash, err := tm.hashFunc(ctx, localPath)
	if err != nil {
		return nil, uploadedContent{}, err
	}
	tm.logger.Debug("hashed the upload source",
		slog.String("path", localPath),
		slog.Int64("size", size),
		slog.String("local_hash", localHash),
		slog.String("expected_hash", opts.ExpectedHash),
		slog.Time("mtime", info.ModTime()),
		slog.Duration("duration", time.Since(hashStarted)),
	)
	if validationErr := validateUploadExpectedHash(opts, localPath, localHash); validationErr != nil {
		return nil, uploadedContent{}, validationErr
	}
	if validationErr := validateUploadSourceBeforeRead(opts); validationErr != nil {
		return nil, uploadedContent{}, validationErr
	}

	f, err := localpath.OpenRegular(localPath)
	if err != nil {
		return nil, uploadedContent{}, err //nolint:wrapcheck // localpath names the open and the path
	}

	return f, uploadedContent{
		size: size, quickXorHash: localHash, name: name, mtime: uploadMtime(info, opts), planETag: opts.PlannedRemoteETag,
	}, nil
}

// UploadFile uploads a local file to OneDrive as a new file. The session of a
// large file is recorded when a SessionStore is available, so the upload
// resumes after a crash.
func (tm *TransferManager) UploadFile(
	ctx context.Context, driveID driveid.ID, parentID, name, localPath string, opts UploadOpts,
) (*UploadResult, error) {
	switch {
	case parentID == "":
		return nil, errors.New("upload: parent ID must not be empty")
	case name == "":
		return nil, errors.New("upload: file name must not be empty")
	}

	return tm.upload(ctx, uploadTarget{driveID: driveID, parentID: parentID, name: name}, name, localPath, opts)
}

// UploadFileToItem overwrites an existing remote file identified by item ID,
// as UploadFile creates one.
func (tm *TransferManager) UploadFileToItem(
	ctx context.Context, driveID driveid.ID, itemID, localPath string, opts UploadOpts,
) (*UploadResult, error) {
	if itemID == "" {
		return nil, errors.New("upload: item ID must not be empty")
	}

	return tm.upload(ctx, uploadTarget{driveID: driveID, itemID: itemID}, filepath.Base(localPath), localPath, opts)
}

// upload sends localPath to target and returns the verified item. name is
// what the file is called there.
func (tm *TransferManager) upload(
	ctx context.Context, target uploadTarget, name, localPath string, opts UploadOpts,
) (*UploadResult, error) {
	startedAt := time.Now()

	if localPath == "" {
		return nil, errors.New("upload: local path must not be empty")
	}

	tm.logger.Debug("uploading a file",
		slog.String("drive_id", target.driveID.String()),
		slog.String("path", localPath),
		slog.String("parent_id", target.parentID),
		slog.String("name", name),
		slog.String("item_id", target.itemID),
		slog.String("if_match_etag", opts.IfMatch),
		slog.String("planned_etag", opts.PlannedRemoteETag),
	)

	file, sent, err := tm.prepareUploadSource(ctx, name, localPath, opts)
	if err != nil {
		return nil, err
	}
	defer file.Close() //nolint:errcheck // the file is opened read-only for upload; there is nothing buffered to flush

	if target.itemID == "" || sent.size == 0 {
		if changeErr := opts.changes(true); changeErr != nil {
			return nil, changeErr
		}
	}
	up := &upload{
		target: target, localPath: localPath, opts: opts, sent: sent,
		content: validatingReaderAt{ReaderAt: file, opts: &opts, size: sent.size},
	}
	item, err := tm.send(ctx, up)
	if err != nil && up.verdict != "" && up.verdict != sessionLanded {
		return nil, err // judgeSession looked the item up already
	}
	item, err = tm.settleUploadedItem(ctx, target, sent, localPath, item, err)
	if err != nil {
		return nil, err
	}

	tm.recordUpload(ctx, localPath, sent, item, startedAt)

	return &UploadResult{Item: item, LocalHash: sent.quickXorHash, Size: sent.size, Mtime: sent.mtime}, nil
}

// deleteSession removes an upload session file, logging on failure. Callers
// use a fire-and-forget pattern since session deletion failures are non-fatal
// (worst case: a stale session file is retried next time).
func (tm *TransferManager) deleteSession(driveID, key string) {
	if err := tm.sessionStore.Delete(driveID, key); err != nil {
		tm.logger.Warn("failed to delete session file",
			slog.String("key", key),
			slog.Any("error", err),
		)

		return
	}
	tm.logger.Debug("deleted the upload session record", slog.String("key", key))
}

// fileTooLargeForOneDriveError gives the file's size in human units; the
// sentinel supplies the limit, so the limit is stated once, and the caller
// names the file.
func fileTooLargeForOneDriveError(size int64) error {
	return fmt.Errorf("the file is %s: %w", humanunit.Size(size), ErrFileExceedsOneDriveLimit)
}
