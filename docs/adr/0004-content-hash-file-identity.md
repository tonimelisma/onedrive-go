# 0004. File identity is content, not timestamps

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, Product invariants; [drive-transfers.md](../design/drive-transfers.md)

## Context and problem

Timestamps change without content changing (`touch`, copies, restores) and stay the same when content changes (some editors, clock skew). OneDrive also changes some files after upload. Sync must decide "changed or not" correctly for millions of files without hashing every one every pass (R-2.2.1, R-2.2.2, R-2.2.4).

## Decision drivers

- correct change detection
- affordable scans of large trees
- agreement with what OneDrive itself reports

## Considered options

### Content hash (QuickXorHash, SHA-256 where OneDrive gives it) as truth, mtime as fast-path hint

- Good: correct; a metadata-only change transfers nothing
- Bad: hashing cost on a miss; the fast path needs a strict guard (size, mtime, ctime, filesystem identity)
- Failure modes: a fast-path guard that is too loose would miss an edit; R-2.2.4 bounds it

### mtime and size only

- Good: cheap
- Bad: misses same-size edits and invents changes on `touch`
- Failure modes: lost edits or needless transfers

## Decision

QuickXorHash and SHA-256 are the truth for file identity. A timestamp is only a fast-path hint that lets a scan skip hashing when size, full-precision mtime, ctime and filesystem identity all match the baseline.

## Consequences

Uploads and downloads are verified by hash (R-5.5.1, R-5.5.2). A separate pool of check workers hashes locally (R-5.1.2). Code must never decide on mtime alone.

## Confirmation

Tests tagged `Validates: R-2.2.1`, `R-2.2.2`, `R-2.2.3`, `R-2.2.4`, `R-5.5.1` and `R-5.5.2`; [drive-transfers.md](../design/drive-transfers.md).

## Retirement proof

OneDrive offering a cheaper verifiable change signal per item, measured to be complete.

## Reversal plan

Not intended. A new identity signal would sit beside the hash, never replace it, until proven equivalent.
