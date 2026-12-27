package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ErrHeldDeletesChanged is a confirmation that names a held set other than
// the one held now: a delete was held, or released, after the user was shown
// the set. Nothing is confirmed; the user looks at the set again (R-6.2.17).
var ErrHeldDeletesChanged = errors.New("the held deletes changed since they were shown")

// ErrNoHeldDeletes is a confirmation that reached a drive holding no deletes.
var ErrNoHeldDeletes = errors.New("no deletes are held for confirmation")

// ErrConfirmationNotTaken is a confirmation no running watch of the engine
// took before its context ended: the engine is not watching, or its watch is
// not running steadily yet (bootstrap, drain). Nothing was confirmed.
var ErrConfirmationNotTaken = errors.New("the running sync did not take the confirmation")

// heldDeleteConfirmRequest is one confirmation on its way to the watch loop,
// with the buffered channel the loop answers on.
type heldDeleteConfirmRequest struct {
	confirmation syncdomain.HeldDeleteConfirmation
	answer       chan error
}

// ConfirmHeldDeletes hands confirmation to the engine's running watch, on any
// goroutine, and waits for the watch loop's answer: nil once the loop has
// taken exactly the held set the confirmation names, which its next plan
// releases (and no other delete held since); ErrHeldDeletesChanged when the
// set held now is another one; ErrNoHeldDeletes when none is held; and
// ErrConfirmationNotTaken when no running watch took it before ctx ended.
func (e *Engine) ConfirmHeldDeletes(ctx context.Context, confirmation syncdomain.HeldDeleteConfirmation) error {
	request := heldDeleteConfirmRequest{confirmation: confirmation, answer: make(chan error, 1)}
	select {
	case e.heldDeleteConfirms <- request:
	case <-ctx.Done():
		return fmt.Errorf("sync: confirm held deletes: %w: %w", ErrConfirmationNotTaken, ctx.Err())
	}
	select {
	case err := <-request.answer:
		return err
	case <-ctx.Done():
		// The loop answers on a buffered channel, so it never blocks on a
		// caller that left; it took the confirmation, which stands.
		return fmt.Errorf("sync: confirm held deletes: waiting for the answer: %w", ctx.Err())
	}
}

// acceptHeldDeleteConfirmation checks confirmation against the held set the
// store records now and, when it names exactly that set, approves its deletes
// (approve). Any other set is refused, so a delete held after the user looked is
// judged by the hold again rather than confirmed unseen.
func (flow *engineFlow) acceptHeldDeleteConfirmation(
	ctx context.Context,
	confirmation syncdomain.HeldDeleteConfirmation,
) error {
	held, err := flow.deps.store.ListHeldDeletes(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the held deletes to confirm: %w", err)
	}
	if len(held) == 0 || !confirmation.Matches(held) {
		flow.deps.logger.Debug("refused a confirmation of held deletes",
			slog.Int("shown", confirmation.Count), slog.Int("held", len(held)))
	}
	if len(held) == 0 {
		return ErrNoHeldDeletes
	}
	if !confirmation.Matches(held) {
		return fmt.Errorf("%w: %d were shown, %d are held now", ErrHeldDeletesChanged, confirmation.Count, len(held))
	}
	if err := flow.approve(ctx, held); err != nil {
		return err
	}
	flow.deps.logger.Info("held deletes confirmed; the next pass applies them",
		slog.Int("count", len(held)),
		slog.String("held_set", confirmation.String()),
	)

	return nil
}

// approve lets the deletes go that the user confirmed. Each stays confirmed until it is
// done or no longer wanted (Decision.Approved), or the run ends. What went before them
// on their sides has been looked at with them, so it no longer counts for the hold.
func (flow *engineFlow) approve(ctx context.Context, held []syncdomain.HeldDelete) error {
	if err := flow.deps.store.ClearDeleteLedger(ctx, heldDeleteSides(held)); err != nil {
		return fmt.Errorf("sync: clearing the confirmed sides of the delete ledger: %w", err)
	}
	flow.markApproved(held)

	return nil
}

func (flow *engineFlow) markApproved(held []syncdomain.HeldDelete) {
	for i := range held {
		flow.approved[syncdecide.ItemDelete{ID: held[i].ItemID, From: decideSide(held[i].Side)}] = true
	}
}

// approveRecorded is a one-shot sync's --confirm-deletes: it confirms the recorded held
// set. A dry run changes nothing in the store.
func (flow *engineFlow) approveRecorded(ctx context.Context, opts RunOptions) error {
	if !opts.ConfirmDeletes {
		return nil
	}
	held, err := flow.deps.store.ListHeldDeletes(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the held deletes to confirm: %w", err)
	}
	flow.deps.logger.Debug("--confirm-deletes approves the held deletes", slog.Int("count", len(held)))
	if opts.DryRun {
		flow.markApproved(held)

		return nil
	}

	return flow.approve(ctx, held)
}

// handleHeldDeleteConfirm answers one confirmation on the watch loop and, when
// it was taken, asks for the replan that releases the confirmed set.
func (rt *engineFlow) handleHeldDeleteConfirm(ctx context.Context, request heldDeleteConfirmRequest) {
	err := rt.acceptHeldDeleteConfirmation(ctx, request.confirmation)
	if err == nil && rt.resources.dirtyBuf != nil {
		rt.resources.dirtyBuf.MarkDirty()
	}
	request.answer <- err
}
