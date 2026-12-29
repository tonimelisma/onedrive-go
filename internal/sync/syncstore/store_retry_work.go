package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	sqlInsertRetryWork = `INSERT INTO retry_work
		(item, path, old_path, side, kind, attempt_count, last_try_at, wait, condition_type)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	sqlSelectRetryWorkCols = `path, old_path, side, kind, attempt_count, last_try_at, wait, condition_type, item`
	// sqlListRetryWorkRetrying is the one definition of what status counts as
	// "Retrying": timed retries of transient failures from the third attempt.
	// The count is the rows it lists (DriveStatusSnapshot.RetryingItems). Work
	// a user-clearable condition refused is listed under that condition
	// instead (sqlListRetryWorkActionable), and work that waits for a block
	// scope under that scope (sqlNotWaiting).
	sqlListRetryWorkRetrying = `SELECT ` + sqlSelectRetryWorkCols + `
		FROM retry_work
		WHERE attempt_count >= 3 AND condition_type = '' AND ` + sqlNotWaiting + `
		ORDER BY path, old_path, side, kind`
	// sqlListRetryWorkActionable lists the work a condition only the user can
	// clear refused, from its first attempt: status shows it under that
	// condition's issue the way it shows the scanner's own findings.
	sqlListRetryWorkActionable = `SELECT ` + sqlSelectRetryWorkCols + `
		FROM retry_work
		WHERE condition_type <> '' AND ` + sqlNotWaiting + `
		ORDER BY condition_type, path, old_path, side, kind`
	// sqlNotWaiting leaves out the retry_work rows whose work waits for a block
	// scope, which status names instead.
	sqlNotWaiting = `NOT EXISTS (SELECT 1 FROM waiting_work w
		WHERE w.item = retry_work.item AND w.side = retry_work.side AND w.kind = retry_work.kind)`
)

// upsertRetryWorkTx replaces the row of the same work, whose last try was now, and
// says so in row.
func upsertRetryWorkTx(ctx context.Context, runner sqlTxRunner, row *RetryWorkRow, now time.Time) error {
	if row == nil {
		return errors.New("syncstore: upserting retry_work: nil row")
	}
	if row.Item <= 0 {
		return fmt.Errorf("syncstore: upserting retry_work for %s: the work names no item", row.Path)
	}
	// Never write what scanRetryWorkRow would refuse to read.
	if row.ConditionType != "" && !row.ConditionType.IsMember() {
		return fmt.Errorf("syncstore: upserting retry_work for %s: unknown condition type %q", row.Path, row.ConditionType)
	}

	if err := deleteRetryWorkByWorkTx(ctx, runner, row.RetryWork); err != nil {
		return err
	}
	last, wait := storedWait(row.NextRetryAt, now)
	if _, err := runner.ExecContext(ctx, sqlInsertRetryWork,
		int64(row.Item), row.Path, row.OldPath, int64(row.Side), string(row.Kind),
		row.AttemptCount, last, wait, string(row.ConditionType),
	); err != nil {
		return fmt.Errorf("syncstore: upserting retry_work for %s: %w", row.Path, err)
	}
	row.LastTry = storedTry(last)

	return nil
}

// sqlWhereRetryWork finds the row of one work, by its task (retryWorkKeyArgs).
const sqlWhereRetryWork = ` WHERE item = ? AND side = ? AND kind = ?`

func retryWorkKeyArgs(task syncdecide.Task) []any {
	return []any{int64(task.Item), int64(task.Side), string(task.Kind)}
}

func deleteRetryWorkByWorkTx(ctx context.Context, runner sqlTxRunner, work RetryWork) error {
	if _, err := runner.ExecContext(ctx, `DELETE FROM retry_work`+sqlWhereRetryWork, retryWorkKeyArgs(work.Task)...); err != nil {
		return fmt.Errorf("syncstore: deleting retry_work for %s: %w", work.Path, err)
	}

	return nil
}

func (s *SyncStore) RecordRetryWorkFailure(
	ctx context.Context,
	failure *RetryWorkFailure,
	delayFn func(int) time.Duration,
) (row *RetryWorkRow, err error) {
	if failure == nil {
		return nil, errors.New("syncstore: record retry_work failure: nil failure")
	}
	if failure.Work.Path == "" {
		return nil, errors.New("syncstore: record retry_work failure: missing path")
	}
	tx, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		return nil, fmt.Errorf("syncstore: beginning retry_work failure transaction for %s: %w", failure.Work.Path, err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, fmt.Sprintf("syncstore: rollback retry_work failure transaction for %s", failure.Work.Path))
	}()

	existing, found, err := loadRetryWorkByWorkTx(ctx, tx, failure.Work)
	if err != nil {
		return nil, err
	}

	row = &RetryWorkRow{
		RetryWork:     failure.Work,
		AttemptCount:  1,
		ConditionType: failure.ConditionType,
	}
	if found && existing.ConditionType == row.ConditionType { // a count belongs to what holds the work up
		row.AttemptCount = existing.AttemptCount + 1
	}
	row.NextRetryAt = syncdomain.StoredTimeNano(s.nowFunc().Add(delayFn(row.AttemptCount - 1)))

	if err := upsertRetryWorkTx(ctx, tx, row, s.nowFunc()); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("syncstore: committing retry_work failure for %s: %w", failure.Work.Path, err)
	}
	s.logger.Debug("retry_work row saved", retryWorkAttrs(row)...)

	return row, nil
}

// retryWorkAttrs are the log attributes of a stored retry_work row.
func retryWorkAttrs(row *RetryWorkRow) []any {
	attrs := []any{
		slog.String("path", row.Path),
		slog.String("step", row.String()),
		slog.Int("attempt_count", row.AttemptCount),
		storedTimeAttr("next_retry_at", row.NextRetryAt),
	}
	if row.OldPath != "" {
		attrs = append(attrs, slog.String("old_path", row.OldPath))
	}
	if row.ConditionType != "" {
		attrs = append(attrs, slog.String("condition_type", string(row.ConditionType)))
	}

	return attrs
}

func loadRetryWorkByWorkTx(
	ctx context.Context,
	runner sqlTxRunner,
	work RetryWork,
) (*RetryWorkRow, bool, error) {
	row := &RetryWorkRow{}
	scanErr := scanRetryWorkRow(runner.QueryRowContext(ctx,
		`SELECT `+sqlSelectRetryWorkCols+` FROM retry_work`+sqlWhereRetryWork, retryWorkKeyArgs(work.Task)...), row)
	switch {
	case scanErr == nil:
		return row, true, nil
	case errors.Is(scanErr, sql.ErrNoRows):
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("syncstore: loading retry_work for %s: %w", work.Path, scanErr)
	}
}

func (s *SyncStore) ResolveRetryWork(
	ctx context.Context,
	work RetryWork,
) (row *RetryWorkRow, found bool, err error) {
	tx, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		return nil, false, fmt.Errorf("syncstore: beginning resolve retry_work for %s: %w", work.Path, err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, fmt.Sprintf("syncstore: rollback resolve retry_work for %s", work.Path))
	}()

	row, found, err = loadRetryWorkByWorkTx(ctx, tx, work)
	if err != nil {
		return nil, false, err
	}
	if deleteErr := deleteRetryWorkByWorkTx(ctx, tx, work); deleteErr != nil {
		return nil, false, deleteErr
	}

	if err = tx.Commit(); err != nil {
		return nil, false, fmt.Errorf("syncstore: committing retry_work resolution for %s: %w", work.Path, err)
	}

	return row, found, nil
}

func (s *SyncStore) ListRetryWork(ctx context.Context) ([]RetryWorkRow, error) {
	return listRetryWork(ctx, s.db)
}

func listRetryWork(ctx context.Context, runner sqlTxRunner) ([]RetryWorkRow, error) {
	rows, err := runner.QueryContext(ctx, `SELECT `+sqlSelectRetryWorkCols+` FROM retry_work ORDER BY path, old_path, side, kind`)
	if err != nil {
		return nil, fmt.Errorf("syncstore: querying retry_work: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	return scanRetryWorkRows(rows)
}

// queryActionableRetryWorkRowsWithRunner lists the work a condition only the
// user can clear refused (R-2.10.71), for status to show under that condition.
func queryActionableRetryWorkRowsWithRunner(
	ctx context.Context,
	runner sqlTxRunner,
) ([]RetryWorkRow, error) {
	rows, err := runner.QueryContext(ctx, sqlListRetryWorkActionable)
	if err != nil {
		return nil, fmt.Errorf("query actionable retry_work rows: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	return scanRetryWorkRows(rows)
}

func queryRetryingRetryWorkRowsWithRunner(
	ctx context.Context,
	runner sqlTxRunner,
) ([]RetryWorkRow, error) {
	rows, err := runner.QueryContext(ctx, sqlListRetryWorkRetrying)
	if err != nil {
		return nil, fmt.Errorf("query retrying retry_work rows: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	return scanRetryWorkRows(rows)
}

// PruneRetryWorkToCurrentActions deletes every retry_work and waiting_work row
// whose work is not in work, in one transaction: a failure part way leaves every
// row. A row of an item that is elsewhere by now follows it. It returns the keys
// it deleted and those it moved, as they were, once committed, so the caller can
// end what the work held outside the store for its path (an upload's session).
func (s *SyncStore) PruneRetryWorkToCurrentActions(
	ctx context.Context,
	work []RetryWork,
) (pruned []RetryWork, err error) {
	keep := make(map[syncdecide.Task]RetryWork, len(work))
	for _, w := range slices.Backward(work) { // so that the first of a key names it
		keep[w.Task] = w
	}

	tx, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		return nil, fmt.Errorf("syncstore: beginning retry_work prune: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback retry_work prune")
	}()

	for _, table := range []string{"retry_work", "waiting_work"} {
		keys, listErr := listWorkKeys(ctx, tx, table)
		if listErr != nil {
			return nil, listErr
		}
		before := len(pruned)
		moved := 0
		for _, key := range keys {
			current, planned := keep[key.Task]
			if planned && current == key {
				continue
			}
			change, args := `DELETE FROM `+table, []any(nil)
			if planned {
				change, args = `UPDATE `+table+` SET path = ?, old_path = ?`, []any{current.Path, current.OldPath}
				moved++
			}
			if _, err = tx.ExecContext(ctx, change+sqlWhereRetryWork, append(args, retryWorkKeyArgs(key.Task)...)...); err != nil {
				return nil, fmt.Errorf("syncstore: pruning %s of %s: %w", table, key.Path, err)
			}
			pruned = append(pruned, key)
		}
		if changed := len(pruned) - before; changed > 0 {
			s.logger.Debug("saved work matched to the current plan",
				slog.String("table", table),
				slog.Int("deleted", changed-moved),
				slog.Int("moved", moved),
				slog.Int("rows", len(keys)),
				slog.String("first_path", pruned[before].Path),
			)
		}
	}

	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("syncstore: committing retry_work prune: %w", err)
	}

	return pruned, nil
}

// ListSavedWork lists the work a run has yet to finish, once for each table
// that has it: what failed and what waits for a block scope.
func (s *SyncStore) ListSavedWork(ctx context.Context) ([]RetryWork, error) {
	failed, err := listWorkKeys(ctx, s.db, "retry_work")
	if err != nil {
		return nil, err
	}
	waiting, err := listWorkKeys(ctx, s.db, "waiting_work")

	return append(failed, waiting...), err
}

// listWorkKeys lists what the rows of a table keyed by work are about.
func listWorkKeys(ctx context.Context, runner sqlTxRunner, table string) (keys []RetryWork, err error) {
	rows, err := runner.QueryContext(ctx, `SELECT item, side, kind, path, old_path FROM `+table+` ORDER BY path, old_path, side, kind`)
	if err != nil {
		return nil, fmt.Errorf("syncstore: querying %s: %w", table, err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err
	for rows.Next() {
		var key RetryWork
		if err := rows.Scan(&key.Item, &key.Side, &key.Kind, &key.Path, &key.OldPath); err != nil {
			return nil, fmt.Errorf("syncstore: scanning %s: %w", table, err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: reading %s: %w", table, err)
	}

	return keys, nil
}

type retryWorkScanner interface {
	Scan(dest ...any) error
}

func scanRetryWorkRow(scanner retryWorkScanner, row *RetryWorkRow) error {
	var conditionType string
	var last, wait int64
	if err := scanner.Scan(
		&row.Path,
		&row.OldPath,
		&row.Side,
		&row.Kind,
		&row.AttemptCount,
		&last,
		&wait,
		&conditionType,
		&row.Item,
	); err != nil {
		return fmt.Errorf("syncstore: scanning retry_work row: %w", err)
	}

	row.NextRetryAt, row.LastTry = last+wait, storedTry(last)
	// An empty condition_type is a transient failure; any other value must be
	// a member (ParseIssueType).
	if conditionType != "" {
		parsed, err := syncdomain.ParseIssueType(conditionType)
		if err != nil {
			return fmt.Errorf("syncstore: scanning retry_work row %s: %w", row.Path, err)
		}
		row.ConditionType = parsed
	}

	return nil
}

func scanRetryWorkRows(rows *sql.Rows) ([]RetryWorkRow, error) {
	var result []RetryWorkRow
	for rows.Next() {
		var row RetryWorkRow
		if err := scanRetryWorkRow(rows, &row); err != nil {
			return nil, fmt.Errorf("syncstore: scanning retry_work row: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: iterating retry_work rows: %w", err)
	}

	return result, nil
}
