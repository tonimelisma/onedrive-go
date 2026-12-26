# 0017. Config is flat TOML, edited as text, strict about keys

- Status: accepted
- Date: 2026-11-28
- Recorded from: [config.md](../design/config.md)

## Context and problem

Users edit `config.toml` by hand and commands also change it (`drive add`, `pause`). TOML libraries drop comments on round-trip, nested sections are harder to edit, and a typo in a key silently changes behavior ([config.md](../design/config.md), Rationale).

## Decision drivers

- users keep their comments
- simple to read and edit
- no silent misconfiguration

## Considered options

### Flat TOML, drive sections only, line-based text edits, fatal unknown keys, global defaults with per-drive overrides

- Good: comments survive; typos fail with a suggestion
- Bad: a custom line editor to maintain
- Failure modes: an edit the line editor cannot place, refused with an error

### Library round-trip with nested sections

- Good: less code
- Bad: comments lost; deeper nesting
- Failure modes: a user's annotated config rewritten

## Decision

The config is flat TOML with drive sections as the only nesting; commands change it with line-based text edits; unknown keys are fatal with a "did you mean?"; global defaults apply with per-drive overrides. Account and drive inventory live in the managed `catalog.json`, not in the config.

## Consequences

Every new key is added to the Field Reference, which a test checks against the schema.

## Confirmation

Tests tagged `Validates: R-4.1.1`, `R-4.1.4`, `R-4.2.2` and `R-4.8.1`; `TestConfigDocs_NameExactlyTheKeysAndTheirDefaults`.

## Retirement proof

A config need flat TOML cannot express.

## Reversal plan

A new format plus a one-time conversion (allowed while ADR 0008 holds).
