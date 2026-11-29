# Graph throttling research

- Date: 2026-11-01
- Status: research record; it describes what was found then, not current behavior.
- Source: `spec/history/onedrive-go-review-2026-10-31/throttling-research-2026-11-01.md`, in git
  history before commit cae38767.

The research behind the release ramp. The implemented policy is in
[graph-api-quirks.md](../reference/graph-api-quirks.md) (throttling) and
[sync-engine.md](../design/sync-engine.md) ("Release ramps and activation
retires admitted work"). What follows is the research those docs do not carry.

**Sources:** Microsoft Graph throttling and throttling-limits pages; "Avoid getting throttled or blocked in SharePoint Online"; OneDrive scan guidance; JSON batching; `createUploadSession`; The msgraph-sdk-design RetryHandler spec and kiota-http-go's retry handler; rclone's pacer and OneDrive backend; abraunegg/onedrive's source and issues #815, #1304 and #3862; Theory: Jacobson 1988, Chiu & Jain 1989, RFC 5681, Brooker's "Exponential Backoff and Jitter", the Google SRE book's "Handling Overload".

**Requests made while throttled count against the limits.**
- Graph, SharePoint and the scan guidance all say so.
- The scan guidance tells sync engines to pause all requests during a 429/503 wait, especially in multi-threaded clients, because extra calls extend the penalty.
- Persistent offenders get a lasting 503 block.

**Retry-After is present on files 429/503 answers.** Only OneNote resources omit it.
- Observed values run from 3 s to 3,515 s. The 3,515 s value came from a personal account after about 12 `createLink` calls.
- Absent the header, Microsoft says to use exponential backoff.
- Upload-session guidance: exponential backoff for 5xx on fragments; for other errors, limit the attempts instead.

**RateLimit-\* headers are not supported.** The SharePoint page dropped them in its 2026-08 revision. For consumer OneDrive, nothing documents them either way.

**Published limits (business/SharePoint).** Microsoft says these "may change at any time".
- Per user: 3,000 requests per 5 minutes (about 10/s), 50 GB/h ingress, 100 GB/h egress.
- Resource units per request: 1 for a single-item get, a delta with a token, or a download; 2 for listing children or any create, update, delete or upload; 5 for anything touching permissions, including `$expand=permissions`.
- Per app per tenant:
  - 1,250 to 6,250 RU per minute, scaling with licences;
  - 1.2M to 6M RU per 24 h;
  - 400 GB/h ingress and egress.
- Per tenant: 18,750 to 93,750 RU per 5 minutes.
- Global: 130,000 requests per 10 s per app.
- Estimate: divide an RU limit by 2 to get requests. For the smallest tenant that is about 625 requests/min, about 10/s.
- Consumer OneDrive publishes no numbers.

**Upload fragments.**
- Fragments go to the `uploadUrl` host with no Authorization header.
- They are sent in order, each a multiple of 320 KiB and under 60 MiB; 5–10 MiB is recommended.
- Whether each fragment PUT is metered as a request is undocumented (unconfirmed). The byte limits certainly apply.
- Fragments cannot be batched.

**JSON batching.**
- Up to 20 requests per batch.
- Each sub-request is throttled on its own, while the batch itself answers 200.
- Each sub-request's response carries an `x-ms-resource-unit` header.
- A sub-request may depend on one other request only.
- No batch body size limit is documented.
- The client does not batch today.

**Traffic decoration.** "Well-decorated traffic will be prioritized." The format is `ISV|Company|App/Version` ([design/graph-client.md](../design/graph-client.md) carries the client's value).

**Prior art.** No client persists throttle state across a restart.
- **rclone:** one pacer per remote spaces every request start.
  - The gap is set exactly to Retry-After, doubles on errors without the header (capped at 2 s), and decays x3/4 per success down to 10 ms.
  - That is multiplicative increase and decrease on rate. The ramp after a wait sums to about 4x Retry-After.
  - Concurrency stays fixed by flags.
  - `--tpslimit` is an optional process-wide token bucket.
- **abraunegg:** per-request sleeps with no shared state.
  - 120 s when the header is missing, 30 s for 5xx, up to about a year of retries, no jitter.
  - The 8–16 thread cap is the real limiter, so its approach does not carry over to thousands of admitted items.
- **Graph SDK (Go):**
  - 3 retries by default (10 at most), 3 s doubling plus up to 1 s of jitter, a 180 s cumulative cap.
  - The design spec says 10 retries and a quadratic interval: spec and code disagree.
  - It is a retry primitive, not a load controller: nothing stops new requests during the wait.

**Theory, and how the release ramp maps to it.**
- Retiring admitted work when a throttle activates is the circuit breaker's open state and the conservation principle. No prior-art client does it.
- One probe after the wait is the half-open trial.
- Doubling re-admission is slow start. Pure doubling overshoots by up to 2x on each cycle, and every overshoot costs a full Retry-After. That is why the ramp keeps a threshold at half the batch that drew the 429 and grows additively above it (RFC 5681).
- AIMD (additive increase, multiplicative decrease) converges to a fair share; multiplicative increase oscillates (Chiu & Jain).
- Jitter belongs on computed backoff and on spreading a re-admitted batch, never on the server-given wait (Brooker).

**Not adopted** ([#1077](https://github.com/tonimelisma/onedrive-go/issues/1077)):
- Google SRE adaptive throttling: track requests against accepts per drive over 2 minutes, and lower the ceiling when 429s rise while no scope is blocked (K = 2).
- A per-drive token bucket that caps the steady rate independently of worker count.
- Running the client through Microsoft Dev Proxy's `microsoft-graph-rate-limiting` preset, which fakes 429/Retry-After on real URLs with no account.
