package syncstore

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// storedWait is how the wait for next is stored at now: when the last try was,
// and how long after it the next one is due. A time that is over waits for
// nothing, and so does work without a time of its own (a zero next).
func storedWait(next int64, now time.Time) (last, wait int64) {
	if !syncdomain.StoredTimeIsSet(next) {
		return 0, 0
	}
	last = min(next, syncdomain.StoredTimeNano(now))

	return last, next - last
}

// storedTry is the time a stored last try stands for, zero for never.
func storedTry(last int64) time.Time {
	if !syncdomain.StoredTimeIsSet(last) {
		return time.Time{}
	}

	return time.Unix(0, last).UTC()
}

// TakeFutureTriesAsNow makes the last try of every retry, all waiting work and
// every block scope that now has not reached yet one of now. It was recorded while the clock was
// ahead, and would keep its work waiting until that date comes, or behind all other
// work that waits for the same scope.
func (s *SyncStore) TakeFutureTriesAsNow(ctx context.Context, now time.Time) error {
	for table, take := range map[string]string{
		"retry_work":   `UPDATE retry_work SET last_try_at = ?1 WHERE last_try_at > ?1`,
		"waiting_work": `UPDATE waiting_work SET last_try_at = ?1 WHERE last_try_at > ?1`,
		"block_scopes": `UPDATE block_scopes SET last_try_at = ?1 WHERE last_try_at > ?1`,
	} {
		result, err := s.db.ExecContext(ctx, take, syncdomain.StoredTimeNano(now))
		if err != nil {
			return fmt.Errorf("syncstore: taking future tries of %s as now: %w", table, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return fmt.Errorf("syncstore: counting future tries of %s: %w", table, err)
		}
		if changed > 0 {
			s.logger.Info("The clock was set back; what waited for a later time starts its wait now",
				slog.String("table", table), slog.Int64("rows", changed))
		}
	}

	return nil
}
