// Package syncsched is the scheduler of one sync run: the actions of the
// plan taken up, which are queued and running, the slow start of a fresh plan, the
// work held for a retry or a block scope, the active block scopes and the
// sliding windows that detect them, and the admission decision that joins
// them. It is pure decisions and bookkeeping: no store, no timers, no
// channels, no goroutines and no locks. The engine's loop goroutine is its
// one caller and applies the effects (store writes, timers, dispatch).
// Of the other sync packages it imports syncdomain, and syncdecide and syncexec
// for the steps it is handed.
package syncsched
