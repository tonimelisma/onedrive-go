# Retry

GOVERNS: internal/retry/backoff.go, internal/retry/doc.go, internal/retry/jitter.go, internal/retry/named.go, internal/retry/notices.go, internal/retry/policy.go, internal/retry/repeat.go, internal/retry/retry_after.go, internal/retry/throttle_gate.go, internal/retry/transport.go, internal/retry/unreached.go

Implements: R-6.8.1, R-6.8.2, R-6.8.6, R-6.8.7, R-6.8.8, R-6.8.19, R-6.8.10, R-6.8.11, R-6.6.8, R-2.10.3, R-2.10.5, R-2.10.6, R-2.10.7, R-2.10.8, R-2.10.14, R-6.8.16, R-6.10.6, R-6.10.35

## Overview

`internal/retry/` is a small package, importing no internal package but
`perf` (each retry and its backoff go to the request's perf collector) and
`humanunit` (the wait its warnings name), which the
`retry-only-perf-and-humanunit` depguard rule holds it to, providing reusable exponential
backoff policies, the optional HTTP retry transport used by CLI-style callers,
and the narrow shared throttle-gate primitive that lets callers coordinate
`Retry-After` deadlines across multiple retry transports. Sync itself does not
rely on transport-level retry loops for step execution.

## Ownership Contract

- Owns: backoff policy definitions, retry timing, the optional CLI-oriented
  HTTP retry transport, and the narrow `ThrottleGate` coordination primitive
- Does Not Own: Graph wire normalization, sync result classification,
  scope activation, durable retry persistence, or user-facing status messaging
- Source of Truth: `retry.Policy` values plus the HTTP/request outcomes
  presented to `RetryTransport`
- Allowed Side Effects: sleeping/backoff and HTTP request redispatch inside
  `RetryTransport`
- Mutable Runtime Owner: backoff counters are request-scoped. Shared 429
  coordination is optional and explicitly caller-owned via `ThrottleGate`.
  Shared retry announcements are caller-owned via `Notices`
  (`driveops.SessionRuntime` holds one for every retrying client it builds).
- Error Boundary: `retry` consumes already-normalized retryable signals from
  [error-model.md](error-model.md). It never upgrades actionable or fatal
  conditions into retryable ones on its own.

## Verified By

| Behavior | Evidence |
| --- | --- |
| A retry wait's jitter comes from the source its caller passes, never from the global math/rand source; the engine draws from its clock and a process from one source seeded at start, and the linter refuses a global draw in product code (R-6.10.35). | `TestPolicy_Delay_DrawsItsJitterFromTheSourceTheCallerPasses`, `TestJitter_ConcurrentDrawsStayInRange`, `TestNewRealClock_DrawsJitterFromItsOwnSource`, `.golangci.yml` |
| Retry policy curves and backoff timing remain package-owned value logic. | `internal/retry/backoff_test.go`, `internal/retry/policy_test.go`, `internal/retry/named_test.go` |
| One parser reads `Retry-After` for every HTTP caller: delay-seconds or an HTTP-date measured against the response's `Date`, trimmed, saturating instead of wrapping, uncapped. | `TestResponseRetryAfter`, `TestRetryTransport_RetryAfterParsing`, `TestTerminalError_RetryAfter` |
| Shared `Retry-After` coordination stays optional and caller-injected. | `internal/retry/transport_test.go` (`TestRetryTransport_ThrottleCoordination`, `TestRetryTransport_SharedThrottleGateAcrossTransports`, `TestRetryTransport_429SetsThrottleDeadline`) |
| An outage is announced once per process across concurrent requests and transports, and re-arms after OneDrive answers. | `TestRetryTransport_OutageIsAnnouncedOncePerProcessAcrossConcurrentRequests`, `TestRetryTransport_OutageNoticeRearmsAfterAResponse`, `TestSessionRuntime_RetryingClientsShareOneRetryNotices` |
| Long rate-limit waits are announced once; short ones stay quiet; exhaustion is not logged above Debug. | `TestRetryTransport_LongRateLimitWaitIsAnnouncedOnce`, `TestRetryTransport_NetworkError_ExhaustionAnnouncesOnceAndDoesNotRepeatTheError`, `TestRetryTransport_HTTPError_ExhaustionDoesNotWarn` |
| No wait starts that would end after the request's deadline: the transport returns the answer it has at once and announces nothing, a throttle wait answers unsent as `*ThrottledError`, and a context without a deadline waits the whole time. | `TestRetryTransport_AWaitPastTheDeadlineReturnsTheAnswerAtOnce`, `TestRetryTransport_AWaitPastTheDeadlineIsNotAnnounced`, `TestRetryTransport_NoDeadlineWaitsAsBefore`, `TestDo_AThrottleWaitPastTheDeadlineIsNotSent` |
| `IsUnreached` names a request that did not reach the service or got no answer (a name not found, a connection refused, unroutable or reset, a network timeout), read off net/http's own types and never off a chain that holds a local file error; the sync classifier reads it as the service's silence. | `TestIsUnreached_Table` |
| CLI/control-plane callers use retry without reinterpreting retryable versus fatal conditions themselves. | `internal/cli/control_client_additional_test.go`, `internal/multisync/orchestrator_test.go`, `internal/graph/client_test.go` |

## Named Policies

| Policy | Use Case | MaxAttempts | Initial | Max |
| --- | --- | --- | --- | --- |
| `TransportPolicy()` | HTTP retry via `RetryTransport` for CLI callers | 6 | 1s | 60s |
| `DriveDiscoveryPolicy()` | Drive enumeration retry | 5 | 1s | 60s |
| `RootChildrenPolicy()` | Exact `root/children` quirk retry | 3 | 250ms | 1s |
| `DownloadMetadataPolicy()` | Exact item-by-ID download metadata quirk retry | 6 | 250ms | 4s |
| `VisibilityPolicy()` | Every wait for OneDrive to show a change it accepted (below) | 10 | 250ms | 32s |
| `FreshParentPolicy()` | Quirk retry of a write into a folder that may be new: a new file's or folder's create (`CreateFile`, `CreateFolder`) and a server-side copy's destination | 9 | 250ms | 8s |
| `WatchLocalPolicy()` | Local observer error recovery | 0 (infinite) | 1s | 30s |
| `ReconcilePolicy()` | Engine-owned durable retry timing for `retry_work` | 0 (infinite) | 1s | 1h |
| `WatchRemotePolicy()` | Remote observer error recovery | 0 (infinite) | 5s | 5m |
| `FullRefreshPolicy()` | Failed full check of OneDrive in watch mode | 0 (infinite) | 1m | 1h |

The restart of a failed watch runner waits by a `Policy` of its owner's
(`runnerRestartDelay`, sync-control-plane.md).

`MaxAttempts` counts every attempt, the first included, for every consumer:
`RetryTransport`, the graph quirk retries, and the driveops visibility waits.

## Waiting For OneDrive To Show A Change

OneDrive accepts a change before every route shows it. Each wait for that is one
loop, `Repeat`, on one policy, `VisibilityPolicy`: the changed path
(`driveops.WaitPathVisible`), a deleted item gone from its path
(`DeleteResolvedPath`), the folder a create named no item for, and the time set on a
file just uploaded. What differs is
only which answer means "not yet": `graph.NotShownYet` for a read, and the exact
answer of each write (`doDocumentedGraphQuirkRetry`). Any other answer ends the
wait at once, a 429 included, so none of them asks again inside the wait that
OneDrive named (`TestRepeat_EndsAtAnAnswerAnotherFailureOrTheLastAttempt`,
`TestCreateFolder_TheReadBackWaitsOnlyForAFolderNotShownYet`).

The waits are long (about 96 s) because each is about something known to have been
done. A download's read of its item, a listing of the root, and a create or copy
into a folder are not: what they ask for may really be gone, so they keep shorter
policies of their own.

`ReconcilePolicy()` is the single retry curve for durable transient work in the
sync engine. The engine computes the wait after the last try from that policy
and the number of tries, and persists both into `retry_work`.

## Jitter sources (`jitter.go`)

`Policy.Delay(attempt, jitter)` draws its jitter from the `JitterSource` its
caller passes, never from the global `math/rand` source, which nothing can
seed; a nil source draws none and the delay is the curve itself
(`TestPolicy_Delay_DrawsItsJitterFromTheSourceTheCallerPasses`). The sync
engine's clock is the engine's one source (`syncdomain.SyncClock.Jitter`):
the reconcile curve of retry work and the observers' backoffs draw from it, and `syncdomain.NewRealClock` seeds its own `Jitter` once
when the engine builds it (`TestNewRealClock_DrawsJitterFromItsOwnSource`).
A process that has no engine clock seeds one `Jitter` at start
(`NewEntropyJitter`, eight bytes of `crypto/rand`): `driveops.SessionRuntime`
does, and hands it to every retrying transport it builds (`RetryTransport.Jitter`,
the `graphtransport` builders) and to every graph client's quirk retries
(`graph.WithRetryJitter`). `Jitter` is safe for concurrent use
(`TestJitter_ConcurrentDrawsStayInRange`). A forbidigo rule refuses every
package-level function of `math/rand` and `math/rand/v2` in product code; a
method of a seeded `*rand.Rand` stays allowed, and test files draw from
their own seeded generators (R-6.10.35).

## RetryTransport (`transport.go`)

`RetryTransport` is used for CLI-style request/response flows that benefit from
automatic transport retry.

Features:

- exponential backoff with jitter per `Policy`
- `Retry-After` on 429/503 responses through `ResponseRetryAfter` (below),
  which takes precedence over the policy's backoff
- optional caller-injected shared 429 deadline coordination via `ThrottleGate`
- request-body rewinding between attempts through `GetBody` or `Seek`; a
  request whose body can be neither is returned after one attempt rather
  than resent with the bytes the first attempt consumed (R-6.8.19,
  `TestRetryTransport_NonReplayableBodyIsNotRetried`)
- `POST` and `PATCH` are not resent, except a request whose context is marked
  `WithReplaySafe`: the file and folder creates, whose `conflictBehavior=fail`
  makes a replay of a committed create a harmless 409 (R-6.8.21,
  `TestRetryTransport_ReplaySafePostIsRetriedWithItsBody`)
- `X-Retry-Count` header annotation on retried requests
- an answer that is retried is closed unread: reading it waited on a body that
  stopped after its headers with no bound but the request's context, because
  the graph client bounds the silence only of the answers that reach it
  (R-6.8.20). Over HTTP/2 the close resets only that answer's stream; over
  HTTP/1 it costs the connection
  (`TestRetryTransport_ARetriedAnswerIsClosedUnread`)
- request-scoped log target override via `WithRequestLogTarget(req, target)`
- the throttle deadline: every 429 that names a `Retry-After` sets it
  (`recordThrottle`), also one that is not retried because the change must not
  be sent twice or the attempts are used up, so the next request waits instead
  of being throttled again
  (`TestRetryTransport_AFinal429SetsTheThrottleDeadlineToo`)
- retryable status codes: 408, 429, 500, 502, 503, 504, 509
- every send waits for that deadline, a retry's too, and for one set while it
  waits: a request sent during a throttle counts against the limit and makes it
  last longer
  (`TestRetryTransport_ARetryWaitsForTheDeadlineAnotherRequestSet`)
- a 429 that names its wait uses up no attempt until the request has waited
  30 minutes that way (`throttlePatience`). It refuses the client's pace, not
  the request: the workers of a folder upload all wake when the wait ends, and
  one that loses six such races must not give up on its file
  (`TestRetryTransport_WaitingAsA429SaysUsesUpNoAttempt`)
- no wait past the request's deadline (R-6.8.8): every wait the transport
  would start, a `Retry-After`, the backoff ladder or the throttle deadline,
  goes through one rule, `waitFits`, which compares the wait's end with the
  request context's deadline. A wait that would end after it is not started:
  the transport returns what it has, as when the attempts are used up (the
  429 or 5xx response with its body unread, or the network error), at once
  and with no long-wait or outage notice. A 429 still sets the throttle
  deadline for later requests. A throttle wait that does not fit has no
  answer of its own, so the request is not sent and gets a
  `*ThrottledError` carrying the throttle deadline; the graph client marks it
  `ErrThrottled`, and not sent unless an earlier attempt of it did leave
  (`SentBefore`): that one may have done its work
  (`TestDo_AThrottledRetryOfASentRequestWasSent`). Waiting would only turn each of these
  into the deadline's error, later; this way callers classify the real answer. A
  context without a deadline waits the whole time
  (`TestRetryTransport_AWaitPastTheDeadlineReturnsTheAnswerAtOnce`,
  `TestRetryTransport_AWaitPastTheDeadlineIsNotAnnounced`,
  `TestRetryTransport_NoDeadlineWaitsAsBefore`)

Sync step execution does not use `RetryTransport`. Workers issue one request,
return the result immediately, and let the engine classify it.

### Reading `Retry-After` (`retry_after.go`)

`ResponseRetryAfter(resp, now)` is the only reader of the `Retry-After` field:
`RetryTransport` uses it for its backoff and throttle deadline, and the graph
client uses it to fill `GraphError.RetryAfter` on every error path (Graph
requests, pre-authenticated requests), which is what sync's scope
timing and its checks of the change list read. It returns 0, meaning "no Retry-After", for any status other
than 429 and 503 and for an unusable value; each caller then applies the
fallback it uses when the field is absent.

- both forms of RFC 9110 section 10.2.3 are read: delay-seconds, and an
  HTTP-date in any of the three formats `http.ParseTime` accepts
- an HTTP-date is measured against the response's own `Date` field, so a
  skew between the server's clock and this host's does not change the wait;
  the caller's `now` is used only when `Date` is missing or unparsable
- surrounding whitespace is ignored; zero, negative, garbage and a date not
  after `Date` mean "no Retry-After"
- a value too long for a `time.Duration` (about 292 years) saturates at the
  longest duration instead of wrapping to a negative or tiny wait. This is a
  representation limit, not a cap: no ceiling is applied and the server's
  wait is honored as given (R-2.10.7, R-2.10.14)
- the saturation survives a restart: the trial deadline such a wait gives a
  block scope lies past 2262, beyond Unix nanoseconds, and the store writes
  it as the last storable time, which reads back as the far future, so a
  reopened store does not find the trial due (sync-store.md, "Stored times",
  `TestUpsertBlockScope_SaturatedTrialSurvivesAReload`)

### What the transport says (R-6.6.8)

- every attempt, backoff and the final give-up log at Debug with method and
  log target; a retry's record also has the attempt, the policy's maximum, the
  `Retry-After` it was given and the wait
- a failure the transport may not resend logs its reason at Debug (a second
  send could apply the change twice, or the body cannot be read again), and so
  does a request held back by an earlier rate limit, with the wait
  (`TestRetryTransport_RecordsWhyItRetriesOrDoesNot`)
- the second consecutive network failure of a request announces "can't reach
  OneDrive, retrying" at Warn with the cause, the wait in human units and the
  attempt count, but only if no other request has announced the same outage:
  `Notices` latches the announcement until some request gets an HTTP
  response, so concurrent workers print one line per outage
- a retry wait of `longWaitThreshold` (10 s) or more, from `Retry-After` or
  backoff, announces "OneDrive is limiting requests" (429) or "OneDrive is
  busy" (5xx) once per throttling episode; a 2xx response ends the episode
- exhaustion is returned (the error, or the last retryable response) and is
  not logged above Debug: the command reports it once
- a wait not started because it would end after the request's deadline is
  logged at Debug ("not waiting past the request's deadline") and announced
  nowhere else

`Notices` is caller-owned like `ThrottleGate`. A transport built without one of
either uses its own.

## What Did Not Reach The Service (`unreached.go`)

`IsUnreached` is the transport-level half of "the request did not reach
OneDrive, or got no answer": a `*net.DNSError`, a `*net.OpError` holding
`ECONNREFUSED`, `EHOSTUNREACH`, `ENETUNREACH` or `ECONNRESET`, and a
`*url.Error` or `*net.OpError` that says it timed out (`IsNetworkTimeout`). A
chain that holds an `*fs.PathError` is never one: an upload's body is the
local file, and its failed read can surface as the request's error. It lives
here because the transport is the boundary that knows net/http's error types,
and sync's executor (`syncexec.IsServiceUnreached`) adds graph's own
sentinels on top; `internal/retry` cannot import the sync tree. The
transport itself does not branch on it: it retries every transport failure of
a replayable request, these and the rest (a TLS failure, a connection that
dropped mid-exchange), and announces each sustained run as "can't reach
OneDrive". Sync uses a raw transport and classifies the failure instead.

## Sync Retry Model

Sync has exactly two durable retry mechanisms:

1. per-item delayed work through `retry_work`, its last try and the wait after it
2. shared-scope recovery through persisted `block_scopes` plus real trial
   steps

The decision's order of steps is not a retry system. Workers never sleep for durable
backoff. Failed steps are recorded durably and reintroduced later by the
engine.

### Per-item transient retry

- transient exact work is persisted in `retry_work`
- the wait after the last try is computed from the number of tries by
  `ReconcilePolicy()`
- no date is trusted that the clock has not reached: a last try in the future was
  recorded while the clock was ahead, and counts as one of now
  (`SyncStore.TakeFutureTriesAsNow`, for retries, waiting work and block scopes alike, before
  each plan loads them), so the work waits its usual wait and not until that date
  (`TestRunOnce_AFailureWhileTheClockWasAheadWaitsNoLonger`)
- current-plan preparation prunes stale retry rows against the latest
  plan's steps and loads the surviving rows into runtime state
- when an exact step becomes dependency-ready, admission consults its
  persisted retry row and either dispatches it now or holds it in runtime
  until its wait is over
- the engine-owned held retry release releases only those already-held exact
  steps whose retry time is now due; it does not refresh truth, rebuild
  plans, or reconstruct dependencies
- durable current-truth/content problems belong in `observation_issues`, not in
  retry scheduling

### Scope retry via trial steps

When the engine activates a block scope, the work it
blocks is held, and saved as `waiting_work`. It did not fail, so it has no
attempt and no retry time for it. Recovery happens through trial steps:

- only dependency-ready exact steps enter held blocked runtime state, so a
  due trial always chooses from steps that are runnable if the scope is
  released
- the engine-owned held trial release picks one held blocked candidate for each
  due scope and dispatches it as a trial without rebuilding plan structure: the
  one tried the longest ago, one never tried first, in held order among equal ones
  (`Scheduler.DueTrials`). It does not ask how a try went: `Scheduler.Running`,
  where every step goes to a worker, records the time, and `last_try_at` of
  `waiting_work` or of `retry_work` keeps it for the next run. So a step whose
  tries say nothing about the scope, since it is refused itself or closes another
  scope each time, is not its trial again before the others. The time only orders:
  it is no wait (`TestScheduler_TheTrialIsTheStepTriedTheLongestAgo`,
  `TestRunOnce_ATrialThatSaysNothingIsNotTheNextOneAgain`,
  `TestRunOnce_ATrialThatClosesItsOwnScopeIsNotTheNextOneAgain`,
  `TestRunWatch_ATrialThatClosesItsOwnScopeIsNotTheNextOneAgain`)
- while a scope's trial is queued or running, its next one is due an interval
  after that one started (`Scheduler.TrialDueAt`): one step asks whether the
  target is back, and a trial that takes longer does not hold the scope up
  (`TestScheduler_ARunningTrialIsTheOnlyOneForAnInterval`)
- success opens the scope: its held work goes out at the pace of its drive, not
  the whole backlog at once, and runs as trials of the scope, so that each success
  lets out more (R-6.8.24, sync-engine.md "The pace of a drive" and "A scope closes
  and opens")
- an answer about the item opens the scope of a pause (`service`, a throttled
  drive) as a success does, though the item has failed: OneDrive is up and dealt
  with it. `ScopesProvenBy` is the one table of what each answer proves: a scope
  closed, OneDrive up, or nothing. So ten locked files cost one interval and not
  ten (`TestRunOnce_ALockedFileShowsThatOneDriveIsBack`,
  `TestEngineFlow_WhatAFailedTrialSaysOfItsScope`). A full OneDrive or a full disk
  is not opened by it
- matching-scope persistence evidence extends the scope, slows the drive down,
  and takes back the admitted work the scope blocks before a worker reaches it
- inconclusive outcomes (no answer about the item, a failure here) re-arm the
  current interval without inventing a new blocker row, but only while something
  still waits for the scope
- a scope whose time has passed and that nothing waits for is
  discarded; until its time it stays, since a `Retry-After` is about the drive
  and not about the work that met it

Condition family, HTTP status, and error
text stay in runtime classification and logs rather than durable retry rows.

`block_scopes` remains the only durable owner of shared trial timing.

### Trial timing

Trial timing is scope-aware:

- `throttle:target:*` and `service` honor server `Retry-After` exactly when
  present, in either form `ResponseRetryAfter` reads
- all locally timed scopes use a fixed 60-second interval when server timing
  is absent

### Restart semantics

Startup normalization applies persisted-scope policy before admission begins:

- current-plan preparation prunes stale `retry_work` against the latest
  actionable set before runtime startup
- active `block_scopes` are reloaded and may become immediate trials when due,
  but a scope past its time that nothing waits for is pruned during startup
  normalization
- observation-owned read boundaries are re-derived only from current
  observation, not from persisted `block_scopes`
- account-auth state remains catalog-owned, not a retry scope

Timer release never revalidates current truth. Once startup preparation has
loaded surviving `retry_work`, `block_scopes` and `waiting_work`, held exact work is released
only from runtime-owned held state. Released exact work re-enters the engine's
batch of ready steps before any worker dispatch; timer callbacks do not own
or append directly to a worker queue. In code, the shared current-truth
observe/load/build/reconcile pipeline lives in `engine_current_plan.go`,
startup normalization lives in `engine_startup.go`, runtime admission lives
in `engine_runtime_start.go`, and completion-time
persistence, held release, and the end of a trial live in one
`engine_runtime_*` family rather than being spread across controller-shaped
helpers.

## What Holds The Work That Waits

The sync engine has none of these:

- a mixed failure/reporting ledger
- failure-role transitions such as `item`, `held`, or `boundary`
- a retry queue inside the decision
- transport-level retry for sync workers

What it has instead:

- `retry_work` for work that failed and is tried again
- `waiting_work` for the work that waits for a scope
- `block_scopes` for shared trial timing and blocker lifecycle
- `observation_issues` for durable current-truth/content problems
- engine-owned retry/trial loops
