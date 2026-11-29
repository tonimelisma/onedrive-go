# 0018. driveid is a leaf; drive and token resolution belong to config

- Status: accepted
- Date: 2026-11-28
- Recorded from: [drive-identity.md](../design/drive-identity.md)

## Context and problem

Drive identifiers are parsed and formatted everywhere, while deciding which token a shared drive uses means scanning every configured drive. Mixing the two would pull config into every package that names a drive ([drive-identity.md](../design/drive-identity.md), Rationale).

## Decision drivers

- a dependency-free identifier type
- one owner for business logic about drives
- one name per drive

## Considered options

### `driveid` stdlib-only value logic; resolution in `config`; display names replace aliases

- Good: any package can use IDs; resolution has one owner
- Bad: callers must ask config for resolution
- Failure modes: none specific

### Resolution inside `driveid`

- Good: one import
- Bad: a leaf that depends on config
- Failure modes: import cycles

## Decision

`driveid` stays a stdlib-only leaf for parsing, construction and formatting. Token and drive-ID resolution is config-owned, backed by the catalog. Display names replace aliases: one field, one purpose.

## Consequences

SharePoint libraries keep their own drive ID in the catalog. Filters are scoped per drive.

## Confirmation

depguard rules in `.golangci.yml`; [drive-identity.md](../design/drive-identity.md) Verified By.

## Retirement proof

None expected.

## Reversal plan

Not intended.
