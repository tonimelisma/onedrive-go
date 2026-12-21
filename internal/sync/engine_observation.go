package sync

import "github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"

// observation is the part of a run that code off the loop goroutine may
// reach: the engine's observing collaborators, each by name, the run's
// configuration (cfg) and its capabilities (deps). It holds no run state: the scheduler, the
// ledgers, the outbox, the timers and the loop's resources live on the flow
// and the runtime, which embed an observation but are not reachable from
// one.
//
// Every goroutine the watch starts for observation (the full remote refresh,
// the remote and local observers, the socket.io wake source) runs methods of
// *observation only, and gets the channels it reports on as send-only
// arguments, so the compiler keeps it from reading loop state.
type observation struct {
	// cfg is the engine's configuration, copied when the run starts.
	cfg runConfig

	// deps are the capabilities this run needs regardless of what it decides.
	// See runtimeDeps for why they are passed rather than reached for.
	deps runtimeDeps

	// roots are the shortcut child roots below this mount, which
	// observation and housekeeping leave alone; the set guards itself and is
	// the engine's, shared by every run.
	roots *protectedRootSet
	// remote and local are the drive's two sides as observation reaches
	// them: the Graph clients, and the sync tree with its folder identity.
	remote *remoteSource
	local  *localSource
	// shortcuts owns the shortcut roots' rows, local projections and the
	// child-work snapshot.
	shortcuts *shortcutRoots
	// listing is the turn a watch's poll and its periodic full check take to
	// list OneDrive, so that no older listing is saved after a newer one.
	listing *syncobserve.ListingTurn
}
