package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const (
	// sqlInsertRetryWork takes the item last, in a store by item alone.
	sqlInsertRetryWork = `INSERT INTO retry_work
		(path, old_path, action_type, scope_key, blocked, attempt_count, next_retry_at, condition_type, blocked_scope_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`
	sqlInsertRetryWorkOfItem = `INSERT INTO retry_work
		(path, old_path, action_type, scope_key, blocked, attempt_count, next_retry_at, condition_type, blocked_scope_key, item)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	sqlSelectRetryWorkCols  = `path, old_path, action_type, scope_key, blocked, attempt_count, next_retry_at, condition_type`
	sqlListRetryWorkBlocked = `SELECT ` + sqlSelectRetryWorkCols + `, 0
		FROM retry_work
		WHERE blocked = 1
		ORDER BY scope_key, path, old_path, action_type`
	// sqlListRetryWorkRetrying is the one definition of what status counts as
	// "Retrying": timed retries of transient failures from the third attempt.
	// The count is the rows it lists (DriveStatusSnapshot.RetryingItems). Work
	// a user-clearable condition refused is listed under that condition
	// instead (sqlListRetryWorkActionable).
	sqlListRetryWorkRetrying = `SELECT ` + sqlSelectRetryWorkCols + `, 0
		FROM retry_work
		WHERE blocked = 0 AND attempt_count >= 3 AND condition_type = ''
		ORDER BY path, old_path, action_type`
	// sqlListRetryWorkActionable lists the work a condition only the user can
	// clear refused, from its first attempt: status shows it under that
	// condition's issue the way it shows the scanner's own findings.
	sqlListRetryWorkActionable = `SELECT ` + sqlSelectRetryWorkCols + `, 0
		FROM retry_work
		WHERE blocked = 0 AND condition_type <> ''
		ORDER BY condition_type, path, old_path, action_type`
)

// itemColumn reads the item of a row, which only a store by item has: status,
// which shows paths, does without it.
func itemColumn(byItem bool) string {
	if byItem {
		return `item`
	}

	return `0`
}

// selectRetryWork reads rows as scanRetryWorkRow takes them.
func selectRetryWork(byItem bool) string {
	return `SELECT ` + sqlSelectRetryWorkCols + `, ` + itemColumn(byItem) + ` FROM retry_work`
}

// upsertRetryWorkTx replaces the row of the same work.
func upsertRetryWorkTx(ctx context.Context, runner sqlTxRunner, row *syncdomain.RetryWorkRow) error {
	if row == nil {
		return errors.New("syncstore: upserting retry_work: nil row")
	}
	// Never write what scanRetryWorkRow would refuse to read.
	if row.ConditionType != "" && !row.ConditionType.IsMember() {
		return fmt.Errorf("syncstore: upserting retry_work for %s: unknown condition type %q", row.Path, row.ConditionType)
	}

	if err := deleteRetryWorkByWorkTx(ctx, runner, row.WorkKey()); err != nil {
		return err
	}
	insert, args := sqlInsertRetryWork, []any{
		row.Path, row.OldPath, row.ActionType.String(), row.ScopeKey.String(), row.Blocked,
		row.AttemptCount, row.NextRetryAt, string(row.ConditionType), blockedScopeKeyColumn(row),
	}
	if row.Item != 0 {
		insert, args = sqlInsertRetryWorkOfItem, append(args, row.Item)
	}
	if _, err := runner.ExecContext(ctx, insert, args...); err != nil {
		return fmt.Errorf("syncstore: upserting retry_work for %s: %w", row.Path, err)
	}

	return nil
}

// blockedScopeKeyColumn is the value of retry_work.blocked_scope_key for row:
// its scope when it is blocked under a scope kept in block_scopes, which the
// key then references, and NULL otherwise. A row blocked under a read
// boundary has no block_scopes row to reference (observation owns that
// boundary), so it stays blocked with no key.
func blockedScopeKeyColumn(row *syncdomain.RetryWorkRow) sql.NullString {
	if !row.Blocked || !row.ScopeKey.PersistsInBlockScopes() {
		return sql.NullString{}
	}

	return sql.NullString{String: row.ScopeKey.String(), Valid: true}
}

// whereRetryWork is the condition that finds work's row, and its arguments.
func whereRetryWork(work syncdomain.RetryWorkKey) (where string, args []any) {
	if work.Item != 0 {
		return ` WHERE item = ? AND action_type = ?`, []any{work.Item, work.ActionType.String()}
	}

	return ` WHERE path = ? AND old_path = ? AND action_type = ?`, []any{work.Path, work.OldPath, work.ActionType.String()}
}

func deleteRetryWorkByWorkTx(ctx context.Context, runner sqlTxRunner, work syncdomain.RetryWorkKey) error {
	where, args := whereRetryWork(work)
	if _, err := runner.ExecContext(ctx, `DELETE FROM retry_work`+where, args...); err != nil {
		return fmt.Errorf("syncstore: deleting retry_work for %s: %w", work.Path, err)
	}

	return nil
}

// deleteBlockedRetryWorkByScopeTx deletes the rows blocked under scopeKey
// and returns their keys. It reads only those rows, so a row stored under
// another scope never takes part.
func deleteBlockedRetryWorkByScopeTx(
	ctx context.Context, runner sqlTxRunner, byItem bool, scopeKey string,
) ([]syncdomain.RetryWorkKey, error) {
	rows, err := runner.QueryContext(ctx, selectRetryWork(byItem)+`
		WHERE scope_key = ? AND blocked = 1
		ORDER BY path, old_path, action_type`, scopeKey)
	if err != nil {
		return nil, fmt.Errorf("syncstore: listing blocked retry_work for scope %s: %w", scopeKey, err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err
	blocked, err := scanRetryWorkRows(rows)
	if err != nil {
		return nil, fmt.Errorf("syncstore: reading blocked retry_work for scope %s: %w", scopeKey, err)
	}
	deleted := make([]syncdomain.RetryWorkKey, 0, len(blocked))
	for i := range blocked {
		deleted = append(deleted, blocked[i].WorkKey())
	}
	if _, err := runner.ExecContext(ctx,
		`DELETE FROM retry_work WHERE scope_key = ? AND blocked = 1`, scopeKey,
	); err != nil {
		return nil, fmt.Errorf("syncstore: deleting blocked retry_work for scope %s: %w", scopeKey, err)
	}

	return deleted, nil
}

// markRetryWorkReadyTx makes the named rows, blocked under scopeKey, ready
// at nowNano: one ramp batch of a scope release (R-6.8.24). A key that is not
// blocked under the scope any more is left alone. It returns the rows it
// made ready, as they are afterwards.
func markRetryWorkReadyTx(
	ctx context.Context,
	runner sqlTxRunner,
	scopeKey string,
	work []syncdomain.RetryWorkKey,
	nowNano int64,
) ([]syncdomain.RetryWorkRow, error) {
	var released []syncdomain.RetryWorkRow
	for i := range work {
		where, args := whereRetryWork(work[i])
		result, err := runner.ExecContext(ctx,
			`UPDATE retry_work SET blocked = 0, next_retry_at = ?, blocked_scope_key = NULL`+where+` AND scope_key = ? AND blocked = 1`,
			append(append([]any{nowNano}, args...), scopeKey)...,
		)
		if err != nil {
			return nil, fmt.Errorf("syncstore: setting retry_work ready for %s under %s: %w", work[i].Path, scopeKey, err)
		}
		changed, err := result.RowsAffected()
		if err != nil {
			return nil, fmt.Errorf("syncstore: counting retry_work set ready for %s: %w", work[i].Path, err)
		}
		if changed == 0 {
			continue
		}
		row, found, err := loadRetryWorkByWorkTx(ctx, runner, work[i])
		if err != nil {
			return nil, err
		}
		if found {
			released = append(released, *row)
		}
	}

	return released, nil
}

// ReleaseOrphanBlockedRetryWork makes every blocked row that references no
// block_scopes row ready at now, and returns how many it released. Such a
// row has nothing that will trial or release it (R-2.10.33). A row blocked
// under a scope kept in block_scopes references its scope row through
// blocked_scope_key, which the database holds to an existing row, so only
// the rows blocked under a read boundary are left for this to release; the
// startup normalization calls it after it has discarded empty scopes.
func (s *SyncStore) ReleaseOrphanBlockedRetryWork(ctx context.Context, now time.Time) (int, error) {
	result, err := s.db.ExecContext(ctx,
		`UPDATE retry_work
		SET blocked = 0, next_retry_at = ?
		WHERE blocked = 1 AND blocked_scope_key IS NULL`,
		syncdomain.StoredTimeNano(now),
	)
	if err != nil {
		return 0, fmt.Errorf("syncstore: releasing blocked retry_work without a scope: %w", err)
	}
	released, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("syncstore: counting released retry_work: %w", err)
	}

	return int(released), nil
}

func countBlockedRetryWorkForScopeTx(ctx context.Context, runner sqlTxRunner, scopeKey string) (int, error) {
	var count int
	if err := runner.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM retry_work WHERE scope_key = ? AND blocked = 1`, scopeKey,
	).Scan(&count); err != nil {
		return 0, fmt.Errorf("syncstore: counting blocked retry_work for %s: %w", scopeKey, err)
	}

	return count, nil
}

func (s *SyncStore) RecordRetryWorkFailure(
	ctx context.Context,
	failure *syncdomain.RetryWorkFailure,
	delayFn func(int) time.Duration,
) (row *syncdomain.RetryWorkRow, err error) {
	if failure == nil {
		return nil, errors.New("syncstore: record retry_work failure: nil failure")
	}
	if failure.Work.Path == "" {
		return nil, errors.New("syncstore: record retry_work failure: missing path")
	}
	if _, valueErr := failure.Work.ActionType.Value(); valueErr != nil {
		return nil, fmt.Errorf("syncstore: record retry_work failure for %s: invalid action type: %w", failure.Work.Path, valueErr)
	}
	tx, err := beginPerfTx(ctx, s.db)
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

	row = &syncdomain.RetryWorkRow{
		Item:          failure.Work.Item,
		Path:          failure.Work.Path,
		OldPath:       failure.Work.OldPath,
		ActionType:    failure.Work.ActionType,
		ScopeKey:      failure.ScopeKey,
		AttemptCount:  1,
		ConditionType: failure.ConditionType,
	}
	if found && existing != nil {
		row.AttemptCount = existing.AttemptCount + 1
	}
	row.NextRetryAt = syncdomain.StoredTimeNano(s.nowFunc().Add(delayFn(row.AttemptCount - 1)))

	if err := upsertRetryWorkTx(ctx, tx, row); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("syncstore: committing retry_work failure for %s: %w", failure.Work.Path, err)
	}
	s.logger.Debug("retry_work row saved", retryWorkAttrs(row)...)

	return row, nil
}

// RecordBlockedRetryWork records work blocked under scopeKey, one more
// attempt than its row had. When activates is not nil it is the block scope
// row the failure activates (or re-activates), written in the same
// transaction before the blocked row that references it, so neither is ever
// stored without the other. When it is nil, a scope kept in block_scopes must
// already have its row: the database refuses a blocked row that references
// a missing one.
func (s *SyncStore) RecordBlockedRetryWork(
	ctx context.Context,
	work syncdomain.RetryWorkKey,
	scopeKey syncdomain.ScopeKey,
	activates *syncdomain.BlockScope,
) (row *syncdomain.RetryWorkRow, err error) {
	if work.Path == "" {
		return nil, errors.New("syncstore: record blocked retry_work: missing path")
	}
	if _, valueErr := work.ActionType.Value(); valueErr != nil {
		return nil, fmt.Errorf("syncstore: record blocked retry_work for %s: invalid action type: %w", work.Path, valueErr)
	}
	if scopeKey.IsZero() {
		return nil, fmt.Errorf("syncstore: record blocked retry_work for %s: missing scope key", work.Path)
	}
	if activates != nil && activates.Key != scopeKey {
		return nil, fmt.Errorf("syncstore: record blocked retry_work for %s under %s: activates scope %s",
			work.Path, scopeKey.String(), activates.Key.String())
	}

	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("syncstore: beginning blocked retry_work transaction for %s: %w", work.Path, err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, fmt.Sprintf("syncstore: rollback blocked retry_work transaction for %s", work.Path))
	}()

	if activates != nil {
		if scopeErr := upsertBlockScopeWithRunner(ctx, tx, activates); scopeErr != nil {
			return nil, scopeErr
		}
	}

	existing, found, err := loadRetryWorkByWorkTx(ctx, tx, work)
	if err != nil {
		return nil, err
	}

	row = &syncdomain.RetryWorkRow{
		Item:         work.Item,
		Path:         work.Path,
		OldPath:      work.OldPath,
		ActionType:   work.ActionType,
		ScopeKey:     scopeKey,
		Blocked:      true,
		AttemptCount: 1,
	}
	if found && existing != nil {
		row.AttemptCount = existing.AttemptCount + 1
	}

	if err := upsertRetryWorkTx(ctx, tx, row); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("syncstore: committing blocked retry_work for %s: %w", work.Path, err)
	}
	s.logger.Debug("retry_work row saved", retryWorkAttrs(row)...)
	if activates != nil {
		s.logger.Debug("block scope saved", blockScopeAttrs(activates)...)
	}

	return row, nil
}

// retryWorkAttrs are the log attributes of a stored retry_work row: when it
// is due, or the scope that has to end before it is.
func retryWorkAttrs(row *syncdomain.RetryWorkRow) []any {
	attrs := []any{
		slog.String("path", row.Path),
		slog.String("action_type", row.ActionType.String()),
		slog.Int("attempt_count", row.AttemptCount),
		slog.Bool("blocked", row.Blocked),
	}
	if row.OldPath != "" {
		attrs = append(attrs, slog.String("old_path", row.OldPath))
	}
	if !row.ScopeKey.IsZero() {
		attrs = append(attrs, slog.String("scope_key", row.ScopeKey.String()))
	}
	if row.ConditionType != "" {
		attrs = append(attrs, slog.String("condition_type", string(row.ConditionType)))
	}
	if !row.Blocked {
		attrs = append(attrs, storedTimeAttr("next_retry_at", row.NextRetryAt))
	}

	return attrs
}

func loadRetryWorkByWorkTx(
	ctx context.Context,
	runner sqlTxRunner,
	work syncdomain.RetryWorkKey,
) (*syncdomain.RetryWorkRow, bool, error) {
	row := &syncdomain.RetryWorkRow{}
	where, args := whereRetryWork(work)
	scanErr := scanRetryWorkRow(runner.QueryRowContext(ctx, selectRetryWork(work.Item != 0)+where, args...), row)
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
	work syncdomain.RetryWorkKey,
) (row *syncdomain.RetryWorkRow, found bool, err error) {
	tx, err := beginPerfTx(ctx, s.db)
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

// ClearBlockedRetryWork deletes work's row when it is blocked under
// scopeKey, and reports whether it deleted one.
func (s *SyncStore) ClearBlockedRetryWork(
	ctx context.Context,
	work syncdomain.RetryWorkKey,
	scopeKey syncdomain.ScopeKey,
) (cleared bool, err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return false, fmt.Errorf("syncstore: begin clear blocked retry_work tx for %s: %w", work.Path, err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, fmt.Sprintf("syncstore: rollback clear blocked retry_work tx for %s", work.Path))
	}()

	where, args := whereRetryWork(work)
	result, execErr := tx.ExecContext(ctx,
		`DELETE FROM retry_work`+where+` AND scope_key = ? AND blocked = 1`, append(args, scopeKey.String())...)
	if execErr != nil {
		return false, fmt.Errorf("syncstore: deleting blocked retry_work for %s: %w", work.Path, execErr)
	}
	deleted, countErr := result.RowsAffected()
	if countErr != nil {
		return false, fmt.Errorf("syncstore: counting deleted blocked retry_work for %s: %w", work.Path, countErr)
	}

	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("syncstore: commit clear blocked retry_work for %s: %w", work.Path, err)
	}

	if deleted > 0 {
		s.logger.Debug("blocked retry_work row deleted",
			slog.String("path", work.Path),
			slog.String("action_type", work.ActionType.String()),
			slog.String("scope_key", scopeKey.String()),
		)
	}

	return deleted > 0, nil
}

func (s *SyncStore) ListRetryWork(ctx context.Context) ([]syncdomain.RetryWorkRow, error) {
	return listRetryWork(ctx, s.db, s.ByItem())
}

func listRetryWork(ctx context.Context, runner sqlTxRunner, byItem bool) ([]syncdomain.RetryWorkRow, error) {
	rows, err := runner.QueryContext(ctx, selectRetryWork(byItem)+` ORDER BY path, old_path, action_type`)
	if err != nil {
		return nil, fmt.Errorf("syncstore: querying retry_work: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	return scanRetryWorkRows(rows)
}

func queryBlockedRetryWorkRowsWithRunner(
	ctx context.Context,
	runner sqlTxRunner,
) ([]syncdomain.RetryWorkRow, error) {
	rows, err := runner.QueryContext(ctx, sqlListRetryWorkBlocked)
	if err != nil {
		return nil, fmt.Errorf("query blocked retry_work rows: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	return scanRetryWorkRows(rows)
}

// queryActionableRetryWorkRowsWithRunner lists the work a condition only the
// user can clear refused (R-2.10.71), for status to show under that condition.
func queryActionableRetryWorkRowsWithRunner(
	ctx context.Context,
	runner sqlTxRunner,
) ([]syncdomain.RetryWorkRow, error) {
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
) ([]syncdomain.RetryWorkRow, error) {
	rows, err := runner.QueryContext(ctx, sqlListRetryWorkRetrying)
	if err != nil {
		return nil, fmt.Errorf("query retrying retry_work rows: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	return scanRetryWorkRows(rows)
}

func (s *SyncStore) ListBlockedRetryWork(ctx context.Context) ([]syncdomain.RetryWorkRow, error) {
	rows, err := s.db.QueryContext(ctx, sqlListRetryWorkBlocked)
	if err != nil {
		return nil, fmt.Errorf("syncstore: querying blocked retry_work rows: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	return scanRetryWorkRows(rows)
}

// PruneRetryWorkToCurrentActions deletes every retry_work row whose work is
// not in work, in one transaction: a failure part way leaves every row. A row
// of an item that is elsewhere by now follows it. It returns the keys it
// deleted and those it moved, as they were, once committed, so the caller can
// end what the work held outside the store for its path (an upload's session).
func (s *SyncStore) PruneRetryWorkToCurrentActions(
	ctx context.Context,
	work []syncdomain.RetryWorkKey,
) (pruned []syncdomain.RetryWorkKey, err error) {
	keep := make(map[syncdomain.RetryWorkID]syncdomain.RetryWorkKey, len(work))
	for i := range work {
		keep[work[i].ID()] = work[i]
	}

	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("syncstore: beginning retry_work prune: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback retry_work prune")
	}()

	rows, err := listRetryWork(ctx, tx, s.ByItem())
	if err != nil {
		return nil, err
	}
	moved := 0
	for i := range rows {
		key := rows[i].WorkKey()
		current, planned := keep[key.ID()]
		if planned && current == key {
			continue
		}
		if planned {
			rows[i].Path, rows[i].OldPath = current.Path, current.OldPath
			err = upsertRetryWorkTx(ctx, tx, &rows[i])
			moved++
		} else {
			err = deleteRetryWorkByWorkTx(ctx, tx, key)
		}
		if err != nil {
			return nil, err
		}
		pruned = append(pruned, key)
	}

	if err = tx.Commit(); err != nil {
		return nil, fmt.Errorf("syncstore: committing retry_work prune: %w", err)
	}

	if deleted := len(pruned) - moved; deleted > 0 {
		s.logger.Debug("retry_work pruned: the current plan has no such work",
			slog.Int("deleted", deleted),
			slog.Int("kept", len(rows)-deleted),
			slog.String("first_path", pruned[0].Path),
		)
	}
	if moved > 0 {
		s.logger.Debug("retry_work moved with its items", slog.Int("moved", moved))
	}

	return pruned, nil
}

type retryWorkScanner interface {
	Scan(dest ...any) error
}

func scanRetryWorkRow(scanner retryWorkScanner, row *syncdomain.RetryWorkRow) error {
	var scopeKey, conditionType string
	if err := scanner.Scan(
		&row.Path,
		&row.OldPath,
		&row.ActionType,
		&scopeKey,
		&row.Blocked,
		&row.AttemptCount,
		&row.NextRetryAt,
		&conditionType,
		&row.Item,
	); err != nil {
		return fmt.Errorf("syncstore: scanning retry_work row: %w", err)
	}

	row.ScopeKey = syncdomain.ParseScopeKey(scopeKey)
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

func scanRetryWorkRows(rows *sql.Rows) ([]syncdomain.RetryWorkRow, error) {
	var result []syncdomain.RetryWorkRow
	for rows.Next() {
		var row syncdomain.RetryWorkRow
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

func RetryConditionTypeForRow(row *syncdomain.RetryWorkRow) syncdomain.IssueType {
	if row.ScopeKey.IsZero() {
		return ""
	}

	return row.ScopeKey.ConditionType()
}
