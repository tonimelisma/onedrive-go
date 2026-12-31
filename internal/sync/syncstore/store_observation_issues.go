package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

const sqlSelectObservationIssueCols = `path, issue_type, scope_key, waits_for`

// ReconcileObservationFindings makes the stored issues of the batch's managed
// types match the batch, in a transaction of its own. A batch that reports an
// issue of a type it does not manage is refused before anything is written
// (buildObservationReconcilePlan).
func (s *SyncStore) ReconcileObservationFindings(
	ctx context.Context,
	batch *syncdomain.ObservationFindingsBatch,
) (err error) {
	tx, err := beginPerfTx(ctx, s.db, s.logger)
	if err != nil {
		return fmt.Errorf("syncstore: begin observation findings reconcile: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback observation findings reconcile")
	}()

	plan, err := s.reconcileObservationFindingsTx(ctx, tx, batch)
	if err != nil {
		return err
	}

	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: commit observation findings reconcile: %w", err)
	}

	if plan.changesIssues {
		s.logger.Debug("observation issues reconciled",
			slog.Int("reported", len(batch.Issues)),
			slog.Int("cleared", len(plan.cleared)),
		)
	}

	return nil
}

// reconcileObservationFindingsTx reconciles the batch inside tx and returns
// the plan it applied, which says whether the persisted issue set changed.
func (s *SyncStore) reconcileObservationFindingsTx(
	ctx context.Context,
	tx sqlTxRunner,
	batch *syncdomain.ObservationFindingsBatch,
) (observationReconcilePlan, error) {
	stored, err := queryObservationIssueRowsWithRunner(ctx, tx)
	if err != nil {
		return observationReconcilePlan{}, fmt.Errorf("syncstore: listing observation issues for observation reconcile: %w", err)
	}
	plan, err := buildObservationReconcilePlan(batch, stored)
	if err != nil {
		return observationReconcilePlan{}, err
	}
	if err := s.upsertObservationIssuesTx(ctx, tx, batch.Issues); err != nil {
		return observationReconcilePlan{}, err
	}

	return plan, deleteObservationIssuesTx(ctx, tx, plan.cleared)
}

func queryObservationIssueRowsWithRunner(
	ctx context.Context,
	runner sqlTxRunner,
) ([]syncdomain.ObservationIssueRow, error) {
	rows, err := runner.QueryContext(ctx,
		`SELECT `+sqlSelectObservationIssueCols+` FROM observation_issues
		ORDER BY path`)
	if err != nil {
		return nil, fmt.Errorf("query observation issues: %w", err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	return scanObservationIssueRows(rows)
}

func (s *SyncStore) ListObservationIssues(ctx context.Context) ([]syncdomain.ObservationIssueRow, error) {
	issues, err := queryObservationIssueRowsWithRunner(ctx, s.db)
	if err != nil {
		return nil, fmt.Errorf("syncstore: listing observation issues: %w", err)
	}

	return issues, nil
}

type observationIssueScanner interface {
	Scan(dest ...any) error
}

func (s *SyncStore) upsertObservationIssuesTx(
	ctx context.Context,
	tx sqlTxRunner,
	issues []syncdomain.ObservationIssue,
) error {
	state, err := readObservationStateFromTx(ctx, tx)
	if err != nil {
		return err
	}
	for i := range issues {
		if issues[i].DriveID.IsZero() {
			continue
		}
		if ensureErr := s.ensureContentDriveIDTx(ctx, tx, issues[i].DriveID, state); ensureErr != nil {
			return ensureErr
		}
		break
	}

	if len(issues) == 0 {
		return nil
	}

	stmt, err := tx.PrepareContext(ctx,
		`INSERT INTO observation_issues
			(path, issue_type, scope_key, waits_for)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(path) DO UPDATE SET
			issue_type = excluded.issue_type,
			scope_key = excluded.scope_key,
			waits_for = excluded.waits_for`)
	if err != nil {
		return fmt.Errorf("syncstore: prepare observation issue upsert: %w", err)
	}
	defer stmt.Close() //nolint:errcheck // statement handle release; the write itself is checked at Exec

	for i := range issues {
		issue := &issues[i]
		if issue.Path == "" {
			return errors.New("syncstore: upsert observation issue: missing path")
		}
		// Never write what scanObservationIssueRow would refuse to read.
		if !issue.IssueType.IsMember() {
			return fmt.Errorf("syncstore: upsert observation issue for %s: unknown issue type %q", issue.Path, issue.IssueType)
		}

		if _, execErr := stmt.ExecContext(ctx,
			issue.Path,
			string(issue.IssueType),
			issue.ScopeKey.String(),
			issue.WaitsFor,
		); execErr != nil {
			return fmt.Errorf("syncstore: upsert observation issue for %s: %w", issue.Path, execErr)
		}
	}

	return nil
}

func deleteObservationIssuesTx(ctx context.Context, tx sqlTxRunner, paths []string) error {
	for _, path := range paths {
		if _, err := tx.ExecContext(ctx, `DELETE FROM observation_issues WHERE path = ?`, path); err != nil {
			return fmt.Errorf("syncstore: deleting the observation issue at %s: %w", path, err)
		}
	}

	return nil
}

func scanObservationIssueRow(
	scanner observationIssueScanner,
	row *syncdomain.ObservationIssueRow,
) error {
	var issueType, scopeKey string
	if err := scanner.Scan(
		&row.Path,
		&issueType,
		&scopeKey,
		&row.WaitsFor,
	); err != nil {
		return fmt.Errorf("syncstore: scanning observation issue row: %w", err)
	}

	// An unknown issue type fails the read rather than reaching truth
	// availability, where no verdict for it exists (ParseIssueType).
	parsed, err := syncdomain.ParseIssueType(issueType)
	if err != nil {
		return fmt.Errorf("syncstore: scanning observation issue row %s: %w", row.Path, err)
	}

	row.IssueType = parsed
	row.ScopeKey = syncdomain.ParseScopeKey(scopeKey)
	return nil
}

func scanObservationIssueRows(rows *sql.Rows) ([]syncdomain.ObservationIssueRow, error) {
	var result []syncdomain.ObservationIssueRow

	for rows.Next() {
		var row syncdomain.ObservationIssueRow
		if err := scanObservationIssueRow(rows, &row); err != nil {
			return nil, fmt.Errorf("syncstore: scanning observation issue row: %w", err)
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: iterating observation issue rows: %w", err)
	}

	return result, nil
}
