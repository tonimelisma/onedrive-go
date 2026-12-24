package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Remote twins are OneDrive siblings that OneDrive keeps as distinct items
// but that this client stores under one path, because stored paths are NFC
// and OneDrive does not compose every canonically equivalent spelling: live
// probe L-33 created U+FB2A next to U+05E9 U+05C1, and U+1F71 next to U+03AC,
// as two items each. remote_state keys rows by path, so the second item hit
// "UNIQUE constraint failed: remote_state.path" and the failed write stopped
// the whole drive on every retry.
//
// The first item to hold a path keeps it. Every other twin is stored under a
// shadow path below it, P + "/:twin:" + itemID, a segment no real stored name
// can contain (':' is forbidden in OneDrive names, and local names with ':'
// are rejected before upload), and so is its subtree. NUL would be the
// obvious marker, but SQLite's length() and substr(), which a subtree
// re-path uses, stop at a NUL in TEXT. A remote_name_twin issue at P blocks
// remote truth for P and everything below it (domain_truth_status.go), so neither
// twin syncs, nothing under them is planned, and a baselined holder keeps its
// baseline. When the holder is deleted or moves away, the lowest-ID twin is
// promoted to P and syncs normally on the next pass; when a twin is renamed to
// a distinct name, its row simply moves there. The issue set is recomputed
// from the shadow rows at the end of every observation commit.

// remoteTwinShadowMarker starts the stored segment of a shadowed twin.
const remoteTwinShadowMarker = ":twin:"

// sqlListRemoteTwinShadows lists the shadowed twins. Its condition is the
// one of the partial index idx_remote_state_twin_shadows, literal included,
// so SQLite reads the index: every observation commit runs it, and a scan of
// remote_state made each window cost more the more the drive held.
const sqlListRemoteTwinShadows = `SELECT path, '' FROM remote_state WHERE instr(path, '/` + remoteTwinShadowMarker + `') > 0`

func remoteTwinShadowPath(holderPath, itemID string) string {
	return holderPath + "/" + remoteTwinShadowMarker + itemID
}

// remoteTwinShadowParent returns the holder path a shadow path hangs from, or
// "" when p is not inside a shadowed twin.
func remoteTwinShadowParent(p string) string {
	idx := strings.Index(p, "/"+remoteTwinShadowMarker)
	if idx < 0 {
		return ""
	}

	return p[:idx]
}

// remoteStateHolderTx returns the item ID that holds exactly path, or "".
func remoteStateHolderTx(ctx context.Context, tx sqlTxRunner, p string) (string, error) {
	var itemID string
	err := tx.QueryRowContext(ctx, `SELECT item_id FROM remote_state WHERE path = ?`, p).Scan(&itemID)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return "", nil
	case err != nil:
		return "", fmt.Errorf("syncstore: looking up the remote item at %s: %w", p, err)
	default:
		return itemID, nil
	}
}

// windowMissesADeleteTx reports whether an item of the window ended up aside
// because another one holds its path that the window says nothing about.
// OneDrive holds one item of a name in a folder, so that one is gone, unless
// OneDrive tells apart two spellings this computer stores as one. It went into
// a folder never synced here that was then deleted: the folder's tombstone
// means nothing to this client, and delta never reports what the folder held.
// It reads the applied window, so a holder that left with a folder above it no
// longer holds the path.
func windowMissesADeleteTx(ctx context.Context, tx sqlTxRunner, events []syncdomain.ObservedItem) (bool, error) {
	if len(events) == 0 {
		return false, nil
	}
	reported := make(map[string]struct{}, len(events))
	for i := range events {
		reported[events[i].ItemID] = struct{}{}
	}
	shadowRows, err := queryRemoteStatePairsTx(ctx, tx, sqlListRemoteTwinShadows)
	if err != nil {
		return false, fmt.Errorf("syncstore: listing remote twins: %w", err)
	}
	for _, row := range shadowRows {
		holderPath := remoteTwinShadowParent(row[0])
		itemID := strings.TrimPrefix(row[0], remoteTwinShadowPath(holderPath, ""))
		if _, inWindow := reported[itemID]; !inWindow {
			continue
		}
		holder, err := remoteStateHolderTx(ctx, tx, holderPath)
		if err != nil {
			return false, err
		}
		if _, inWindow := reported[holder]; !inWindow {
			return true, nil
		}
	}

	return false, nil
}

// reconcileRemoteTwinIssuesTx makes the remote_name_twin issues exactly the
// holder paths that currently have shadowed twins.
func (s *SyncStore) reconcileRemoteTwinIssuesTx(ctx context.Context, tx sqlTxRunner) error {
	shadowRows, err := queryRemoteStatePairsTx(ctx, tx, sqlListRemoteTwinShadows)
	if err != nil {
		return fmt.Errorf("syncstore: listing remote twins: %w", err)
	}

	desired := make(map[string]struct{})
	for _, row := range shadowRows {
		if holder := remoteTwinShadowParent(row[0]); holder != "" {
			desired[holder] = struct{}{}
		}
	}

	issueRows, err := queryRemoteStatePairsTx(ctx, tx,
		`SELECT path, '' FROM observation_issues WHERE issue_type = ?`, string(syncdomain.IssueRemoteNameTwin))
	if err != nil {
		return fmt.Errorf("syncstore: listing remote twin issues: %w", err)
	}
	var stale []managedObservationIssueKey
	for _, row := range issueRows {
		if _, ok := desired[row[0]]; ok {
			delete(desired, row[0])
			continue
		}
		stale = append(stale, managedObservationIssueKey{path: row[0], issueType: syncdomain.IssueRemoteNameTwin})
	}

	if err := deleteObservationIssuesTx(ctx, tx, stale); err != nil {
		return err
	}

	upserts := make([]syncdomain.ObservationIssue, 0, len(desired))
	for p := range desired {
		upserts = append(upserts, syncdomain.ObservationIssue{Path: p, IssueType: syncdomain.IssueRemoteNameTwin})
	}
	sort.Slice(upserts, func(i, j int) bool { return upserts[i].Path < upserts[j].Path })

	return s.upsertObservationIssuesTx(ctx, tx, upserts)
}

// queryRemoteStatePairsTx runs a two-column TEXT query and returns its rows.
func queryRemoteStatePairsTx(ctx context.Context, tx sqlTxRunner, query string, args ...any) (_ [][2]string, err error) {
	rows, err := tx.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query: %w", err)
	}
	defer func() {
		if closeErr := rows.Close(); err == nil && closeErr != nil {
			err = fmt.Errorf("close rows: %w", closeErr)
		}
	}()

	var out [][2]string
	for rows.Next() {
		var row [2]string
		if scanErr := rows.Scan(&row[0], &row[1]); scanErr != nil {
			return nil, fmt.Errorf("scan: %w", scanErr)
		}
		out = append(out, row)
	}
	if rowsErr := rows.Err(); rowsErr != nil {
		return nil, fmt.Errorf("iterate: %w", rowsErr)
	}

	return out, nil
}
