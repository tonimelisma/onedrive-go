# 0020. Live tests run only in CI, with test accounts kept in Key Vault

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, Verification tiers and Maintainer setup; [system.md](../design/system.md)

## Context and problem

Live tests sign in to real OneDrive test accounts. Account names and tokens in the public repository, in GitHub variables or in a development container would leak them, and tests run from a developer's machine could touch real data ([system.md](../design/system.md), Verification Policy; R-6.10.27).

## Decision drivers

- no test account or drive ID in any public log or tracked file
- tokens kept fresh without a person
- no live call from a session

## Considered options

### CI-only live jobs in the `live` environment, reading test data from Key Vault over OIDC

- Good: keyless; masked; rotated tokens written back by CI
- Bad: the one-time bootstrap needs a maintainer with a browser
- Failure modes: an expired bootstrap, fixed by rerunning the maintainer setup

### Repository secrets and variables

- Good: simple
- Bad: variables print in public step logs
- Failure modes: a test account address in a public log

### Live tests from development machines

- Good: fast feedback
- Bad: credentials on many machines; real data at risk
- Failure modes: a test touching the wrong account

## Decision

Live tests run only in CI. The live jobs run in the `live` GitHub environment, the Entra app trusts only that environment's OIDC subject, and `scripts/ci-keyvault.sh` reads the test data from Key Vault and writes rotated tokens back. No session or container ever holds `.testdata`, a `.env` or a token file.

## Consequences

`TestE2E_TrackedFilesNameNoTestAccount` fails when a tracked file spells a configured account. A failing live test is diagnosed from CI logs and recorded in [live-incidents.md](../reference/live-incidents.md).

## Confirmation

Tests tagged `Validates: R-6.10.27` and `R-6.10.28`; `TestE2E_TrackedFilesNameNoTestAccount`; `TestReferenceDocsQuoteOnlyInventedIDs`.

## Retirement proof

A hosted test tenant that can be created and destroyed per run without stored credentials.

## Reversal plan

Move the bootstrap to the new mechanism and retire the Key Vault secrets; a CI workflow change.
