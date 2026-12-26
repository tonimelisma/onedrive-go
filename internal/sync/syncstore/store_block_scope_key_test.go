package syncstore

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// foreignKeyViolationsForTest is what PRAGMA foreign_key_check reports for
// the store: one "table -> parent" line per row that references a missing
// parent row.
func foreignKeyViolationsForTest(t *testing.T, store *SyncStore) []string {
	t.Helper()

	rows, err := store.db.QueryContext(t.Context(), `PRAGMA foreign_key_check`)
	require.NoError(t, err)
	defer func() { assert.NoError(t, rows.Close()) }()

	var violations []string
	for rows.Next() {
		var table, parent string
		var rowID sql.NullInt64
		var fkID int
		require.NoError(t, rows.Scan(&table, &rowID, &parent, &fkID))
		violations = append(violations, table+" -> "+parent)
	}
	require.NoError(t, rows.Err())

	return violations
}

func listRetryWorkForTest(t *testing.T, store *SyncStore) []RetryWorkRow {
	t.Helper()

	rows, err := store.ListRetryWork(t.Context())
	require.NoError(t, err)

	return rows
}

func testServiceScopeForTest(store *SyncStore) *syncdomain.BlockScope {
	return syncfixture.TestBlockScope(syncdomain.SKService(), time.Minute, store.nowFunc().Add(time.Minute))
}

// Validates: R-2.10.33
func TestWaitingWorkSchema_RowsReferenceTheirScopeRow(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()

	var foreignKeys int
	require.NoError(t, store.db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys))
	assert.Equal(t, 1, foreignKeys, "every pooled connection enforces foreign keys")

	rows, err := store.db.QueryContext(ctx, `SELECT "table", "from", "to" FROM pragma_foreign_key_list('waiting_work')`)
	require.NoError(t, err)
	defer func() { assert.NoError(t, rows.Close()) }()
	var keys []string
	for rows.Next() {
		var parent, from, to string
		require.NoError(t, rows.Scan(&parent, &from, &to))
		keys = append(keys, from+" -> "+parent+"."+to)
	}
	require.NoError(t, rows.Err())
	assert.Equal(t, []string{"scope_key -> block_scopes.scope_key"}, keys)
}

// Scopes and what waits for them are saved together or not at all, whatever the
// database refuses: work under a scope that is not saved, a read boundary, which
// is observation's and has no trial that could end it, or work of no item.
//
// Validates: R-2.10.33
func TestSaveScopes_SavesAllOrNothing(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	service, quota := testServiceScopeForTest(store), *testServiceScopeForTest(store)
	quota.Key = syncdomain.SKQuotaOwn()
	boundary := quota
	boundary.Key = syncdomain.SKPermRemoteRead("docs")
	first := WaitingWork{RetryWork: testRetryWork("a.txt", "", "make on OneDrive"), ScopeKey: service.Key}
	require.NoError(t, store.SaveScopes(ctx, []syncdomain.BlockScope{*service}, []WaitingWork{first}))

	other := testRetryWork("b.txt", "", "make on OneDrive")
	for name, save := range map[string]func() error{
		"a scope that is not saved": func() error {
			return store.SaveScopes(ctx, []syncdomain.BlockScope{quota}, []WaitingWork{{RetryWork: other, ScopeKey: syncdomain.SKDiskLocal()}})
		},
		"a scope that ends while work waits for it": func() error {
			return store.SaveScopes(ctx, []syncdomain.BlockScope{quota}, nil)
		},
		"a read boundary": func() error {
			return store.SaveScopes(ctx, []syncdomain.BlockScope{quota, boundary}, nil)
		},
		"work of no item": func() error {
			return store.SaveScopes(ctx, []syncdomain.BlockScope{quota}, []WaitingWork{
				{RetryWork: RetryWorkForTest(0, "make on OneDrive", "nobody.txt", ""), ScopeKey: quota.Key},
			})
		},
	} {
		require.Error(t, save(), name)
		blocks, err := store.ListBlockScopes(ctx)
		require.NoError(t, err)
		require.Len(t, blocks, 1, name)
		assert.Equal(t, service.Key, blocks[0].Key, name)
		waiting, err := store.ListWaitingWork(ctx)
		require.NoError(t, err)
		assert.Equal(t, []WaitingWork{first}, waiting, name)
	}
	assert.Empty(t, foreignKeyViolationsForTest(t, store))
}

// Validates: R-2.5.6
func TestRetryWorkSchema_ChecksRefuseTheStatesTheEngineUsedToAssert(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	ctx := t.Context()
	require.NoError(t, store.UpsertBlockScopeForTest(ctx, testServiceScopeForTest(store)))
	service := syncdomain.SKService().String()

	tables := []struct {
		insert string
		valid  []any // of path, then what the table has besides
		bad    map[string][]any
	}{
		{
			insert: `INSERT INTO retry_work (item, path, side, kind, attempt_count, last_try_at) VALUES (?, ?, 1, 'make', ?, ?)`,
			valid:  []any{"ok.txt", 1, 5},
			bad: map[string][]any{
				"empty path": {"", 1, 5}, "no attempt": {"a.txt", 0, 5}, "not due at any time": {"a.txt", 1, 0},
			},
		},
		{
			insert: `INSERT INTO waiting_work (item, path, side, kind, scope_key) VALUES (?, ?, 1, 'make', ?)`,
			valid:  []any{"ok.txt", service},
			bad: map[string][]any{
				"empty path": {"", service}, "no scope": {"a.txt", nil}, "no scope's name": {"a.txt", ""},
				"a scope with no row": {"a.txt", syncdomain.SKQuotaOwn().String()},
			},
		},
	}
	for _, table := range tables {
		insert := func(sql string, item any, args []any) error {
			if _, err := store.db.ExecContext(ctx, sql, append([]any{item}, args...)...); err != nil {
				return fmt.Errorf("insert: %w", err)
			}
			return nil
		}
		for name, args := range table.bad {
			require.Error(t, insert(table.insert, 7, args), name)
		}
		for _, item := range []any{nil, 0, -1} {
			require.Error(t, insert(table.insert, item, table.valid), "work of no item: %v", item)
		}
		for _, task := range []string{"2, 'make'", "0, 'rename'"} {
			require.Error(t, insert(strings.Replace(table.insert, "1, 'make'", task, 1), 7, table.valid), "work no step does: %s", task)
		}
		require.NoError(t, insert(table.insert, 7, table.valid), "the valid row the cases vary")
		require.Error(t, insert(table.insert, 7, table.valid), "one row for one kind of work on an item")
	}

	_, err := store.db.ExecContext(ctx,
		`INSERT INTO block_scopes (scope_key, trial_interval, last_try_at) VALUES ('', 1, 1)`)
	require.Error(t, err, "a scope row needs a key")
}
