package driveops

import (
	"context"
	"io"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

var (
	_ Downloader = (*graph.Client)(nil)
	_ Uploader   = (*graph.Client)(nil)
)

// Downloader streams a remote file by item ID, whole or from a byte offset.
// A range is bound to the remote version the partial file holds.
type Downloader interface {
	Download(ctx context.Context, driveID driveid.ID, itemID string, w io.Writer) (int64, error)
	DownloadRange(
		ctx context.Context, driveID driveid.ID, itemID string,
		w io.Writer, offset int64, version graph.DownloadVersion,
	) (int64, error)
}

// Uploader is what a transfer needs of the Graph client to send a file, go
// on with an interrupted one and settle one whose outcome it does not know.
// content must be an io.ReaderAt for retry safety.
type Uploader interface {
	// Upload creates or replaces the file name in a folder, deciding itself
	// between one request and an upload session.
	Upload(
		ctx context.Context, driveID driveid.ID, parentID, name string,
		content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error)
	// UploadCreating creates a new file and uploads its content, calling
	// onCreated after the empty item exists and before any content is sent.
	UploadCreating(
		ctx context.Context, driveID driveid.ID, parentID, name string,
		content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc, onCreated graph.CreatedFunc,
	) (*graph.Item, error)
	// UploadToItem overwrites an existing item by item ID. A non-empty
	// ifMatch makes the overwrite conditional on that eTag (412 otherwise).
	UploadToItem(
		ctx context.Context, driveID driveid.ID, itemID, ifMatch string,
		content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error)
	// RemoveEmptyItem removes the empty item a failed create left: it reads
	// the item and deletes it only while it is still empty, conditional on
	// the eTag just read, and reads again when that eTag moved in between (a
	// bounded number of times). removed is true when the item is gone.
	RemoveEmptyItem(ctx context.Context, driveID driveid.ID, itemID string) (removed bool, err error)

	uploadSessions
	itemReader
}

// uploadSessions opens the upload sessions the transfer manager records, so
// that a large file goes on after a crash, sends content through them and
// cancels them.
type uploadSessions interface {
	CreateUploadSession(
		ctx context.Context, driveID driveid.ID, parentID, name string,
		size int64, mtime time.Time,
	) (*graph.UploadSession, error)
	CreateUploadSessionForItem(
		ctx context.Context, driveID driveid.ID, itemID, ifMatch string,
		size int64, mtime time.Time,
	) (*graph.UploadSession, error)
	UploadFromSession(
		ctx context.Context, session *graph.UploadSession,
		content io.ReaderAt, totalSize int64, progress graph.ProgressFunc,
	) (*graph.Item, error)
	ResumeUpload(
		ctx context.Context, session *graph.UploadSession,
		content io.ReaderAt, totalSize int64, progress graph.ProgressFunc,
	) (*graph.Item, error)
	CancelUploadSession(ctx context.Context, session *graph.UploadSession) error
}

// itemReader reads remote items back after a transfer: by ID, or by name in
// a folder.
type itemReader interface {
	GetItem(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error)
	ChildLookup
}

// PathConvergence owns post-success path settling for one mounted drive/root
// session. Callers use it after successful mutations when Graph can lag on
// follow-on path reads or path-authoritative delete routes.
type PathConvergence interface {
	WaitPathVisible(ctx context.Context, remotePath string) (*graph.Item, error)
}
