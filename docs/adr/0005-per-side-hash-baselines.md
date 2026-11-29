# 0005. The baseline keeps a hash for each side

- Status: accepted
- Date: 2026-11-28
- Recorded from: [drive-transfers.md](../design/drive-transfers.md); [data-model.md](../design/data-model.md)

## Context and problem

SharePoint changes some files after upload (metadata enrichment), so the hash OneDrive reports differs from the bytes sent. With a single baseline hash every such file would look changed on one side and produce a false conflict on the next pass.

## Decision drivers

- no false conflicts from server-side enrichment
- a real difference outside that class is still caught

## Considered options

### Per-side hashes (`local_hash`, `remote_hash`) in the baseline

- Good: the planner compares each side with its own baseline; enrichment is handled natively
- Bad: two columns to keep consistent
- Failure modes: a misclassified difference recorded as enrichment; `verifyTransfer` accepts only the documented class

### One shared hash

- Good: simpler schema
- Bad: every enriched file becomes a perpetual conflict
- Failure modes: conflict copies the user never caused

## Decision

The baseline records a hash per side. Once `verifyTransfer` classifies a difference as enrichment, the planner compares new hashes with the correct side's baseline; a difference outside that class is not recorded at all.

## Consequences

Schema and planner code must always name the side of a hash. Upload verification is the single owner of the enrichment classification.

## Confirmation

Tests tagged `Validates: R-5.5.2`; [drive-transfers.md](../design/drive-transfers.md), "Rationale: Per-Side Hashes"; [data-model.md](../design/data-model.md), `baseline`.

## Retirement proof

OneDrive no longer altering files after upload on any drive type, shown by live probes.

## Reversal plan

Collapse the columns in a store-generation bump and drop the side from planner comparisons; a schema change plus planner tests.
