package syncstore

import (
	"context"
	"log/slog"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// storeLogRecord is a record a store operation has to leave: its message and
// the attributes that say what changed.
type storeLogRecord struct {
	message string
	attrs   map[string]string
}

// newLoggedTestStore opens a store whose log starts empty at the first change
// a test makes.
func newLoggedTestStore(t *testing.T) (*SyncStore, *synctest.LogCapture) {
	t.Helper()

	store := newTestStore(t)
	capture, logger := synctest.NewLogCapture()
	store.logger = logger

	return store, capture
}

func requireStoreLogRecord(t *testing.T, capture *synctest.LogCapture, want storeLogRecord) {
	t.Helper()

	for _, record := range capture.Records() {
		if record.Message != want.message {
			continue
		}
		assert.Equal(t, slog.LevelDebug, record.Level, "%q", want.message)
		for key, value := range want.attrs {
			assert.Equal(t, value, record.Attrs[key], "%q attribute %s", want.message, key)
		}

		return
	}
	require.Failf(t, "missing log record", "no %q in %v", want.message, capture.Records())
}

// storeLogCase is one store operation and the records it leaves; quiet, run
// after it, is a repeat that changes nothing and leaves none.
type storeLogCase struct {
	name  string
	setup func(t *testing.T, store *SyncStore)
	act   func(ctx context.Context, store *SyncStore) error
	want  []storeLogRecord
	quiet func(ctx context.Context, store *SyncStore) error
}

func runStoreLogCases(t *testing.T, cases []storeLogCase) {
	t.Helper()

	for i := range cases {
		tc := &cases[i]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			store, capture := newLoggedTestStore(t)
			if tc.setup != nil {
				tc.setup(t, store)
			}
			require.NoError(t, tc.act(t.Context(), store))
			for _, want := range tc.want {
				requireStoreLogRecord(t, capture, want)
			}
			if tc.quiet != nil {
				before := len(capture.Records())
				require.NoError(t, tc.quiet(t.Context(), store))
				assert.Len(t, capture.Records(), before, "a transaction that changed nothing leaves no record")
			}
		})
	}
}

// Every committed change of the retry and scope tables says what it changed.
//
// Validates: R-6.6.42
func TestSyncStore_LogsRetryAndScopeChanges(t *testing.T) {
	t.Parallel()

	at := time.Unix(1_700_000_000, 0).UTC()
	scope := syncdomain.SKService()
	work := syncdomain.RetryWorkKey{Path: "docs/a.txt", ActionType: syncdomain.ActionUpload}
	block := &syncdomain.BlockScope{Key: scope, TrialInterval: time.Minute, NextTrialAt: at}
	blocked := func(t *testing.T, store *SyncStore) {
		t.Helper()
		_, err := store.RecordBlockedRetryWork(t.Context(), work, scope, block)
		require.NoError(t, err)
	}
	prune := func(ctx context.Context, store *SyncStore) error {
		_, err := store.PruneRetryWorkToCurrentActions(ctx, nil)
		return err
	}
	discard := func(ctx context.Context, store *SyncStore) error {
		_, err := store.DiscardScope(ctx, scope)
		return err
	}

	runStoreLogCases(t, []storeLogCase{
		{
			name:  "a failure scheduled for a retry",
			setup: func(_ *testing.T, store *SyncStore) { setStoreTestNow(store, at) },
			act: func(ctx context.Context, store *SyncStore) error {
				_, err := store.RecordRetryWorkFailure(ctx, &syncdomain.RetryWorkFailure{Work: work},
					func(int) time.Duration { return time.Minute })
				return err
			},
			want: []storeLogRecord{{message: "retry_work row saved", attrs: map[string]string{
				"path": work.Path, "action_type": work.ActionType.String(), "attempt_count": "1", "blocked": "false",
				"next_retry_at": slog.TimeValue(time.Unix(0, at.Add(time.Minute).UnixNano())).String(),
			}}},
		},
		{
			name: "work blocked under a new scope",
			act: func(ctx context.Context, store *SyncStore) error {
				_, err := store.RecordBlockedRetryWork(ctx, work, scope, block)
				return err
			},
			want: []storeLogRecord{
				{message: "retry_work row saved", attrs: map[string]string{"blocked": "true", "scope_key": scope.String()}},
				{message: "block scope saved", attrs: map[string]string{"scope_key": scope.String(), "trial_interval": "1m0s"}},
			},
		},
		{
			name: "a scope released", setup: blocked,
			act: func(ctx context.Context, store *SyncStore) error {
				_, _, err := store.ReleaseScopeWork(ctx, scope, []syncdomain.RetryWorkKey{work}, at)
				return err
			},
			want: []storeLogRecord{{message: "blocked work released", attrs: map[string]string{
				"scope_key": scope.String(), "released": "1", "scope_removed": "true",
			}}},
		},
		{
			name: "a scope discarded", setup: blocked, act: discard, quiet: discard,
			want: []storeLogRecord{{
				message: "block scope discarded with the work blocked under it",
				attrs:   map[string]string{"scope_key": scope.String(), "deleted": "1"},
			}},
		},
		{
			name: "blocked work cleared, then its empty scope pruned", setup: blocked,
			act: func(ctx context.Context, store *SyncStore) error {
				if _, err := store.ClearBlockedRetryWork(ctx, work, scope); err != nil {
					return err
				}
				_, err := store.PruneBlockScopesWithoutBlockedWork(ctx)
				return err
			},
			want: []storeLogRecord{
				{message: "blocked retry_work row deleted", attrs: map[string]string{"path": work.Path, "scope_key": scope.String()}},
				{message: "block scope deleted: no work is blocked under it", attrs: map[string]string{"scope_key": scope.String()}},
			},
			quiet: func(ctx context.Context, store *SyncStore) error {
				_, err := store.PruneBlockScopesWithoutBlockedWork(ctx)
				return err
			},
		},
		{
			name: "a scope deleted",
			setup: func(t *testing.T, store *SyncStore) {
				t.Helper()
				require.NoError(t, store.UpsertBlockScope(t.Context(), block))
			},
			act:   func(ctx context.Context, store *SyncStore) error { return store.DeleteBlockScope(ctx, scope) },
			want:  []storeLogRecord{{message: "block scope deleted", attrs: map[string]string{"scope_key": scope.String()}}},
			quiet: func(ctx context.Context, store *SyncStore) error { return store.DeleteBlockScope(ctx, scope) },
		},
		{
			name: "work the plan no longer has", setup: blocked, act: prune, quiet: prune,
			want: []storeLogRecord{{
				message: "retry_work pruned: the current plan has no such work",
				attrs:   map[string]string{"deleted": "1", "kept": "0", "first_path": work.Path},
			}},
		},
	})
}

// Every committed change of the observation tables says what it changed, and
// an idle pass, which commits the same truth again, says nothing.
//
// Validates: R-6.6.42
func TestSyncStore_LogsObservationChanges(t *testing.T) {
	t.Parallel()

	drive := driveid.New(syncfixture.TestDriveID)
	at := time.Unix(1_700_000_000, 0).UTC()
	snapshot := func(ctx context.Context, store *SyncStore) error {
		_, err := store.CommitLocalSnapshot(ctx, &LocalSnapshotCommit{
			Rows: []syncdomain.LocalStateRow{
				{Path: "a.txt", ItemType: syncdomain.ItemTypeFile, Hash: "h1"},
				{Path: "nas", ItemType: syncdomain.ItemTypeFolder},
			},
			CrossedMounts: []string{"nas"},
		})
		return err
	}
	// findings makes the store hold exactly these paths' findings.
	findings := func(paths ...string) func(context.Context, *SyncStore) error {
		return func(ctx context.Context, store *SyncStore) error {
			batch := &syncdomain.ObservationFindingsBatch{ManagedIssueTypes: []syncdomain.IssueType{syncdomain.IssueInvalidFilename}}
			for _, path := range paths {
				batch.Issues = append(batch.Issues, syncdomain.ObservationIssue{
					Path: path, DriveID: drive, IssueType: syncdomain.IssueInvalidFilename,
				})
			}
			return store.ReconcileObservationFindings(ctx, batch)
		}
	}
	cursor := func(ctx context.Context, store *SyncStore) error {
		return store.CommitObservationCursor(ctx, drive, "delta-link")
	}

	runStoreLogCases(t, []storeLogCase{
		{
			name: "a local snapshot", act: snapshot, quiet: snapshot,
			want: []storeLogRecord{{message: "local snapshot committed", attrs: map[string]string{
				"rows": "2", "upserted": "2", "deleted": "0", "local_truth_restored": "true", "mounts_recorded": "1",
			}}},
		},
		{
			name: "a watch's local changes",
			act: func(ctx context.Context, store *SyncStore) error {
				return store.ApplyLocalStatePatch(ctx,
					[]syncdomain.LocalStateRow{{Path: "a.txt", ItemType: syncdomain.ItemTypeFile}}, []string{"old"})
			},
			want: []storeLogRecord{{
				message: "local changes committed", attrs: map[string]string{"rows": "1", "deleted_prefixes": "1"},
			}},
		},
		{
			name: "findings", act: findings("bad.txt"), quiet: findings("bad.txt"),
			want: []storeLogRecord{{message: "observation issues reconciled", attrs: map[string]string{"reported": "1", "cleared": "0"}}},
		},
		{
			name: "the remote position", act: cursor, quiet: cursor,
			want: []storeLogRecord{{message: "observation cursor saved", attrs: map[string]string{"drive_id": drive.String(), "first": "true"}}},
		},
		{
			name: "a full refresh with an undecided orphan",
			act: func(ctx context.Context, store *SyncStore) error {
				if err := store.MarkFullRemoteRefresh(ctx, drive, at, syncdomain.RemoteObservationModeDelta); err != nil {
					return err
				}
				_, err := store.RecordFullRefreshOrphans(ctx, drive, at, true)
				return err
			},
			want: []storeLogRecord{
				{message: "full remote refresh recorded", attrs: map[string]string{"mode": "delta"}},
				{message: "full remote refresh left an orphan undecided", attrs: map[string]string{"streak": "1", "deadline_moved": "true"}},
			},
		},
		{
			name: "local truth in doubt",
			act: func(ctx context.Context, store *SyncStore) error {
				return store.MarkLocalTruthSuspect(ctx, "watcher_error")
			},
			want: []storeLogRecord{{
				message: "local truth marked suspect; a full local scan restores it", attrs: map[string]string{"reason": "watcher_error"},
			}},
		},
		{
			name: "computed hashes",
			act: func(ctx context.Context, store *SyncStore) error {
				cache, err := store.NewLocalHashCache(ctx)
				if err != nil {
					return err
				}
				return cache.Record(ctx, []syncdomain.LocalHashCacheEntry{{Path: "a.txt", Hash: "h1", Inode: 7}})
			},
			want: []storeLogRecord{{message: "local hashes cached", attrs: map[string]string{"entries": "1"}}},
		},
	})
}

// Every committed change of the plan's side tables says what it changed.
//
// Validates: R-6.6.42
func TestSyncStore_LogsPlanChanges(t *testing.T) {
	t.Parallel()

	hold := func(ctx context.Context, store *SyncStore) error {
		return store.ReplaceHeldDeletes(ctx, []syncdomain.HeldDelete{{
			Path: "gone.txt", Side: syncdomain.DeleteSafetySideRemote, Reason: syncdomain.DeleteSafetyReasonTooMany,
			ItemType: syncdomain.ItemTypeFile, ItemID: "item-1",
		}})
	}
	clearLedger := func(ctx context.Context, store *SyncStore) error {
		return store.ClearDeleteLedger(ctx, []syncdomain.DeleteSafetySide{syncdomain.DeleteSafetySideRemote})
	}

	runStoreLogCases(t, []storeLogCase{
		{
			name: "held deletes", act: hold, quiet: hold,
			want: []storeLogRecord{{message: "held deletes replaced", attrs: map[string]string{"previous": "0", "held": "1"}}},
		},
		{
			name: "the ledger after a confirmation",
			setup: func(t *testing.T, store *SyncStore) {
				t.Helper()
				requireStoreTestExec(t, store,
					`INSERT INTO delete_ledger (side, path, committed_at) VALUES (?, 'gone.txt', ?)`, string(syncdomain.DeleteSafetySideRemote), 1)
			},
			act: clearLedger, quiet: clearLedger,
			want: []storeLogRecord{{
				message: "delete ledger cleared after a confirmation",
				attrs:   map[string]string{"side": string(syncdomain.DeleteSafetySideRemote), "deleted": "1"},
			}},
		},
		{
			name: "a local move's intent",
			act: func(ctx context.Context, store *SyncStore) error {
				if err := store.RecordLocalMoveIntent(ctx, "old.txt", "new.txt"); err != nil {
					return err
				}
				return store.ClearLocalMoveIntent(ctx, "old.txt")
			},
			want: []storeLogRecord{
				{message: "local move intent recorded", attrs: map[string]string{"old_path": "old.txt", "path": "new.txt"}},
				{message: "local move intent cleared", attrs: map[string]string{"old_path": "old.txt"}},
			},
			quiet: func(ctx context.Context, store *SyncStore) error { return store.ClearLocalMoveIntent(ctx, "old.txt") },
		},
		{
			name: "shortcut roots",
			act: func(ctx context.Context, store *SyncStore) error {
				return store.ReplaceShortcutRootsForTest(ctx, []syncshortcut.ShortcutRootRecord{{
					NamespaceID:       syncfixture.ShortcutNamespaceTestID,
					BindingItemID:     "binding",
					RelativeLocalPath: "Shared",
					LocalAlias:        "Shared",
					RemoteDriveID:     driveid.New("drive-1"),
					RemoteItemID:      "target",
					RemoteIsFolder:    true,
					State:             syncshortcut.ShortcutRootStateActive,
					ProtectedPaths:    []string{"Shared"},
				}})
			},
			want: []storeLogRecord{{message: "shortcut roots changed", attrs: map[string]string{
				"previous": "0", "roots": "1", "states": "map[" + string(syncshortcut.ShortcutRootStateActive) + ":1]",
			}}},
		},
		{
			name: "a scratch store",
			act: func(ctx context.Context, store *SyncStore) error {
				_, cleanup, err := store.CreateScratchPlanningStore(ctx)
				if err != nil {
					return err
				}
				return cleanup(ctx)
			},
			want: []storeLogRecord{{message: "scratch planning store seeded", attrs: map[string]string{"baseline": "0"}}},
		},
	})
}

// The saved remote position is a delta link, whose query can carry a token.
//
// Validates: R-6.6.42
func TestSyncStore_NeverLogsTheRemotePosition(t *testing.T) {
	t.Parallel()

	const position = "https://graph.example/delta?token=secret-position"
	store, capture := newLoggedTestStore(t)
	drive := driveid.New(syncfixture.TestDriveID)
	require.NoError(t, store.CommitObservationCursor(t.Context(), drive, position))
	require.NoError(t, store.CommitObservation(t.Context(), nil, position+"-2", drive))

	require.NotEmpty(t, capture.Records())
	for _, record := range capture.Records() {
		for key, value := range record.Attrs {
			assert.NotContains(t, value, "secret-position", "%q attribute %s", record.Message, key)
		}
	}
}

// The log of a store's life says whether it was made, what it held, whether an
// older one was rebuilt or an unusable one refused, and that it was closed.
//
// Validates: R-6.6.42
func TestSyncStore_LogsItsLifecycle(t *testing.T) {
	t.Parallel()

	dbPath := filepath.Join(t.TempDir(), "state.db")
	open := func(t *testing.T) (*synctest.LogCapture, error) {
		t.Helper()
		capture, logger := synctest.NewLogCapture()
		store, err := OpenEngineSyncStore(t.Context(), dbPath, logger, nil, Hooks{})
		if err != nil {
			return capture, err
		}
		require.NoError(t, store.Close(t.Context()))

		return capture, nil
	}
	requireOpened := func(t *testing.T, capture *synctest.LogCapture, created string) {
		t.Helper()
		infos := capture.AtLeast(slog.LevelInfo)
		require.NotEmpty(t, infos)
		opened := infos[len(infos)-1]
		assert.Equal(t, "sync store initialized", opened.Message)
		assert.Equal(t, created, opened.Attrs["created"])
		assert.Equal(t, strconv.Itoa(currentSyncStoreGeneration), opened.Attrs["schema_generation"])
		assert.Contains(t, opened.Attrs["rows"], "baseline=0")
		assert.Contains(t, opened.Attrs, "duration")
		requireStoreLogRecord(t, capture, storeLogRecord{
			message: "sync state DB passed its integrity check", attrs: map[string]string{"db_path": dbPath},
		})
		requireStoreLogRecord(t, capture, storeLogRecord{
			message: "sync store closed", attrs: map[string]string{"checkpointed": "true"},
		})
	}

	capture, err := open(t)
	require.NoError(t, err)
	requireOpened(t, capture, "true")

	capture, err = open(t)
	require.NoError(t, err)
	requireOpened(t, capture, "false")

	writeStoreAtGeneration(t, dbPath, currentSyncStoreGeneration-1)
	capture, err = open(t)
	require.NoError(t, err)
	requireOpened(t, capture, "true")

	writeStoreAtGeneration(t, dbPath, currentSyncStoreGeneration+1)
	capture, err = open(t)
	require.Error(t, err)
	requireStoreLogRecord(t, capture, storeLogRecord{
		message: "refused the sync state DB and left it as it is",
		attrs:   map[string]string{"db_path": dbPath, "reason": string(StateStoreIncompatibleReasonNewerVersion)},
	})
}
