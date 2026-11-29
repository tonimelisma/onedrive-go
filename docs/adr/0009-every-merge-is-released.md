# 0009. Every merge to main is released by one attested workflow

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, Product invariants and Git, CI and PRs; [system.md](../design/system.md)

## Context and problem

Consumers verify downloaded binaries with build-provenance attestations, which name the workflow file and ref that built them. Manual tags or several release paths would make that identity ambiguous and let an unreviewed build be published (R-6.10.41).

## Decision drivers

- no manual release step
- one signing identity consumers can pin
- a release only from a commit CI passed

## Considered options

### Release on every green push to main from `.github/workflows/release.yml`

- Good: every merge reaches users; the identity is fixed
- Bad: the version is derived, not chosen
- Failure modes: a failed release run; a rerun finishes the release it started

### Manual tags

- Good: control over what ships
- Bad: human steps, tag pushes that bypass review
- Failure modes: an untested or unattested build published

## Decision

When the push-to-main CI run of a commit succeeds, `release.yml` on `refs/heads/main` tags it with the next patch of the series in `VERSION`, builds, smoke-tests and attests the binaries, publishes them with `SHA256SUMS`, and verifies them as a consumer does. Nothing else tags or releases.

## Consequences

The workflow's path and its `main` ref are the signing identity: neither changes without first moving every consumer's policy. A new series is a PR that edits `VERSION`.

## Confirmation

Tests tagged `Validates: R-6.10.41` (the version script and workflow checks) and the workflow's own consumer-side `gh attestation verify` step.

## Retirement proof

A distribution channel that needs a different signing identity, with every consumer's policy moved first.

## Reversal plan

Add the new workflow beside this one, move consumers, then retire this one; hours of work plus consumer coordination.
