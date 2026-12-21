# Requirements

Product vision: a fast, safe, well-tested CLI OneDrive client for Linux and macOS. Unix-style file operations plus robust bidirectional sync with conflict tracking. MIT licensed.

## Target Platforms

- **Linux** (primary): x86_64, ARM64. inotify for filesystem monitoring.
- **macOS** (primary): x86_64, ARM64 (Apple Silicon). kqueue for filesystem monitoring (through fsnotify, which has no FSEvents backend). kqueue holds an open file descriptor per watched directory and per file in it, so very large trees are bounded by the open-file limit.
- **FreeBSD** (best-effort): cross-compiled on every CI run so the claim cannot rot, but not otherwise tested.
- **Windows**: Explicit non-goal (Microsoft ships a native client).

## Non-Goals

1. Multi-cloud backends (OneDrive only)
2. GUI application (CLI tool; GUI frontends connect via control socket)
3. Client-side encryption (use rclone crypt, Cryptomator, or OS encryption)
4. Mobile platforms
5. Web UI / dashboard

## Capabilities

| ID | Capability | File | Status |
|----|------------|------|--------|
| R-1 | File Operations | [requirements-file-operations.md](requirements-file-operations.md) | verified |
| R-2 | Sync | [requirements-sync.md](requirements-sync.md) | verified (some status and retry-scope requirements still `designed`) |
| R-3 | Drive Management | [requirements-drive-management.md](requirements-drive-management.md) | verified (migration from other clients `future`) |
| R-4 | Configuration | [requirements-configuration.md](requirements-configuration.md) | verified (interactive setup and service management `future`) |
| R-5 | Transfers | [requirements-transfers.md](requirements-transfers.md) | verified |
| R-6 | Non-Functional | [requirements-non-functional.md](requirements-non-functional.md) | partial (performance targets not yet measured) |
| R-7 | Live Interfaces | [requirements-interfaces.md](requirements-interfaces.md) | planned |

The status column summarizes the requirement statuses inside each file; the
files are the source of truth.

## Status Legend

- `future` — not yet designed
- `planned` — vision only, no design doc addresses this yet
- `designed` — a design doc section specifies how it works
- `implemented` — code exists that implements the design
- `verified` — tests exist and pass that verify this requirement
- `cancelled` — requirement ID is retained for traceability, but the capability is no longer planned
- `target` — quantitative goal to be measured (performance benchmarks)

The status stands at the end of the requirement itself and nowhere else; design
docs name the IDs they implement, without a status (R-6.10.12).

Status promotion rules:

- Promote to `designed` only when a governing design doc names the requirement
  in `Implements:` and describes the behavior, owner, or constraint.
- Promote to `implemented` only when production code implements the designed
  behavior and the governing design doc points to the owning package, file
  family, or runtime boundary.
- Promote to `verified` only when checked-in tests, a verifier rule, or
  live/E2E evidence validates the requirement, and the evidence is named in the
  governing design doc's `Verified By` table or adjacent evidence text.
