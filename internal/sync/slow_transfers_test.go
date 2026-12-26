package sync

import (
	"context"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// slowTransfers makes the transfers of client, which is remote's, take time:
// wait is called after the first byte of each and ends it with an error. A new
// file is on OneDrive, empty, before its first byte is sent, and goes again when
// the content does not follow, as with graph.UploadCreating, unless leaves says
// that the request to remove it is lost.
func slowTransfers(
	t *testing.T, client *syncfixture.EngineMockClient, remote *moveScenarioRemote,
	wait func(ctx context.Context, size int64) error, leaves func() bool,
) {
	t.Helper()

	client.UploadCreatingFn = func(
		ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
	) (*graph.Item, error) {
		created, err := remote.uploadCreating(t, parentID, name, strings.NewReader(""), 0, nil)
		if err != nil || size == 0 {
			return created, err
		}
		remote.mu.Lock()
		remote.uploadBegunLocked(created.ID)
		remote.mu.Unlock()
		if onCreated != nil {
			if err = onCreated(created); err != nil {
				return nil, &graph.CreatedItemError{Item: created, Err: err}
			}
		}
		item, err := remote.uploadToItem(t, created.ID, created.ETag, &slowReader{ReaderAt: content, wait: func() error { return wait(ctx, size) }}, size)
		if err != nil {
			return nil, &graph.CreatedItemError{Item: created, Err: err, Removed: !leaves() && remote.deleteItem(created.ID, created.ETag) == nil}
		}

		return item, nil
	}
	overwrite := client.UploadToItemFn
	client.UploadToItemFn = func(
		ctx context.Context, driveID driveid.ID, itemID, ifMatch string, content io.ReaderAt, size int64,
		mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		return overwrite(ctx, driveID, itemID, ifMatch, &slowReader{ReaderAt: content, wait: func() error { return wait(ctx, size) }}, size, mtime, progress)
	}
	client.DownloadFn = func(ctx context.Context, _ driveid.ID, itemID string, to io.Writer) (int64, error) {
		return remote.download(itemID, &slowWriter{Writer: to, wait: func(size int64) error { return wait(ctx, size) }})
	}
}

type slowReader struct {
	io.ReaderAt
	wait func() error
}

func (r *slowReader) ReadAt(p []byte, off int64) (int, error) {
	if off == 0 && len(p) > 1 {
		if _, err := r.ReaderAt.ReadAt(p[:1], 0); err != nil {
			return 0, fmt.Errorf("the first byte: %w", err)
		}
		if err := r.wait(); err != nil {
			return 0, err
		}
	}

	return r.ReaderAt.ReadAt(p, off) //nolint:wrapcheck // a reader hands io.EOF on as it is
}

type slowWriter struct {
	io.Writer
	wait func(size int64) error
}

func (w *slowWriter) Write(p []byte) (int, error) {
	first := p[:min(1, len(p))]
	if n, err := w.Writer.Write(first); err != nil {
		return n, fmt.Errorf("the first byte: %w", err)
	}
	if err := w.wait(int64(len(p))); err != nil {
		return len(first), err
	}
	n, err := w.Writer.Write(p[len(first):])
	if err != nil {
		err = fmt.Errorf("the rest: %w", err)
	}

	return len(first) + n, err
}
