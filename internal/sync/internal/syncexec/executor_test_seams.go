package syncexec

import (
	"context"
	"io"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The executor's test seams: what the engine's tests reach in an executor,
// its configuration, its worker pool and its scope state. A ...ForTest
// function is used only by tests and the sync test-helper packages.

// Hooks are the test seams of the executor and of the worker pools built on
// its configuration, passed in when the configuration is built. The zero
// value is production behavior, and production code passes a Hooks value
// through without setting a field (R-6.10.29).
type Hooks struct {
	// CrashAt is called at each crash point (crash_points.go): an error
	// stops the operation there as a crash would (D-091).
	CrashAt func(point string) error
	// HashFile replaces the QuickXorHash of a file by path.
	HashFile func(ctx context.Context, filePath string) (string, error)
	// HashReader replaces the QuickXorHash of an open descriptor, which
	// destructive actions verify the exact inode they then remove or
	// replace through (D-010).
	HashReader func(ctx context.Context, r io.Reader) (string, error)
	// StoreAccessTimeout, when positive, shortens the bound of every store
	// access the executor runs detached from its action's context.
	StoreAccessTimeout time.Duration
	// OutcomeCommitTimeout, when positive, shortens the bound of a worker's
	// detached commit of a completed action's outcome.
	OutcomeCommitTimeout time.Duration
}

// hashFile hashes the file at filePath. It stops when ctx ends.
func (cfg *ExecutorConfig) hashFile(ctx context.Context, filePath string) (string, error) {
	hash := cfg.hooks.HashFile
	if hash == nil {
		hash = driveops.ComputeQuickXorHashContext
	}

	return hash(ctx, filePath)
}

// hashOpenFile hashes an open descriptor. It stops when ctx ends.
func (cfg *ExecutorConfig) hashOpenFile(ctx context.Context, r io.Reader) (string, error) {
	hash := cfg.hooks.HashReader
	if hash == nil {
		hash = driveops.ComputeQuickXorHashFromReaderContext
	}

	return hash(ctx, r)
}

// outcomeCommitBound is the bound of a worker's detached outcome commit:
// OutcomeCommitTimeout unless a test shortened it.
func (wp *WorkerPool) outcomeCommitBound() time.Duration {
	if wp.cfg.hooks.OutcomeCommitTimeout > 0 {
		return wp.cfg.hooks.OutcomeCommitTimeout
	}

	return syncdomain.OutcomeCommitTimeout
}

// NowForTest is the executor's clock reading.
func (cfg *ExecutorConfig) NowForTest() time.Time {
	return cfg.nowFunc()
}

// PathConvergenceForTest is the path convergence the executor checks
// remote paths with.
func (cfg *ExecutorConfig) PathConvergenceForTest() driveops.PathConvergence {
	return cfg.pathConvergence
}

// UploadNewFileForTest uploads localPath as a new item (uploadNewFile).
func (e *Executor) UploadNewFileForTest(
	ctx context.Context, action *syncdomain.Action, driveID driveid.ID, parentID, source, localPath string,
) (*driveops.UploadResult, error) {
	return e.uploadNewFile(ctx, action, driveID, parentID, source, localPath)
}

// FinishIntoPlaceholderForTest finishes a create into its placeholder
// (finishIntoPlaceholder).
func (e *Executor) FinishIntoPlaceholderForTest(
	ctx context.Context, action *syncdomain.Action, driveID driveid.ID, parentID, itemID, source, localPath string,
) (*driveops.UploadResult, bool, error) {
	return e.finishIntoPlaceholder(ctx, action, driveID, parentID, itemID, source, localPath)
}

// ExecuteActionForTest runs one action on the calling goroutine, as a worker
// does (safeExecuteAction).
func (wp *WorkerPool) ExecuteActionForTest(ctx context.Context, ta *syncdomain.TrackedAction) {
	wp.safeExecuteAction(ctx, ta)
}

// DispatchActionForTest runs one action's executor call (dispatchAction).
func (wp *WorkerPool) DispatchActionForTest(ctx context.Context, exec *Executor, ta *syncdomain.TrackedAction) syncdomain.ActionOutcome {
	return wp.dispatchAction(ctx, exec, ta)
}

// CompletionForTest is the one way a test builds a completion by hand: it
// fills in, on c, what the worker reads from the error when it builds a
// completion (CompletionFromTrackedAction), so a hand-built completion carries
// the server answer production would record, and returns c. The status is the
// one the test names, or else the one Err's Graph answer carries; the
// Retry-After is Err's unless the test names one.
func CompletionForTest(c *syncdomain.ActionCompletion) *syncdomain.ActionCompletion {
	status := c.HTTPStatus
	if status == 0 {
		status = ExtractHTTPStatus(c.Err)
	}
	retryAfter := c.RetryAfter
	recordServerAnswer(c, status)
	if retryAfter != 0 {
		c.RetryAfter = retryAfter
	}

	return c
}
