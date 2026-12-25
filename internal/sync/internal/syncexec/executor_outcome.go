// The outcomes the executor builds from an action's result: failures,
// folder creates and moves.

package syncexec

import (
	"errors"
	"log/slog"
	"net/http"
	"os"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// Outcome is how an operation ended: Facts are what the side it changed holds
// of the item now, or Err why it did not happen.
type Outcome struct {
	Facts syncdecide.Facts
	// Size is the bytes an upload or a download moved.
	Size      int64
	SizeKnown bool

	Err error
	// Capability is what was missing or no longer true where Err says so.
	Capability syncdomain.PermissionCapability
}

// failed is the outcome of an operation that did not happen.
//
// The failure is logged at Debug only. Its user-facing report is the sync
// console's activity line ("Failed to upload X: reason", or the --verbose
// "will retry" line), which also knows to hide superseded and retried
// failures; a Warn here printed every failure a second time.
func (e *Executor) failed(work *StepWork, err error, capability syncdomain.PermissionCapability) Outcome {
	e.logger.Debug("action failed",
		slog.String("action", work.Type.String()),
		slog.String("path", work.Path),
		slog.Any("error", err),
	)

	return Outcome{Err: err, Capability: capability}
}

func inferFailureCapabilityFromError(
	err error,
	localCapability syncdomain.PermissionCapability,
	remoteCapability syncdomain.PermissionCapability,
) syncdomain.PermissionCapability {
	switch {
	case errors.Is(err, os.ErrPermission):
		return localCapability
	case errors.Is(err, graph.ErrForbidden):
		return remoteCapability
	case ExtractHTTPStatus(err) == http.StatusForbidden:
		return remoteCapability
	default:
		return syncdomain.PermissionCapabilityUnknown
	}
}

// seeHere adds to facts the filesystem identity and change time of the entry
// this executor just made at local, its rooted spelling on disk (R-2.13.2), so
// a later local rename of it can pair as a move and the next scan can trust the
// recorded hash (R-2.2.4). A failed lookup leaves them unknown, which forces a
// re-read.
func (e *Executor) seeHere(facts *syncdecide.Facts, work *StepWork, local string) {
	info, err := e.syncTree.Lstat(local)
	if err != nil {
		e.logger.Debug("local identity unavailable after materializing entry",
			slog.String("path", work.Path),
			slog.Any("error", err),
		)
		return
	}
	facts.ChangeTime = syncdomain.FileChangeTime(info)
	facts.Identity, facts.HasIdentity = synctree.IdentityFromFileInfo(info)
}
