# 0008. No compatibility requirement before the first users

- Status: accepted
- Date: 2026-11-28
- Recorded from: CLAUDE.md, Product invariants

## Context and problem

The app has no users yet. Keeping old config keys, token layouts, state schemas, flags or output formats working costs code, tests and design freedom, and the old shapes are often the ones a better design replaces.

## Decision drivers

- freedom to replace a wrong structure
- no dead code paths
- a single current shape for every file and API

## Considered options

### No compatibility anywhere; change shapes when a better design needs it

- Good: the code holds one shape of everything
- Bad: anyone running an old build must reset or re-login
- Failure modes: a developer's old state store is refused; R-2.5.5 tells them how to reset

### Keep migrations and shims from the start

- Good: smooth upgrades
- Bad: shims accumulate before anyone benefits
- Failure modes: two code paths, one of them untested

## Decision

Config, token and state files, CLI flags, output and internal APIs change whenever a better design needs it, with no shims, as CLAUDE.md, Product invariants, states.

## Consequences

A structural change migrates its callers in the same PR. Store-generation markers make an incompatible store fail loudly instead of being misread (R-2.5.6).

## Confirmation

Review rule in CLAUDE.md (Engineering philosophy). `TestRemovedConfigAndRoadmapTermsAbsentFromRepo` keeps removed config terms from coming back.

## Retirement proof

The first release that real users depend on: from then, a compatibility policy replaces this ADR.

## Reversal plan

Write a compatibility policy (what is kept, for how long, with migrations) and supersede this ADR.
