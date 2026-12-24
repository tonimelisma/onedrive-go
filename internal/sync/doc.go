// Package sync implements the end-to-end OneDrive sync engine.
//
// Phase order:
//   - startup: prove drive identity, normalize persisted scope/auth state, load the synced state
//   - observe_current: refresh remote/local current truth when the entrypoint requires it
//   - load_current_inputs: read the items and the look at both sides from the
//     store, and from OneDrive what its listing left open
//   - build_current_plan: decide, save the decision, and open its steps
//   - reconcile_runtime_state: prune/load durable retry and scope state
//   - start_runtime: take the steps that can run, admit them, and release due held work
//   - drain_runtime: apply completions, release held work, and append the ready frontier
//
// Durable owners:
//   - current truth and sync control state live in SyncStore tables
//   - run-scoped mutable state lives in engineFlow
//   - watch-only scheduling state, observer-produced channels, and refresh
//     lifecycle live in watchRuntime
//
// Side-effect boundaries:
//   - observation commit helpers own remote/local snapshot writes
//   - reduceReadyFrontierStage takes the steps that can run and releases due held work
//   - applyRuntimeCompletionStage owns exact-action completion mutation
//   - runWatchLoop owns watch scheduling, coarse dirty-signal intake, and
//     shutdown: it cancels in-flight actions, then drains their completions
package sync
