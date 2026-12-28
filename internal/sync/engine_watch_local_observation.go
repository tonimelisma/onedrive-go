package sync

import (
	"context"
	"errors"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// handleLocalScan commits a full scan of the watch and marks the sync folder as
// changed when that asks for a plan. A plan that was put off because its own scan could
// not look is due now, whatever this one found.
func (rt *engineFlow) handleLocalScan(ctx context.Context, scan *syncobserve.ScanResult) error {
	changed, err := rt.applyLocalScan(ctx, scan)
	if err != nil {
		return err
	}
	rt.loop.changes.couldLook()
	if changed {
		rt.markReplanNeeded()
	}

	return nil
}

// applyLocalScan commits a watch-mode full scan exactly as the replan
// commits its own (commitLocalScan): rows, findings and crossed mounts in one
// transaction. It replans when the rows (R-2.8.17) or the persisted finding set
// changed, and a persistent finding every safety scan re-reports does not
// (R-2.8.21). The observer's mount flags are then set from what the store holds,
// so a disk mounted during the watch is recognized when it is unmounted.
func (rt *engineFlow) applyLocalScan(ctx context.Context, scan *syncobserve.ScanResult) (bool, error) {
	// A scan observed before a shutdown is still committed: detached from
	// the cancellation, under the stop's one deadline (runStoppedStoreAccess).
	// A commit that deadline cuts short is said once and costs nothing but
	// the scan: the next sync scans the tree again, so the watch ends as the
	// stop asked, not with a new error.
	var (
		result syncstore.LocalSnapshotCommitResult
		err    error
	)
	if ctx.Err() != nil {
		err = rt.runStoppedStoreAccess(ctx, func(commitCtx context.Context) error {
			var commitErr error
			result, commitErr = rt.commitLocalScan(commitCtx, scan)
			return commitErr
		})
		if errors.Is(err, syncdomain.ErrStoreAccessTimedOut) {
			rt.deps.logger.Warn("The stop's time ran out before the last local scan was recorded; the next sync scans again",
				slog.Int("rows", len(scan.Rows)),
				slog.Any("error", err),
			)
			return false, nil
		}
	} else {
		result, err = rt.commitLocalScan(ctx, scan)
	}
	if err != nil && isWatchShutdownError(ctx, err) {
		rt.deps.logger.Debug("local scan not saved: the sync is stopping", slog.Any("error", err))
		return false, nil
	}
	if err != nil {
		return false, err
	}
	rt.deps.perf.RecordLocalObservationFullSnapshotReplacement()
	rt.deps.logger.Debug("local scan saved",
		slog.String("run_id", rt.runID),
		slog.Int("rows", len(scan.Rows)),
		slog.Int("skipped", len(scan.Skipped)),
		slog.Bool("rows_changed", result.RowsChanged),
		slog.Bool("issues_changed", result.FindingsChanged),
	)
	if rt.resources.localObs != nil {
		rt.resources.localObs.ReplaceMountBoundaryFlags(result.MountBoundaries)
	}

	var shared placed
	if result.SharedFolders.ToPlace {
		if shared, err = rt.placeSharedFolders(ctx, scanned(&result.SharedFolders), true); err != nil {
			return false, err
		}
	}

	return result.RowsChanged || result.FindingsChanged || shared.asksForPlan(), nil
}
