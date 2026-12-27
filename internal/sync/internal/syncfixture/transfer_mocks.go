package syncfixture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

var (
	_ driveops.Downloader = (*EngineMockClient)(nil)
	_ driveops.Downloader = (*ExecutorMockDownloader)(nil)
	_ driveops.Downloader = (*WorkerMockDownloader)(nil)
	_ driveops.Uploader   = (*EngineMockClient)(nil)
	_ driveops.Uploader   = (*ExecutorMockUploader)(nil)
	_ driveops.Uploader   = (*WorkerMockUploader)(nil)
	_ driveops.Uploader   = (*CreatingTestUploader)(nil)
)

// noUploadSessions fails every request for an upload session, and every
// removal of an empty item. A fake uploader without its own embeds it: a test
// whose upload gets there says so instead of taking another route.
type noUploadSessions struct{}

func (noUploadSessions) CreateUploadSession(
	context.Context, driveid.ID, string, string, int64, time.Time,
) (*graph.UploadSession, error) {
	return nil, errors.New("CreateUploadSession not mocked")
}

func (noUploadSessions) CreateUploadSessionForItem(
	context.Context, driveid.ID, string, string, int64, time.Time,
) (*graph.UploadSession, error) {
	return nil, errors.New("CreateUploadSessionForItem not mocked")
}

func (noUploadSessions) UploadFromSession(
	context.Context, *graph.UploadSession, io.ReaderAt, int64, graph.ProgressFunc,
) (*graph.Item, error) {
	return nil, errors.New("UploadFromSession not mocked")
}

func (noUploadSessions) ResumeUpload(
	context.Context, *graph.UploadSession, io.ReaderAt, int64, graph.ProgressFunc,
) (*graph.Item, error) {
	return nil, errors.New("ResumeUpload not mocked")
}

func (noUploadSessions) CancelUploadSession(context.Context, *graph.UploadSession) error {
	return errors.New("CancelUploadSession not mocked")
}

func (noUploadSessions) RemoveEmptyItem(context.Context, driveid.ID, string, graph.Place) (bool, error) {
	return false, errors.New("RemoveEmptyItem not mocked")
}

// noItemReads fails every read of an item an upload wrote.
type noItemReads struct{}

func (noItemReads) GetItem(context.Context, driveid.ID, string) (*graph.Item, error) {
	return nil, errors.New("GetItem not mocked")
}

func (noItemReads) GetChildByName(context.Context, driveid.ID, string, string) (*graph.Item, error) {
	return nil, errors.New("GetChildByName not mocked")
}

func (noItemReads) ListChildrenPages(context.Context, driveid.ID, string, graph.ChildrenPageFunc) error {
	return errors.New("ListChildrenPages not mocked")
}

// downloadFunc is a fake's whole-file download.
type downloadFunc func(ctx context.Context, driveID driveid.ID, itemID string, w io.Writer) (int64, error)

// downloadRange answers a range request from the whole file download serves:
// the bytes from offset on, also those before a download that fails part way.
func downloadRange(
	ctx context.Context, download downloadFunc, driveID driveid.ID, itemID string, w io.Writer, offset int64,
) (int64, error) {
	var whole bytes.Buffer
	_, downloadErr := download(ctx, driveID, itemID, &whole)
	if int64(whole.Len()) <= offset {
		if downloadErr == nil {
			downloadErr = fmt.Errorf("%w: it starts at %d of %d bytes", graph.ErrRangeNotSatisfiable, offset, whole.Len())
		}

		return 0, downloadErr
	}
	n, err := w.Write(whole.Bytes()[offset:])
	if err != nil {
		return int64(n), fmt.Errorf("writing the range: %w", err)
	}

	return int64(n), downloadErr
}

// DownloadRange answers from the file Download serves.
func (m *EngineMockClient) DownloadRange(
	ctx context.Context, driveID driveid.ID, itemID string, w io.Writer, offset int64, _ graph.DownloadVersion,
) (int64, error) {
	return downloadRange(ctx, m.Download, driveID, itemID, w, offset)
}

// DownloadRange answers from the file Download serves.
func (m *ExecutorMockDownloader) DownloadRange(
	ctx context.Context, driveID driveid.ID, itemID string, w io.Writer, offset int64, _ graph.DownloadVersion,
) (int64, error) {
	return downloadRange(ctx, m.Download, driveID, itemID, w, offset)
}

// DownloadRange answers from the file Download serves.
func (m *WorkerMockDownloader) DownloadRange(
	ctx context.Context, driveID driveid.ID, itemID string, w io.Writer, offset int64, _ graph.DownloadVersion,
) (int64, error) {
	return downloadRange(ctx, m.Download, driveID, itemID, w, offset)
}

// UploadCreating is Upload: the fake makes no empty item first.
func (m *ExecutorMockUploader) UploadCreating(
	ctx context.Context, driveID driveid.ID, parentID, name string,
	content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc, _ graph.CreatedFunc,
) (*graph.Item, error) {
	return m.Upload(ctx, driveID, parentID, name, content, size, mtime, progress)
}

// UploadCreating is Upload: the fake makes no empty item first.
func (m *WorkerMockUploader) UploadCreating(
	ctx context.Context, driveID driveid.ID, parentID, name string,
	content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc, _ graph.CreatedFunc,
) (*graph.Item, error) {
	return m.Upload(ctx, driveID, parentID, name, content, size, mtime, progress)
}

func (m *WorkerMockUploader) UploadToItem(
	context.Context, driveid.ID, string, string, io.ReaderAt, int64, time.Time, graph.ProgressFunc,
) (*graph.Item, error) {
	return nil, errors.New("UploadToItem not mocked")
}
