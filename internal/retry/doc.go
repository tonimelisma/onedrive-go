// Package retry provides unified retry policies and stateful backoff for the
// onedrive-go sync engine.
//
// The package consolidates independent retry/backoff implementations into a
// single set of primitives:
//
//   - [Policy] defines an immutable exponential backoff configuration (base delay,
//     multiplier, jitter, max attempts, max delay). Named policy instances capture
//     the exact parameters used at each layer of the retry cascade.
//
//   - [Backoff] wraps a Policy with mutable state for long-running loops (observer
//     watch loops) that need to track consecutive errors across iterations.
//
//   - [ResponseRetryAfter] is the one reader of a response's Retry-After field,
//     shared by [RetryTransport] and the graph client.
//
// # Named Policies
//
// Named policies preserve exact behavior from their original implementations:
//
//   - [TransportPolicy]: HTTP transport retries (RetryTransport) — 6 attempts, 1s-60s.
//   - [DriveDiscoveryPolicy]: Transient 403 retry during drive enumeration — 5 attempts.
//   - [WatchLocalPolicy]: Local observer error backoff — infinite, 1s-30s, no jitter.
//   - [WatchRemotePolicy]: Remote observer error backoff — infinite, 5s-dynamic, no jitter.
//   - [FullRefreshPolicy]: Failed full check of OneDrive in watch mode — infinite, 1m-1h, no jitter.
//
// # Exclusions
//
// The hash retry in driveops/transfer_manager.go (downloadWithHashRetry, max 2
// retries, no backoff) is intentionally excluded — it's a simple 10-line loop
// with no backoff, and wrapping it in Policy would add complexity for no benefit.
package retry
