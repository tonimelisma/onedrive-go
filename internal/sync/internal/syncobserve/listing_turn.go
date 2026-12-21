package syncobserve

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ListingTurn lets one goroutine of a watch at a time list what is on
// OneDrive. The poll and the periodic full check each list from their own
// goroutine, and the loop saves a listing when it arrives: of two that
// overlapped, the older could be saved last. The poll's change-list position is
// past the newer one, so OneDrive would never report again what the older one
// undid. A turn therefore lasts from before the first page until the loop has
// saved the listing.
type ListingTurn struct {
	taken  chan struct{}
	clock  syncdomain.SyncClock
	logger *slog.Logger
}

// NewListingTurn creates a turn nobody holds.
func NewListingTurn(clock syncdomain.SyncClock, logger *slog.Logger) *ListingTurn {
	if clock == nil {
		clock = syncdomain.RealClock{}
	}

	return &ListingTurn{taken: make(chan struct{}, 1), clock: clock, logger: logger}
}

// Take waits until no other goroutine holds the turn, and takes it. It fails
// only when ctx ends first.
func (t *ListingTurn) Take(ctx context.Context) error {
	select {
	case t.taken <- struct{}{}:
		return nil
	default:
	}

	start := t.clock.Now()
	select {
	case t.taken <- struct{}{}:
		t.logger.Debug("waited for another check of OneDrive to be saved",
			slog.Duration("waited", t.clock.Now().Sub(start).Round(time.Millisecond)))
		return nil
	case <-ctx.Done():
		return fmt.Errorf("wait for another check of OneDrive: %w", ctx.Err())
	}
}

// Give hands the turn back. Only its holder may call it.
func (t *ListingTurn) Give() {
	<-t.taken
}
