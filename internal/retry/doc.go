// Package retry owns when the product tries again: the retry policies and the
// backoff state every other package takes them from:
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
// The named policies (named.go, tabled in docs/design/retry.md) hold the
// attempts and delays of each layer that retries.
//
// # Exclusions
//
// The hash retry in driveops/transfer_download.go (MaxHashRetries, 2 by
// default, no backoff) is intentionally excluded — it's a simple 10-line loop
// with no backoff, and wrapping it in Policy would add complexity for no benefit.
package retry
