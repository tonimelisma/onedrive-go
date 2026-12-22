package driveops

import "context"

// WithContentHasherForTest replaces the pre-upload content hasher. The sync engine's
// tests inject a hasher that blocks until its context is canceled to prove
// that stopping the worker pool does not wait on a whole-file read.
func WithContentHasherForTest(fn func(ctx context.Context, fsPath string) (string, error)) Option {
	return func(tm *TransferManager) {
		tm.hashFunc = fn
	}
}
