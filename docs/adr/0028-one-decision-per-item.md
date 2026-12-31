# 0028. One decision per item, from what each side last held

- Status: accepted
- Date: 2026-12-24

## Context and problem

A sync has to know that the file it sees under a new name is the one it synced under the old one, on either side, also when both sides changed. A planner that compares paths ([0011](0011-sqlite-diff-go-decides.md), [0012](0012-path-keyed-planner.md)) knows an item by the thing a move changes, and plans a whole pass at once, so every move has to be ordered against every other and against what lies in moved folders. Of its 9,112 lines, 5,271 ordered moves and 1,098 built dependencies; 31 of the 127 fixes between 10 November and 23 December 2026 changed it, and its cost reached the store and the executor. The requirements behind it are R-2.17.1 to R-2.17.13 and R-6.2.1 to R-6.2.6.

## Decision drivers

- nothing is lost, whatever is moved, edited or interrupted ([0002](0002-never-lose-user-data.md))
- moves on both sides, swaps and cycles end in one pass, in an order nobody has to work out by hand
- a fix is a rule, not another case
- the store stays a cache of what was agreed and seen ([0006](0006-state-db-is-a-cache.md))
- R-2.17.1: a file number alone never proves that a file is the same

## Considered options

### Path-keyed planner with a dependency graph over the whole pass

- Good: long proven; an item is found by a plain lookup
- Bad: moves are composed case by case in SQL and Go, and what depends on a move waits for the next pass
- Failure modes: a missed composition becomes a delete and a create, or work that every pass puts off

### A number for every item, one decision worked out on each look

- Good: a move is a changed place, a rename of a folder changes one row, and what to do follows from three facts an item has: what each side last held and what both agreed on; steps run as soon as what they wait for has ended
- Bad: the store has to remember what each side last held, and a step begun but not recorded has to be written down first
- Failure modes: an item not recognised becomes a delete and a new item, with its content kept; a step cut short leaves a note that the next look reads

### The same, with the decision stored

- Good: a run cut short goes on with the decision it had
- Bad: the store holds a plan, which can disagree with what the next look finds and has to be withdrawn when it does
- Failure modes: a stored decision that is no longer right deletes what the user has put back

## Decision

One item, one number, one decision, not stored. Every look names the items both sides hold (`Recognize`), decides where each belongs and with which content (`Decide`), and carries that out one step per item (`OpenWork`), free of side effects in `syncdecide` ([sync-decision.md](../design/sync-decision.md)). It wins because a move stops being a special case and because nothing has to be withdrawn: a file that comes back ends its delete by itself. What spoke against a planner by identity in 0012 is met: an item is recognised by the rules of R-2.17.1, never by its file number alone, and a pass loads the part of the drive that changed.

## Consequences

Folders are rows with a parent, so a path is worked out and never the key. Everything the store keeps about an item (retries, kept folders, notes of begun steps) is kept under its number; a held delete is kept under OneDrive's ID, which the user's confirmation is bound to. What a worker runs (`StepWork`) exists only for a step, and one without a step is an error. A decision has to be right from a part of the drive, so whoever reads the look has to pass what surrounds a change, and `Recognize` and `Decide` refuse a part that is too small. A store of an older generation is rebuilt.

## Confirmation

`TestDecide_Rules` and `TestDecide_WrittenCases`; the histories of `syncfixture.SyncHistories`, run against the decision (`TestHistories_EndAsTheyState`) and against the engine (`TestSyncHistories_EndAsTheyState`); `TestModel_RandomHistories`, whose new seeds the nightly `model-seeds` job plays (R-6.10.25); the engine's own model tests.

## Retirement proof

Histories that this design cannot end well by a general rule, and another design that ends them and passes the same model on the same seeds.

## Reversal plan

The store is rebuilt from both sides on a change of generation, so another planner needs no migration: it would replace `syncdecide` and the store's look, and take over the histories and the random model as its contract.
