# Performance Benchmarking

GOVERNS: README.md (Representative Performance section), cmd/devtool/main.go, internal/devtool/bench*.go

Implements: R-6.1.6, R-6.1.7, R-6.1.8, R-6.1.9, R-6.1.10, R-6.10.6, R-6.10.14, R-6.10.15

## Overview

The repository needs a first-class way to do three related but distinct jobs:

1. prove or falsify the performance targets in [non-functional.md](../requirements-non-functional.md)
2. help maintainers find real bottlenecks in representative sync workloads
3. publish honest, reproducible representative results for users without
   turning the README into an unsourced marketing claim

This design treats performance benchmarking as a repo-owned verification and
reporting surface, not as an ad hoc collection of one-off shell scripts or
GitHub Actions timings.

The existing production-visible instrumentation in `internal/perf`, the live
timing summaries written by the E2E harness, and the verifier's machine-readable
summary output are inputs to this design. They are not, by themselves, proof of
the product's CPU, memory, or throughput targets. Benchmarking must combine:

- external process truth such as wall time, CPU, and peak RSS
- repo-owned internal counters and phase timings that explain where time went
- controlled scenario definitions that can be rerun and compared over time

The implementation should stay deliberately small:

- one benchmark runner entrypoint
- one machine-readable result schema
- one generated report path from that schema
- one source of truth for internal performance counters
- one first representative scenario before broadening coverage

## Ownership Contract

- Owns: Named benchmark scenario definitions, benchmark result schema, benchmark report generation, benchmark publication policy, and the repo-owned `cmd/devtool` entrypoint that runs representative benchmark scenarios.
- Does Not Own: Production perf counter collection, sync-engine correctness, Graph transport semantics, or the user-facing `status --perf` / `perf capture` runtime surfaces.
- Source of Truth: The benchmark scenario registry plus the generated machine-readable benchmark result artifacts for each run.
- Allowed Side Effects: Creating benchmark fixtures under explicit temp/work directories, invoking repo-owned CLI flows, capturing machine/process metrics, writing benchmark result artifacts, and generating Markdown summary reports.
- Mutable Runtime Owner: The `cmd/devtool` benchmark runner owns mutable benchmark-run state for one invocation. Production runtime state remains owned by the product command or daemon being measured.
- Error Boundary: The benchmark runner translates fixture-setup, command-execution, environment, and artifact-write failures into benchmark-run outcomes. Product/runtime failures remain product failures and are captured as benchmark evidence rather than being hidden behind benchmark-specific retry or fallback behavior.

## Verified By

| Behavior | Evidence |
| --- | --- |
| The repo already has a machine-readable timing-summary foundation for live E2E timing windows rather than only human log output. | `TestE2ETimingRecorderWritesEventsAndAggregatedSummary`, `TestE2ETimingRecorderLoadsExistingEventsAcrossProcesses` |
| The verifier already owns machine-readable run summaries instead of forcing downstream tooling to scrape console text. | `TestRunVerifyWritesSummaryJSONOnSuccess`, `TestRunVerifyWritesSummaryJSONOnFailure` |
| Repo-owned benchmarking now has a subject-aware `devtool bench` entrypoint with named scenarios, JSON result bundles, and deterministic summary aggregation. | `TestNewBenchCmdRequiresScenarioFlag`, `TestNewBenchCmdDefaultsSubjectToOnedriveGo`, `TestNewBenchCmdPassesFlagsThrough`, `TestRunBenchRequiresRepoRootAndScenario`, `TestBenchRegistriesAreSortedAndIncludeBuiltins`, `TestRunBenchStartupEmptyConfigSucceeds` |
| A live run prepares its own remote fixture outside every sample and removes it after: it deletes what an earlier run left under the benchmark's one remote folder `/onedrive-go-e2e-bench`, uploads the golden fixture, creates the work slots' folder and waits until the golden is visible, and at cleanup deletes the folder on a context of its own. A drive the allowlist does not name is never touched: the preparation fails before its first command and every sample is a fixture failure that says why. The checked-in fixture's paths stay strictly inside that folder, whose name the e2e preflight scrub deletes. | `TestBidirectionalScenarioPreparesAndRemovesItsRemoteFixture`, `TestBidirectionalScenarioOffTheAllowlistTouchesNothingRemote`, `TestBenchRemoteFixturePathsStayInsideTheBenchmarkFolder` |
| The engine scale scenarios measure one phase each through the engine's own test, with its counters, in a process of its own; an engine that does not measure fails the sample. | `TestScale_EnginePhase`, `TestBenchScaleScenario_MeasuresThroughTheEnginesTest`, `TestBenchScaleRun_AnEngineThatDoesNotMeasureFailsTheSample` |
| The live benchmark lane is `.github/workflows/bench.yml`, dispatch-only, in the e2e jobs' concurrency group, with minimal token permissions, the e2e job's masked test drive, the result redacted before upload, every action pinned, and a timeout no longer than the group's longest ci.yml job. | `TestBenchWorkflowHoldsItsContract` |
| The benchmark runner now owns one canonical live bidirectional catch-up scenario with a checked-in deterministic fixture contract, stable denominator math, scoped live config, and dry-run delta readiness checks; a measured sync that leaves the tree short of the expected fixture is an invalid sample, and a cleanup or probe reads a missing item only from the CLI's own error line for it, and a 5xx only from the CLI's server-problem line ("Error: OneDrive had a temporary server problem. Try again in a few minutes."), the one line that names it without `--verbose`, which the benchmark never passes; both sentences are held to the CLI's source. The remote reset, the visibility probe and the delta wait read their deadline from, and wait between attempts on, a clock the subject carries (`benchRetryClock`, the wall clock by default), so their tests record the waits and take no wall time. | `TestLoadSyncBidirectionalCatchup100MFixturePlanIsDeterministicAndSized`, `TestSyncBidirectionalCatchupMutationSelectionIsDisjoint`, `TestCreateBenchBidirectionalRuntimeWritesScopedIncludedDirs`, `TestWaitForBenchRemoteDeltaReadyReturnsOnceThePlanHoldsTheRemoteChanges`, `TestRunBidirectionalSampleCommandOrderAndPerfSummary`, `TestRunBidirectionalSampleIsInvalidWhenTheMeasuredSyncMissesTheRemoteChanges`, `TestCLIReportsRemoteItemMissing_ReadsOnlyTheCLIErrorLine`, `TestResetBenchRemoteScopeRetriesUntilSuccessOrNotFound`, `TestWaitForBenchRemoteScopeVisibleRetriesTheCLIsServerProblemLine`, `TestWaitForBenchRemoteScopeVisibleGivesUpAtItsDeadline`, `TestClassifyBenchVisibilityErrorAllowsRetryableFamilies`, `TestBenchCLIErrorLinesFollowTheCLIsSource` |

## Objectives

- Prove the target requirements in `R-6.1.*` with named, repeatable evidence.
- Expose realistic bottlenecks in representative sync workloads instead of
  optimizing from intuition.
- Make the benchmark methodology explicit enough that future numbers are
  comparable across branches and dates.
- Publish a small set of representative results for users while keeping the
  authoritative evidence and methodology in repo-owned artifacts and docs.

## Non-Goals

- Replacing `go test -bench` microbenchmarks for hot leaf functions. Those
  still matter for package-local CPU/allocation diagnosis.
- Turning a `go run ./cmd/devtool verify` profile into a performance
  benchmark lane.
- Treating GitHub Actions wall-clock runtime as product benchmark truth.
- Emitting durable benchmark history from production runtime state. Production
  logs remain operational telemetry; benchmark runs are explicit repo-owned
  exercises.

## Avoiding Duplicate Systems

This design intentionally rejects parallel benchmark subsystems.

- The benchmark runner must reuse `internal/perf` for product-owned counters
  instead of re-counting bytes, requests, or phase timings itself.
- Benchmark artifacts are the only source of truth for published benchmark
  numbers. Markdown reports and README snippets are derived views.
- The benchmark harness may reuse existing E2E fixture or timing helpers, but
  it must not create a second, mostly-overlapping fixture framework unless a
  real incompatibility forces that split.
- `devtool bench` is the single repo-owned benchmark entrypoint. Additional
  helper commands are acceptable only when they support that one entrypoint,
  not when they create a second benchmark UX.

## Ecosystem Lessons

The design intentionally copies the shape used by mature sync and backup tools
instead of inventing a benchmark story in isolation.

- `rclone` is a strong model for separating human progress, structured logs,
  machine-readable live stats, and opt-in profiling. We should copy that split,
  not just its counters.
- `Syncthing` is a strong model for serving different audiences through
  different surfaces: GUI/live status, REST, Prometheus metrics, event streams,
  and explicit profiling/debug support.
- `restic` is a strong model for documenting stable JSON output and for being
  explicit about the performance cost of user-facing conveniences such as
  progress estimation.
- `rsync` is a warning as much as a model: progress and ETA are useful for
  humans but can be misleading when the underlying algorithm is doing more than
  a simple byte stream copy.
- `hyperfine` is a strong model for benchmark mechanics: warmups, prepare
  hooks, multiple runs, outlier awareness, and exportable JSON/Markdown output.

The practical consequence is that this design should optimize first for
observability and measurement discipline, then for published benchmark tables.

## Audiences

Different consumers need different answers.

- End users care about startup time, catch-up time, no-op sync cost, idle watch
  resource usage, and whether progress is visible and believable.
- Power users care about machine-readable outputs, structured logs, and enough
  context to compare one run or configuration against another.
- Maintainers care about proof metrics plus bottleneck attribution: is the
  scenario limited by network, Graph throttling, hashing, planner work,
  filesystem I/O, or database work.
- README readers need only a few representative numbers, but those numbers must
  be tied back to the authoritative artifacts and methodology.

## Benchmark Shape

The benchmark system should stay as one maintained suite, one artifact format,
and one repo-owned runner. Controlled, live, and comparative workloads are
scenario modes within that one harness, not separate benchmark subsystems.

The first representative benchmark is intentionally a real OneDrive-backed
synthetic fixture. One long run through that scenario already yields external
proof metrics plus the internal attribution from `internal/perf`, which is
enough to find bottlenecks without maintaining several different benchmark
programs.

### Controlled Synthetic Scenarios

Controlled scenarios are the main regression and bottleneck-finding surface.
They use repo-owned local fixture construction plus mocked, recorded, or seeded
remote state so the workload is repeatable.

These scenarios are where we should prove planner, observer, store, executor,
and reconciliation scaling characteristics without network noise dominating the
result.

### Live Representative OneDrive Scenarios

Live scenarios use a real account and a named remote fixture to measure the
real user path. They are the truth surface for claims such as "catching up
on a 100 MiB tree changed on both sides behaves like this on real OneDrive."

These scenarios are expected to be noisier than controlled runs. They belong in
explicit manual or scheduled lanes, not in required per-PR verification.

### Cross-App Comparisons

Cross-app comparisons run the same named fixture and starting state through
`onedrive-go` and another sync client on the same machine and network, with the
same measurement rules and documented caveats.

Cross-app comparisons are publication material, not merge gates. They exist to
ground external claims and to identify large product gaps worth investigating.

The first comparison target should be `abraunegg/onedrive`, because it is the
closest comparable OneDrive-focused sync client for full-sync behavior. The
second planned comparison target should be `rclone`, because it is the most
useful automatable CLI baseline for one-off and scripted sync-style operations.
Other tools may be added later once the core harness and fixture methodology
are stable.

## Scenario Taxonomy

Every benchmark scenario must have a stable, human-readable scenario ID. These
IDs are part of the publication contract and must not depend on incidental file
paths or machine names.

Initial benchmark families:

- `startup-empty-config`
- `engine-first-sync-10k`, `engine-first-sync-100k`
- `engine-quiet-sync-10k`, `engine-quiet-sync-100k`
- `engine-idle-watch-10k`, `engine-idle-watch-100k`
- `sync-bidirectional-catchup-100m`
- `sync-local-burst-1k-edits`
- `sync-remote-burst-1k-edits`
- `sync-large-files-10x1gb`

The first harness-validation scenario is `startup-empty-config`. The first
representative sync scenario is `sync-bidirectional-catchup-100m`. It is a
real OneDrive-backed benchmark-owned fixture generated from a checked-in
synthetic manifest that totals exactly 100 MiB across roughly 2.6K files. The
measured phase is intentionally a bidirectional catch-up run, not an initial
sync and not a one-way repair pass. Each sample establishes an unmeasured clean
baseline, mutates a disjoint remote subset out of band, proves the remote
mutations are visible to the delta/planning path through a dry run, which
commits no state cursor, mutates a disjoint local subset, and then measures a
normal bidirectional `sync`.

## Scenario Contract

Every scenario must define an explicit execution contract. The benchmark runner
must not infer these rules ad hoc from the command being exercised.

Required scenario contract fields:

- subject-under-test ID
- scenario ID and benchmark class
- fixture setup procedure for local and remote state
- configuration profile used for the run
- warmup policy
- exact timer start condition
- exact timer stop condition
- success and convergence predicates
- cleanup/reset procedure between repetitions
- denominator fields recorded for the workload

The subject-under-test ID is required from the start so the same benchmark
artifact and reporting pipeline can measure `onedrive-go` and comparison apps
without inventing a second schema later.

The configuration profile must be explicit:

- `default-safe`: default shipping settings and safety invariants intact
- `tuned`: non-default but documented tuning values
- `comparative`: settings chosen to make a fair cross-app comparison

Public headline results should come from `default-safe` runs unless the report
clearly states otherwise.

The denominator fields are mandatory because raw timings are not comparable on
their own. At minimum, each scenario must record the number of files,
directories, changed items, changed bytes, expected transfers, and expected
deletes relevant to the run.

## Measurement Model

Benchmark evidence must separate proof metrics from explanation metrics.

### External Proof Metrics

These are the primary truth metrics used for target validation and public
reporting:

- wall-clock duration
- user CPU and system CPU
- peak RSS / max resident set size
- bytes read and written at the process level when available
- success/failure and correctness outcome

These metrics must come from the operating system or process runner, not only
from repo-internal counters.

### Internal Explanation Metrics

These metrics come from repo-owned instrumentation and explain why a scenario
behaved the way it did:

- observe/plan/execute/reconcile durations
- bytes transferred and item counts
- Graph request, retry, and status-class counts
- SQLite transaction counts and cumulative DB time
- transfer-manager timing and throughput
- watch-event counts where applicable

Internal metrics explain bottlenecks. They do not replace external proof
metrics when validating `R-6.1.*`.

### Headline Metrics For Public Reporting

The benchmark report and README summary should focus on a small stable set of
user-relevant metrics:

- startup time
- idle watch CPU and RSS
- no-op reconcile time on a large tree
- initial sync time for a representative file-count workload
- local-change and remote-change convergence time

ETA should be treated as a live UX aid rather than a canonical benchmark metric.
Progress estimation is useful in the product surface, but it is too sensitive
to workload shape and algorithmic details to serve as a primary proof metric.

### Denominator And Attribution Metrics

Every benchmark artifact must also carry the workload size and attribution data
needed to interpret the headline numbers:

- file count and directory count
- changed item count and changed byte count
- total remote enumeration size where relevant
- transfer, delete, cleanup, and conflict-copy action counts where relevant
- phase timings and aggregate resource counters

## Repeatability Controls

Every benchmark run must record enough context to understand what was measured.

Required run metadata:

- benchmark class and scenario ID
- git commit
- benchmark runner version/schema version
- machine description: operating system, architecture and processor count,
  never the computer's name, since results are published
- OS and Go version
- account/fixture identity labels redacted to stable scenario-owned names
- warm or cold start/cache policy
- repeat count and aggregation rule
- whether the run used live OneDrive, mocked remote state, or cross-app
  comparison mode

Benchmark methodology must also state:

- how the local tree is seeded before the run
- how the remote tree is seeded before the run
- what counts as convergence or success
- what cleanup/reset happens between repetitions

The methodology must also state whether the scenario is intentionally measuring
warm-cache or cold-cache behavior. Those are different workloads and must not
be mixed into one published number.

## Measurement Mechanics

The benchmark runner should combine operating-system process measurement with
repo-owned artifacts.

- External proof metrics should come from process-level measurement such as
  `/usr/bin/time` on macOS or Linux equivalents, not from product logs alone.
- Internal explanation metrics should come from repo-owned perf, E2E timing,
  and scenario-specific artifacts.
- Controlled scenarios should support explicit warmup and reset hooks.
- Live representative scenarios must reset both local and remote fixture state
  between measured repetitions.
- Cross-app comparisons should use paired runs on the same machine and network,
  with alternating or randomized run order to reduce drift from transient
  conditions.

## Sample Size Guidance

Sample size depends on scenario cost and noise. The runner should not use one
fixed repetition count for every workload.

- Startup and other short controlled scenarios: `10-20` measured runs after a
  small number of warmups.
- Controlled end-to-end scenarios under roughly one minute: `5-10` measured
  runs.
- Multi-minute controlled sync scenarios: `3-5` measured runs, reported with a
  median plus spread.
- Live representative OneDrive scenarios: at least `3` paired runs before the
  result is considered publishable.
- Idle watch scenarios: at least `3` soak runs of meaningful duration, with
  steady-state and burst behavior reported separately when possible.

If variance remains high, the default response should be to stabilize the
fixture or split the scenario, not to silently inflate the sample size until a
number looks stable.

## Outputs And Publication

The benchmark harness must write one machine-readable result bundle per run and
should also support generated Markdown summaries from the same data.

Planned output layers:

- local run output under an explicit output directory such as
  `./.artifacts/benchmarks/` or `--output`
- `benchmarks/releases/<version>/results/*.json`: committed release-version
  benchmark artifacts
- `benchmarks/releases/<version>/reports/*.md`: committed release-version
  generated reports
- `docs/reference/performance-benchmarks.md`: curated methodology and current
  representative results
- `README.md`: a short "Representative Performance" section that links back to
  the full benchmark report and methodology

The README is a summary surface only. It must never be the sole location of the
numbers or the methodology behind them.

The README update is intentionally trivial once the artifacts and generated
report exist. The benchmark system should not grow special logic just for the
README.

Ordinary local benchmark runs do not need to be committed. The committed track
record lives at release granularity: for each released version, the repo should
contain the blessed machine-readable benchmark artifacts and generated reports
used to represent that release's performance.

Any published representative number must include or link to:

- machine profile
- run date
- run count or sample-size summary
- scenario ID
- subject-under-test ID
- configuration profile
- whether the run was controlled, live, or comparative
- a path or link to the fuller benchmark report

## Benchmark Runner Ownership

`cmd/devtool` owns benchmark orchestration and publication because benchmarking
is a repo verification/reporting concern, not a product CLI concern.

Planned responsibilities for the benchmark runner:

- subject adapter selection for `onedrive-go` and comparison apps
- scenario registry and fixture setup
- invocation of repo-owned CLI commands and/or E2E helpers
- external process metric capture
- collection of repo-owned timing/counter artifacts
- result normalization and report generation

The benchmark runner may reuse E2E fixture helpers or timing helpers, but the
benchmark suite is intentionally not just "run some E2E tests and time them."
Correctness E2E and benchmark reporting have different stability and reporting
requirements.

Cross-app support must be a compatibility requirement of the runner and the
artifact schema from v1. It does not need full comparison automation in the
first increment, but the core model must not assume that `onedrive-go` is the
only measurable subject.

### Delivered Benchmark Runner Slices

The implemented slices stay intentionally narrow: first the runner shape,
then one canonical live representative catch-up benchmark.

- `go run ./cmd/devtool bench --scenario <id>` is the repo-owned benchmark
  entrypoint.
- `--subject <id>` defaults to `onedrive-go`.
- `--runs <n>` and `--warmup <n>` override scenario defaults. `-1` means "use
  the scenario default"; `0` is an explicit zero-run override.
- `--json` emits the machine-readable result bundle to stdout.
- `--result-json <path>` writes the same bundle atomically to disk.

The implemented v1 subject adapter is `onedrive-go` only. It builds the repo
binary once per invocation, records repo/host metadata, and measures benchmark
samples against that built binary. Build time is not part of the measured
samples.

The implemented v1 scenario is `startup-empty-config`:

- class: `controlled`
- config profile: `default-safe`
- defaults: `runs=15`, `warmup=3`
- command under test: `onedrive-go --config <cfg> --verbose drive list --json`

For each sample, the scenario creates fresh temp `HOME`, `XDG_CONFIG_HOME`
and `XDG_DATA_HOME` roots and writes a
minimal config that enables info-level logging. Success requires exit code `0`
and a valid `drive list --json` payload with empty `configured` and `available`
arrays. The auth/degraded arrays follow the product CLI's existing JSON
contract and may be absent when empty.

The result bundle is subject-aware and records:

- result format version
- subject metadata
- scenario metadata
- environment metadata
- run metadata
- per-sample proof metrics
- per-sample benchmark perf-summary metrics when available
- aggregate summary statistics

Per-sample proof metrics are stored in integer microseconds and bytes:

- wall-clock elapsed time
- exit code
- user CPU time
- system CPU time
- peak RSS
- stdout/stderr byte counts
- failure excerpt only when the sample failed

A timed one-shot `sync` that exits non-zero fails its sample, including one
that finished but left work (it exits 1, R-6.6.28): such a run is not a
measurement of a full sync. Its excerpt starts with the sync's summary line,
which says what it left, before the tail of its error output
(`classifyBenchProcessFailure`,
`TestClassifyBenchProcessFailure_ASyncThatLeftWorkFailsWithItsSummary`).

For this first scenario, explanation metrics come from the command's existing
performance summary log line captured on stderr. The subject also
writes its default logs into the data folder the scenario isolates; the runner
does not read them.

The engine scale scenarios (`internal/devtool/bench_scale.go`) each measure one
phase of the sync engine at 10,000 or 100,000 files of about 25 bytes, 100 to a
folder:

- class: `controlled`; config profile: `default-safe`; defaults: `runs=3`,
  `warmup=0`
- `engine-first-sync-*`: a bidirectional sync that brings the whole drive down
  into an empty folder, a fresh one for each sample
- `engine-quiet-sync-*`: a sync of that tree with nothing changed
- `engine-idle-watch-*`: `sync --watch` over that tree for six minutes after
  its local observer is ready, which holds one poll at the default interval

No product command can sync without OneDrive, so the phase is run by the
engine's own test, `TestScale_EnginePhase`, in a process of its own per sample.
The OneDrive it syncs with computes every item from its number and answers at
once, so the numbers are the client's own work, its disk and its store, and the
peak memory holds no fixture. They leave out the network, the Graph client's
decoding and the command line around the engine; the live scenario measures
those. It commits with production's disk waits and logs nothing. Elapsed and
processor time are the phase's, without opening the engine; peak memory is the
process's, the opening included. The engine's counters are the sample's
`perf_summary`. A phase whose sync does not do exactly the expected work fails
its sample.

The implemented v1 representative sync scenario is
`sync-bidirectional-catchup-100m`:

- class: `live`
- config profile: `default-safe`
- defaults: `runs=3`, `warmup=0`
- command under test: `onedrive-go sync`

The scenario uses benchmark-owned remote fixture slots under
`/onedrive-go-e2e-bench/work/sync-bidirectional-catchup-100m-v1/<slot>` and narrows the
benchmark drive with `included_dirs` to that exact subtree. The checked-in
manifest defines four file bands totaling exactly 100 MiB:

- `documents`: 1600 files × 256 B
- `metadata`: 900 files × 4 KiB
- `assets`: 160 files × 256 KiB
- `media`: 8 files × 7 MiB

Each measured sample follows the same contract:

1. create a fresh local runtime and materialize the canonical fixture under the
   scoped included directory
2. reset the selected work slot by deleting it, copying the benchmark-owned
   golden remote fixture into the same slot path, and waiting for the reset slot
   to become path-visible
3. run an unmeasured dry-run sanity probe to ensure the ready remote slot is
   visible through the sync planning path without requiring uploads, downloads,
   deletes, or conflicts
4. run an unmeasured bidirectional sync to establish a clean baseline and
   persist the observation cursor
5. apply deterministic remote deletes, truncations, and creates through direct
   file-operation commands owned by the benchmark fixture controller
6. poll `sync --dry-run` until the expected remote-side downloads and local
   deletes appear in the plan
7. apply deterministic local deletes, truncations, and creates on disjoint
   paths
8. measure a normal bidirectional `sync` until process exit, then verify the
   local tree matches the expected merged fixture exactly

The dry-run delta-readiness probe is deliberate. Graph path endpoints and the
delta endpoint are not the same consistency surface; a direct `stat` or parent
`ls` proving that a file exists is not proof that the next incremental sync
will observe the same mutation. The benchmark therefore uses the product's own
dry-run observation/planning path as the readiness proof. A dry run commits no
observation cursor, which the sync package's own dry-run tests hold it to
(`TestRunOnce_DryRun_NoExecution`,
`TestRunOnce_DryRun_MountRootDoesNotSaveScopedDeltaToken`); the benchmark
reads no product state itself. A probe that consumed the changes would leave
the measured sync nothing to download, and the tree check in step 8 marks
that sample invalid. The benchmark imports no product package: it drives the
built CLI and reads only its output, the log file and the synced tree.

Remote fixture preparation is separate from the measured sample window and
belongs to the run (`prepareRemoteFixture`, `bench_live_fixture.go`). Every
remote path the benchmark names is strictly inside one folder,
`/onedrive-go-e2e-bench`, which the manifest loader enforces
(`validateBenchRemoteFixturePaths`); nothing outside it is created, changed or
deleted. Before the first sample, the run checks the drive against the
test-account allowlist, deletes whatever an earlier run left in that folder,
materializes the fixture locally, uploads it with `put` as the golden fixture
`/onedrive-go-e2e-bench/golden/sync-bidirectional-catchup-100m-v1`, creates the
work slots' parent folder, and waits until the golden is visible. At the end of
the run, its cleanup deletes the folder again on a context of its own
(`benchRemoteCleanupTimeout`), so an interrupted run still removes what it
created. A run killed before its cleanup (a job timeout) leaves the folder
behind, and the next e2e run's preflight scrub deletes it: the folder's name
starts with `onedrive-go-e2e`, the prefix the live suites own. No golden
outlives a run because the fast e2e lane's whole-drive `sync --download-only`
would otherwise download 100 MiB on every pull request. A run that cannot
prepare the fixture still writes its result bundle: every sample is
`fixture_failed` with the reason. The fixture slot (`--fixture-slot`, `slot-00`
to `slot-05`, default `slot-00`) only names the work path under the folder; with
a fresh golden per run, no slot pool is kept (`pool_status_before_run` is
`prepared-this-run`). The sample runtimes copy the drive's token and the
inventory catalog (`catalog.json`) from `.testdata/`, as the live suites do.
The result bundle records the fixture ID, fixture version, selected slot,
remote scope path, included directory, and per-sample baseline/mutation/delta
setup timings.

## Running In CI

The engine scenarios run in the job `bench-engine` of
`.github/workflows/bench.yml`, which holds no credential and no concurrency
group, so a run from a branch can be compared with one from `main` without
holding up an e2e job. They run anywhere else too, but on a computer doing other
work only their counters and processor times are comparable.

The live scenario runs only in CI, on manual dispatch of
the same workflow (R-6.10.15): never on a push, a pull request or
the schedule, and never in a verify profile. Its job `bench` runs on the e2e test
drive, so it joins the e2e jobs' concurrency group `live-account-e2e` and never
runs beside them (cancel-in-progress off); GitHub keeps at most one waiting job
per group, so a dispatch while an e2e job already waits replaces the waiting
one (the DoD wait reruns a canceled e2e check). It receives the drive the way
every live job does: the masking script first, the Azure OIDC login with one
retry, the Key Vault downloads of the catalog and the drive's token into
`.testdata/`, and the rotated token saved back at the end. Those steps are the
e2e job's, duplicated with a comment rather than moved into a composite
action, because the drive-exposure check (`TestCIWorkflowSetsNoTestDriveInJobEnv`'s
`workflowDriveExposures`) and the pin rule read steps from the workflow files
alone. The job runs `go run ./cmd/devtool bench --scenario <scenario> --runs
<runs> --warmup <warmup> --result-json /tmp/bench-results/result.json`, its
inputs passed through `env`, then replaces every masked spelling in
`/tmp/bench-results` and uploads it as the `bench-result` artifact (30 days).
Its permissions are `contents: read` and `id-token: write`; its 180-minute
timeout covers the default three-sample run and is no longer than the group's
longest ci.yml job, which the DoD wait and the nightly bound read as the
longest a queued e2e check waits. `TestBenchWorkflowHoldsItsContract` holds the
file to all of it.

Dispatch it from `main` (inputs optional; `runs` and `warmup` take `-1` for the
scenario default):

```
gh api -X POST repos/tonimelisma/onedrive-go/actions/workflows/bench.yml/dispatches \
  -f ref=main -f 'inputs[scenario]=sync-bidirectional-catchup-100m' \
  -f 'inputs[runs]=-1' -f 'inputs[warmup]=-1'
```

A successful run's log ends with the `==> bench summary` of status `success`,
and its `bench-result` artifact holds `result.json` with `run.status` and
`summary.status` `success`, three measured samples, and `setup.remote_scope_path`
under `/onedrive-go-e2e-bench`; the drive's root holds no
`onedrive-go-e2e-bench` folder afterwards.

The remote-scope visibility probe treats the parent `ls` output as a set of
exact entry names, not substring evidence. Sibling entries such as
`test-scope-backup` must not satisfy visibility for `test-scope`.

Per-sample runtime cleanup is part of the same benchmark outcome contract. If a
sample finishes its measured command successfully but teardown of the sample's
isolated runtime root fails, the runner downgrades that sample to
`fixture_failed` instead of silently discarding the cleanup error.

## Publication Rules

- Default local verification and required CI remain correctness-focused.
- Controlled benchmark scenarios may become optional local tooling and
  scheduled/manual CI lanes.
- Live representative scenarios and cross-app comparisons remain
  scheduled/manual by default.
- Cross-app comparison reports must document the compared app versions, machine,
  network assumptions, fixture state, and any feature mismatch caveats.
- Public benchmark summaries must be generated from benchmark artifacts, not
  copied in manually.
- Public README summaries must be intentionally sparse: a few representative
  numbers only, each tied to a machine, date, scenario ID, and full report.
- The repository should keep a committed release-by-release benchmark track
  record. That means each release may promote a curated set of benchmark
  artifacts and reports into `benchmarks/releases/<version>/`.

## Comparison Fairness Rules

Cross-app comparisons must compare like with like as closely as possible.

- The starting local and remote state must be equivalent for every app under
  test.
- Safety and correctness differences must be disclosed. A faster app that skips
  a safety invariant is not directly equivalent.
- Configuration differences that materially affect concurrency, hashing,
  verification, or deletion safety must be documented.
- If a competing app lacks a comparable mode, the report must say so instead of
  forcing an artificial equivalence.
- Comparison artifacts must record app version, command/config, machine, and
  run order.

## Increment Plan

This work is intentionally staged.

### Increment 1: Spec And Schema

- create the benchmark design doc
- add the missing non-functional requirements
- define scenario IDs, output schema shape, and publication rules

### Increment 2: Benchmark Runner Skeleton [delivered]

- add a repo-owned `cmd/devtool` benchmark entrypoint
- add scenario registration and JSON output plumbing
- make the result schema and runner subject-aware so they also work for
  cross-app measurement later
- record external process metrics and baseline run metadata
- define the scenario contract shape, denominator fields, and sample-size policy
- implement the harness-validation scenario `startup-empty-config`

### Increment 3: Canonical Live Bidirectional Catch-Up Benchmark [delivered]

- implement `sync-bidirectional-catchup-100m`
- keep one benchmark harness and one artifact format instead of parallel
  benchmark subsystems
- add a deterministic 100 MiB fixture manifest with disjoint local and remote
  mutation sets
- scope the live benchmark with `included_dirs` so it never observes or mutates
  the rest of the configured drive
- establish an unmeasured bidirectional baseline, prove remote delta readiness
  with no-commit dry-run probes, then measure a bidirectional catch-up pass
- keep the scenario manual-only and outside default verification (since run
  by dispatch of `.github/workflows/bench.yml`, Running In CI above)
- reuse existing `internal/perf` summaries for explanation metrics while the
  benchmark runner records external proof metrics

### Increment 4: Fixture Prepare And Ready Slot Pool [partly delivered]

Delivered: each run prepares its own golden fixture and removes it after
(Benchmark Runner Ownership above). Not delivered: a ready slot pool that
outlives a run, which the test drive's whole-drive e2e syncs make costly.

- add `devtool bench prepare --scenario sync-bidirectional-catchup-100m`
- maintain benchmark-owned golden and working remote fixture slots
- validate ready slots through the sync planning path instead of path
  visibility alone
- mark consumed slots dirty and replenish them outside measured sample windows

### Increment 5: Reporting Surface And Simple README Update

- add generated Markdown report output
- add `docs/reference/performance-benchmarks.md`
- add a small README summary section backed by generated artifacts
- include a representative-results table that cites machine, date, scenario,
  config profile, and run count

### Increment 6: Live And Comparative Runs

- add scheduled/manual live representative benchmark lanes (the manual lane is
  delivered: `.github/workflows/bench.yml`)
- add documented cross-app comparison methodology and initial comparison runs
- implement the first comparison subject adapter for `abraunegg/onedrive`
- implement the second comparison subject adapter for `rclone`
- add paired-run ordering and fixture-reset rules for comparative execution

## Open Design Constraints

- The benchmark runner must not create a second source of truth for runtime
  perf counters that already belong to `internal/perf`.
- Benchmark runs must keep secrets and account-specific identifiers out of
  committed artifacts.
- Large live-fixture scenarios need explicit reset/setup ownership so reruns do
  not accidentally inherit previous state and invalidate comparisons.
- Cross-app comparisons must compare like with like. If another app lacks a
  feature or safety invariant that `onedrive-go` enforces, the methodology must
  call that out instead of silently treating all elapsed time as equivalent.

## Comparison SQL Micro-Benchmarks

`BenchmarkComparisonQueries` (`internal/sync/syncstore/sqlite_compare_bench_test.go`)
timed `QueryComparisonState` plus `QueryReconciliationState`, the two queries
every plan ran until 2026-11-20 (below), over synced trees of 10k and 100k items in folders of 100:
a quiet tree, a OneDrive rename of a folder holding half the items (the
`followed_ancestor_deletes` shape) and the same rename made locally (the
`local_move_candidates` / `followed_local_ancestor_deletes` shape). Measured
on a 2-core host under modernc SQLite, one iteration each:

| Items | Quiet | Remote rename | Local rename |
| --- | --- | --- | --- |
| 10k, before | 2.3 s | 3.1 s | 57 s |
| 10k, after | 2.0 s | 2.1 s | 2.8 s |
| 100k, before | 22 s | 117 s | over 10 min |
| 100k, after | 23 s | 23 s | 24 s |

Before: `local_move_targets` took `MIN(target_path)` from an aggregate, which
has no column affinity, so its per-path join key got no automatic index and
every path scanned every move (moved items x paths, present since local move
pairing landed); and `followed_ancestor_deletes` joined descendants on a
`substr()` prefix expression instead of an indexed path range. After: the key
is cast back to TEXT, prefix joins are `path > p || '/' AND path < p || '0'`
ranges, and the followed-ancestor sets are materialized once instead of
re-evaluated per path. A rename now costs about a quiet pass; the quiet pass
itself (about 11 s per query at 100k items) is the next target.

Since 2026-11-20 the benchmark times what a plan reads (then `QueryPlannerRows`; since the planning read moved into the store and the decision into the planner, `decidedComparisonRows`, the same query and loop):
one query over the comparison chain, then the Go decision table
(`syncplan.Decide`) on every row. Before, the two SQL `CASE` expressions
decided and the chain ran twice, once per query. Same host, one iteration
each, both measured in the same session (the host also ran another branch's
tests):

| Items | Quiet | Remote rename | Local rename |
| --- | --- | --- | --- |
| 10k, two queries | 3.1 s | 1.6 s | 2.0 s |
| 10k, one query and Go | 0.43 s | 0.63 s | 0.74 s |
| 100k, two queries | 16.6 s | 16.8 s | 16.6 s |
| 100k, one query and Go | 4.7 s | 6.7 s | 7.6 s |

The change was to be reverted if the 100k plan read took longer than the
23 s it took when it was proposed. Earlier the same day the two-query
figures on this host were 15.5 s, 18.6 s and 38.4 s, so single runs vary
widely with the load.

`BenchmarkBaselineLookups` (`internal/sync/syncstore/baseline_cache_bench_test.go`)
times a drive-scale pass of baseline lookups: by path and by item ID for each
of 100k entries, one full iteration and a case-variant lookup per folder.
Since 2026-11-20 the baseline view returns entries by value instead of the
cache's pointers; the pass went from 63-66 ms to 84-103 ms (three runs each),
the price of copying a 208-byte entry per lookup, against a plan read of
several seconds.

## Planner Micro-Benchmarks

Two more stages of every plan were quadratic and are pinned by benchmarks
beside the comparison queries. Both were found by profiling a first sync of
a 140k-file tree and a watch replan over an 11k-row baseline on the same
2-core Linux host (Ubuntu, Go 1.27, modernc SQLite, 2026-11-01). The host
ran other workloads during these runs (load average 10 to 15 on 2 cores),
so wall times are upper bounds; the CPU seconds, from a
CPU profile of the same runs divided by the iterations, are the comparable
figures.

`BenchmarkBuildDependencies` (`internal/sync/internal/syncplan/planner_dependencies_bench_test.go`)
times `buildDependencies` over the action lists of a first upload (a remote
folder create per folder of 10 files, an upload per file) and a mixed plan
(every tenth folder renamed on one side with work under its source and
destination, every tenth deleted with its children, a case-only rename per
folder). `BenchmarkBuildDependenciesScanningOracle` is the implementation it
replaced, kept in the test file as the equivalence oracle, at 10k only:

| Actions | Upload, before | Upload, after | Mixed, before | Mixed, after |
| --- | --- | --- | --- | --- |
| 10k | 7.4 s | 0.07 s | 43 s | 0.14 s |
| 100k | about 15 min (profiled: 148 s at 44k, 1,877 s at 154k) | 0.54 s | not run | 1.08 s |

Before: `addMoveDeps` and `addRemoteCaseVariantDeps` compared every action
with every other action (the latter through `namekey.EqualPath`, which is why
the mixed shape was six times slower still), and `addChildDeleteDeps` and
`addMoveOutOfDeletedFolderDeps` did the same per folder delete; the exponent
was 2.0 to 2.3 and the stage was 91 % of a 34-minute first plan at 154k
actions. After: `dependencyIndex` maps actions by path, moves by source and
destination, and name-freeing remote deletes and moves by the name key of
their path, and lists the work below each folder delete and move source by
walking the folders above every path once; each rule then applies the same
pair predicate as before to a handful of candidates. The build is linear in
the actions times their depth (10k to 100k is 8x), and the equivalence test
`TestBuildDependencies_MatchesScanningOracle` holds the new builder to the
oracle's edges, duplicates included, over random plans of every shape.

`BenchmarkReplacePlannerVisibleState` (`internal/sync/syncstore/store_planner_visible_bench_test.go`)
times `replacePlannerVisibleStateTx`, the TEMP-table build inside every
plan's read transaction, over 9,910 rows a side against a baseline of the
same tree (ten top folders of 90 folders of 10 files): a quiet tree, and one
whose first top folder is gone from both sides while its 991 descendants are
still listed. `BenchmarkReplacePlannerVisibleStateCorrelatedPrune` builds the
same tables and prunes them with the statements this replaced:

| Shape | Before (wall / CPU) | After (wall / CPU) |
| --- | --- | --- |
| 9,910 rows, quiet | 471 s / 77 s | 2.4 s / 0.5 s |
| 9,910 rows, missing top folder | not run (same scan) | 2.6 s |

Before: each prune was a `DELETE ... WHERE EXISTS (SELECT 1 FROM baseline
parent ... WHERE substr(visible.path, 1, length(parent.path) + 1) =
parent.path || '/')`, a correlated scan of `baseline` per visible row (rows x
baseline rows, with a further cliff once `baseline` outgrows the 2 MB page
cache), measured live at 10 s, 65 s and 619 s per replan of the same 11.4k
rows as the baseline filled to 0, 4.4k and 11.3k rows. After: the missing
folders are computed once in a `MATERIALIZED` CTE (one pass over `baseline`
with a primary-key probe each) and each one deletes its subtree by the
primary-key range `path >= p || '/' AND path < p || '0'`, the idiom the
comparison CTEs use; `TestReplacePlannerVisibleStateTx_PruneUsesAPathRangePerMissingFolder`
asserts that query plan. The row inserts went from one compiled statement per
row (170 µs a row under this load; 48 µs prepared once per transaction) to
200-row `INSERT ... VALUES` statements (16 µs a row), the rest of the after
figure being the two `ORDER BY path` reads of the pruned tables.

What this does and does not say about R-6.1.3 (a first sync of 10K files in
under 10 minutes, still a `target`): the planning stages of a 10k first sync
now total a few seconds in-process, so planning no longer stands in the way,
but the target is about the whole sync, which is dominated by hashing the
tree and by Graph upload latency and throughput. Promoting it needs a
representative-benchmark run of the startup-plus-first-sync scenario
(Increment 5 above) against a live test drive with 10k files, recording wall
time, CPU and peak RSS per R-6.1.8, not a planner micro-benchmark.

