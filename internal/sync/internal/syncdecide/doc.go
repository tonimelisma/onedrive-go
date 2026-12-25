// Package syncdecide decides where every synced file and folder belongs and
// which step may run next.
//
// An Item is known by a number of its own, never by a path. The caller
// remembers for each what both sides last had in common and what each side
// last held. Recognize matches one reading of both sides (Look) with the
// remembered items, Decide works out where each belongs, and Work hands out
// the steps that are safe now. The package is deterministic: no I/O, no clock,
// no logging. docs/design/sync-decision.md states the rules.
package syncdecide
