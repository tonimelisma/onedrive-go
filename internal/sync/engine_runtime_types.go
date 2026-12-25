package sync

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncsched"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// engineFlow is one run: a one-shot sync, or a watch from its start to its
// stop. It holds everything that changes while the run goes on, which one
// goroutine, the one that runs the loop, owns. It holds no pointer to the engine: everything it reads
// of the engine (configuration, hooks, capabilities, collaborators and the
// engine-owned state that guards itself) it was handed by name when the run
// started (flowInputs).
type engineFlow struct {
	// observation is the engine's observing collaborators, the run's
	// configuration and its capabilities: everything code off the loop
	// goroutine may reach (engine_observation.go).
	observation

	// hooks are the engine's test seams as they were when the run started.
	hooks engineHooks

	// The collaborators only the loop goroutine uses.
	exec   *syncexec.ExecutorConfig
	perms  *permissionHandler
	upkeep *housekeeper

	// The loop's own state, in three groups. They are named fields rather than
	// embedded ones, so a method's reach is visible at its call sites.
	loop      loopState
	resources watchResources
	timers    loopTimers

	// outbox is the admitted work the loop has not handed to a worker yet.
	// A block scope that activates takes back what it blocks (R-6.8.24).
	outbox []*syncdomain.TrackedAction

	// One goroutine owns all the run state below (engine_runtime_owners.go).
	// sched is the run's scheduling state (syncsched): the actions taken up,
	// the queued and running sets, the slow start, the held work and the
	// active block scopes. dispatchCh is the loop's channel to the workers.
	sched      *syncsched.Scheduler
	dispatchCh chan *syncdomain.TrackedAction
	// retryWork is the run's one path to the retry_work table and its cache.
	retryWork retryWork
	results   runResults

	runID string

	// supersedeStreaks counts consecutive superseded completions per action
	// key (type, old path, path) and resets when that action succeeds. A
	// superseded action leaves no retry row and no user-facing output, so an
	// action that is superseded on every replan would otherwise stall
	// silently (as a folder move did, on a churning folder eTag).
	supersedeStreaks map[syncdomain.RetryWorkKey]int

	// confirmedHeldDeletes is the held set a running watch's user confirmed
	// (acceptHeldDeleteConfirmation), which the run's next plan releases and
	// takes (approvedHeldDeletes); nil while no confirmation waits. Owned by
	// the goroutine that runs the flow.
	confirmedHeldDeletes []syncdomain.HeldDelete

	// steps carries out the current plan, nil before the first one starts, and
	// stepBook is where the workers find its steps. remoteBegan is when the last committed listing of OneDrive began.
	steps       *stepWork
	stepBook    *syncexec.StepBook
	remoteBegan int64
	// missedOwnWrite says that the last look missed an item sync had only just written
	// on OneDrive, which a later one may still find.
	missedOwnWrite bool

	// cancelRun ends the run's context, and with it everything the run started:
	// how the run stops itself. It does nothing until the run sets it.
	cancelRun context.CancelCauseFunc

	// stop is the one bound a stopping run records the results of its
	// completions under (beginStopDrain); nil while the run goes on.
	stop *stopDrain

	// canceledAt is when the run's context ended, set once by the callback
	// noteRunCancel registers; nil while the run goes on. The stop's bound
	// starts there.
	canceledAt atomic.Pointer[time.Time]
}

// runConfig is the engine configuration a run reads: plain values fixed when
// the engine was built, copied once when the run starts.
type runConfig struct {
	driveID          driveid.ID
	remoteRootItemID string
	dataDir          string
	syncTree         *synctree.Root
	transferWorkers  int
	// poolSize is how many workers the run's pools run (workerPoolSize).
	poolSize            int
	contentFilter       syncdomain.ContentFilterConfig
	localRules          syncdomain.LocalObservationRules
	shortcutNamespaceID string
	enableWebsocket     bool
	// accountCanonicalID names the account whose sign-in a rejected token
	// marks as needing attention.
	accountCanonicalID driveid.CanonicalID
}

// flowInputs is everything newEngineFlow builds a run's flow from, each by
// name.
type flowInputs struct {
	cfg   runConfig
	deps  runtimeDeps
	hooks engineHooks
	runID string

	roots     *protectedRootSet
	remote    *remoteSource
	local     *localSource
	shortcuts *shortcutRoots

	exec   *syncexec.ExecutorConfig
	perms  *permissionHandler
	upkeep *housekeeper
	// ownerCheck is the run's owner check (beginRun), nil in production.
	ownerCheck func()
	// heldDeleteConfirms is the engine's confirmation channel
	// (Engine.ConfirmHeldDeletes).
	heldDeleteConfirms <-chan heldDeleteConfirmRequest
}

// flowInputs is the one place a run reads the engine's configuration, hooks
// and capabilities. Each call takes the next run ID. The hooks are copied
// once and everything built here reads that copy, so a run's pool size,
// clock, wake source and observer seams all come from the hooks it started
// with.
func (e *Engine) flowInputs() *flowInputs {
	hooks := e.hooks
	return &flowInputs{
		cfg: runConfig{
			driveID:             e.driveID,
			remoteRootItemID:    e.remoteRootItemID,
			dataDir:             e.dataDir,
			syncTree:            e.syncTree,
			transferWorkers:     e.transferWorkers,
			poolSize:            hooks.workerPoolSize(e.transferWorkers),
			contentFilter:       e.contentFilter,
			localRules:          e.localRules,
			shortcutNamespaceID: e.shortcutNamespaceID,
			enableWebsocket:     e.enableWebsocket,
			accountCanonicalID:  e.accountCanonicalID,
		},
		deps:  newRuntimeDeps(e, &hooks),
		hooks: hooks,
		runID: e.nextRuntimeRunID(),

		roots:     e.protectedRoots,
		remote:    e.remoteSource(&hooks),
		local:     e.localSource(&hooks),
		shortcuts: e.shortcutRoots(),

		exec:       e.execCfg,
		perms:      e.permHandler,
		upkeep:     e.upkeep,
		ownerCheck: e.runOwnerCheck,

		heldDeleteConfirms: e.heldDeleteConfirms,
	}
}

func newEngineFlow(in *flowInputs) *engineFlow {
	flow := &engineFlow{
		observation: observation{
			cfg:       in.cfg,
			deps:      in.deps,
			roots:     in.roots,
			remote:    in.remote,
			local:     in.local,
			shortcuts: in.shortcuts,
			listing:   syncobserve.NewListingTurn(in.deps.clock, in.deps.logger),
		},
		hooks:     in.hooks,
		exec:      in.exec,
		perms:     in.perms,
		upkeep:    in.upkeep,
		cancelRun: func(error) {},
		runID:     in.runID,
		sched:     syncsched.New(in.deps.now, in.deps.logger, in.ownerCheck),
		retryWork: retryWork{rows: make(map[syncdomain.RetryWorkKey]syncdomain.RetryWorkRow)},

		supersedeStreaks: make(map[syncdomain.RetryWorkKey]int),
		stepBook:         syncexec.NewStepBook(&stepRecords{SyncStore: in.deps.store, driveID: in.cfg.driveID}),

		loop: loopState{
			phase:             runPhaseStarting,
			lastRemoteBlocked: make(map[syncdomain.ScopeKey]string),
		},
		timers: loopTimers{
			ownerCheck:   in.ownerCheck,
			trialCh:      make(chan struct{}, 1),
			retryTimerCh: make(chan struct{}, 1),
			lookFor:      map[syncdecide.Read]bool{},
			lookBackoff:  retry.NewBackoff(retry.ReconcilePolicy(), nil),
			admitCh:      make(chan struct{}, 1),
		},
		resources: watchResources{
			refreshCh:          make(chan time.Time, 1),
			refreshBackoff:     retry.NewBackoff(retry.FullRefreshPolicy(), nil),
			refreshResults:     make(chan syncobserve.RemoteObservationBatch, 1),
			heldDeleteConfirms: in.heldDeleteConfirms,
		},
	}
	flow.resources.goroutines.exited = flow.reportGoroutineExited

	return flow
}
