package sync

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// handleMaintenanceTick processes a periodic watch summary/maintenance tick.
func (rt *engineFlow) handleMaintenanceTick(ctx context.Context) {
	rt.logWatchSummary(ctx)
	rt.deps.emit(syncdomain.EngineDebugEvent{Type: engineDebugEventMaintenanceTickHandled})
}

// untilFullRefresh is how long from now the saved deadline of the next full
// check is away: zero once it has passed, when none is saved, or when it is
// further away than one is ever set: the clock has been set back since.
func untilFullRefresh(state *syncdomain.ObservationState, now time.Time) time.Duration {
	if !syncdomain.StoredTimeIsSet(state.NextFullRemoteRefreshAt) {
		return 0
	}

	until := time.Unix(0, state.NextFullRemoteRefreshAt).Sub(now)
	if until > syncdomain.FullRemoteRefreshInterval {
		return 0
	}

	return max(0, until)
}

func (flow *observation) shouldRunFullRemoteRefresh(ctx context.Context, requested bool) (bool, error) {
	if requested {
		flow.logFullRemoteRefreshDecision(true, "requested")
		return true, nil
	}

	state, err := flow.deps.store.ReadObservationState(ctx)
	if err != nil {
		return false, fmt.Errorf("sync: reading observation state for full remote refresh: %w", err)
	}
	if state.Cursor == "" {
		flow.logFullRemoteRefreshDecision(true, "no saved change-list position")
		return true, nil
	}
	if !syncdomain.StoredTimeIsSet(state.NextFullRemoteRefreshAt) {
		flow.logFullRemoteRefreshDecision(true, "no full check recorded")
		return true, nil
	}

	dueAt := time.Unix(0, state.NextFullRemoteRefreshAt)
	if untilFullRefresh(state, flow.deps.now()) > 0 {
		flow.logFullRemoteRefreshDecision(false, "not due", slog.Time("due_at", dueAt))
		return false, nil
	}
	flow.logFullRemoteRefreshDecision(true, "due", slog.Time("due_at", dueAt))

	return true, nil
}

func (flow *observation) logFullRemoteRefreshDecision(full bool, reason string, attrs ...any) {
	flow.deps.logger.Debug("chose between a full check of OneDrive and its change list",
		append([]any{slog.Bool("full_check", full), slog.String("reason", reason)}, attrs...)...)
}
