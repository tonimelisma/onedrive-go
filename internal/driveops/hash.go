package driveops

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/pkg/quickxorhash"
)

// hashReadChunkSize is how much a hash reads between two cancellation checks.
// One check per MiB costs nothing next to the read itself, and a canceled hash
// of a multi-gigabyte file stops within one chunk instead of at the end of the
// file (R-6.3.6).
const hashReadChunkSize = 1 << 20

// ComputeQuickXorHashContext computes the QuickXorHash of a file and returns
// the base64-encoded digest. It streams in constant memory and returns
// ctx.Err() once ctx is canceled, checked between chunks, so a shutdown or a
// canceled upload does not wait for a whole-file read to finish. Every caller
// that hashes on a worker, on the watch event loop or in a scan uses this
// form. Its failure names no path of its own: the open names the path, and a
// read's os error the file it read.
func ComputeQuickXorHashContext(ctx context.Context, fsPath string) (string, error) {
	f, err := localpath.OpenRegular(fsPath)
	if err != nil {
		return "", fmt.Errorf("hashing: %w", err)
	}
	defer f.Close() //nolint:errcheck // the file is opened read-only for hashing; there is nothing buffered to flush

	hash, err := ComputeQuickXorHashFromReaderContext(ctx, f)
	if err != nil {
		return "", fmt.Errorf("hashing: %w", err)
	}

	return hash, nil
}

// ComputeQuickXorHashFromReaderContext hashes everything r yields, checking
// ctx before each chunk of hashReadChunkSize. Callers that must act on
// exactly the bytes they verified hash an open descriptor with it instead of
// re-opening a path.
func ComputeQuickXorHashFromReaderContext(ctx context.Context, r io.Reader) (string, error) {
	h := quickxorhash.New()
	for {
		if err := ctx.Err(); err != nil {
			return "", fmt.Errorf("reading content to hash: %w", err)
		}
		if _, err := io.CopyN(h, r, hashReadChunkSize); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}

			return "", fmt.Errorf("reading content to hash: %w", err)
		}
	}

	return base64.StdEncoding.EncodeToString(h.Sum(nil)), nil
}
