package sync

import (
	"context"
	"log/slog"
	"sync/atomic"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// remoteSource is the remote side of the drive as a run observes it: the
// Graph clients, named one by one, the drive and the folder it reads, and the
// store. It is what the
// observer goroutines and the full remote refresh reach on the remote side;
// nothing on it is run state.
type remoteSource struct {
	fetcher         DeltaFetcher
	items           ItemClient
	folderDelta     FolderDeltaFetcher // optional: mount-root delta observation
	recursiveLister RecursiveLister    // optional: mount-root recursive enumeration fallback
	socketIO        SocketIOEndpointFetcher
	// wakeSourceFactory replaces the watch-mode websocket wake source; nil
	// builds the production one (engineHooks.socketIOWakeSourceFactory).
	wakeSourceFactory func(
		SocketIOEndpointFetcher,
		driveid.ID,
		syncobserve.SocketIOWakeSourceOptions,
	) socketIOWakeSourceRunner

	store            *syncstore.SyncStore
	driveID          driveid.ID
	remoteRootItemID string
	rootDeltaCapable bool
	logger           *slog.Logger
	// clock is the engine's real clock, which every observer waits on.
	clock syncdomain.RealClock

	// deltaFallbackReported is the engine's: set once the engine has
	// reported, at Info, that folder delta is unavailable for its
	// shared-folder root, cleared when folder delta succeeds again.
	deltaFallbackReported *atomic.Bool
}

// remoteSource is the engine's remote side as it is now, with the wake-source
// seam of hooks. A run takes it once (flowInputs), with its own copy of the
// hooks.
func (e *Engine) remoteSource(hooks *engineHooks) *remoteSource {
	return &remoteSource{
		fetcher:               e.fetcher,
		items:                 e.itemsClient,
		folderDelta:           e.folderDelta,
		recursiveLister:       e.recursiveLister,
		socketIO:              e.socketIOFetcher,
		wakeSourceFactory:     hooks.socketIOWakeSourceFactory,
		store:                 e.store,
		driveID:               e.driveID,
		remoteRootItemID:      e.remoteRootItemID,
		rootDeltaCapable:      e.remoteRootDeltaCapable,
		logger:                e.logger,
		clock:                 e.wallClock,
		deltaFallbackReported: &e.mountRootDeltaFallbackReported,
	}
}

// observer builds an observer of the drive from in, completed with what the
// engine's remote side owns: the delta fetcher, the drive and the real clock.
func (s *remoteSource) observer(in *syncobserve.RemoteObserverInputs) *syncobserve.RemoteObserver {
	in.Fetcher = s.fetcher
	in.DriveID = s.driveID
	in.Clock = s.clock

	return syncobserve.NewRemoteObserver(in)
}

// newWakeSource builds the watch-mode websocket wake source.
func (s *remoteSource) newWakeSource(opts syncobserve.SocketIOWakeSourceOptions) socketIOWakeSourceRunner {
	if s.wakeSourceFactory != nil {
		return s.wakeSourceFactory(s.socketIO, s.driveID, opts)
	}

	return syncobserve.NewSocketIOWakeSourceWithOptions(s.socketIO, s.driveID, opts)
}

func (s *remoteSource) mountRootDeltaSupported() bool {
	return s != nil && s.rootDeltaCapable && s.folderDelta != nil
}

func (s *remoteSource) preferredMountRootObservationMode() syncdomain.RemoteObservationMode {
	if s.mountRootDeltaSupported() {
		return syncdomain.RemoteObservationModeDelta
	}

	return syncdomain.RemoteObservationModeEnumerate
}

// sharedFolderItems are the items of a shared folder's change list or listing.
func (s *remoteSource) sharedFolderItems(items []graph.Item) []syncdomain.ObservedItem {
	return syncobserve.ConvertSharedFolder(s.logger, s.driveID, s.remoteRootItemID, items)
}

// mountAncestorLookupLimit bounds the parent walk that proves an item left
// a mount.
const mountAncestorLookupLimit = 64

// liveItemLeftMount reports whether a live item's ancestors provably lead
// outside the mount: the parent walk reaches a drive root without passing
// through the mount. Anything less proves nothing and the item is treated as
// still inside: an empty parent anywhere on the walk (the item itself or an
// ancestor), a lookup that fails or finds a deleted parent, or a walk deeper
// than mountAncestorLookupLimit.
func (s *remoteSource) liveItemLeftMount(ctx context.Context, live *graph.Item) bool {
	parentID := live.ParentID
	for range mountAncestorLookupLimit {
		if parentID == "" || parentID == s.remoteRootItemID {
			return false
		}
		parent, err := s.items.GetItem(ctx, s.driveID, parentID)
		if err != nil || parent == nil || parent.IsDeleted {
			s.logger.Debug("could not follow a live item's folders up to the drive root; taking it as still shared",
				slog.String("item_id", live.ID), slog.String("parent_id", parentID), slog.Any("error", err))
			return false
		}
		if parent.IsRoot {
			return true
		}
		parentID = parent.ParentID
	}

	return false
}
