package syncstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// ApplyShortcutTopology persists parent-owned shortcut-root state. Callers run
// this before committing remote observation progress so topology facts replay if
// the parent namespace state cannot be durably accepted.
func (s *SyncStore) ApplyShortcutTopology(ctx context.Context, batch syncshortcut.ShortcutTopologyBatch) (bool, error) {
	if s == nil || !batch.ShouldApply() {
		return false, nil
	}
	return s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		plan := syncshortcut.PlanShortcutRootTopology(current, batch)

		return plan.Records, plan.Changed
	})
}

// ShortcutRootBindingsAt returns the binding item IDs of the shortcut roots
// the store at dbPath records under any of namespaces, the names a parent
// mount had before and after an account email change. It reads through the
// read-only inspector and writes nothing. The caller holds the store's lock
// (an account email change, syncengine.MoveStateDBs).
func ShortcutRootBindingsAt(ctx context.Context, dbPath string, namespaces []string, logger *slog.Logger) ([]string, error) {
	records, err := shortcutRootsAt(ctx, dbPath, logger)
	if err != nil {
		return nil, err
	}
	var bindings []string
	for i := range records {
		if records[i].NamespaceID == "" || slices.Contains(namespaces, records[i].NamespaceID) {
			bindings = append(bindings, records[i].BindingItemID)
		}
	}

	return bindings, nil
}

// ShortcutChildMountIDsAt returns the mount IDs of the shortcut children the
// drive's store at dbPath records, whatever their state. known is false when
// the store cannot say which there are: no observation of the drive has
// completed in it yet (a new or rebuilt store), or a record names no parent.
// It reads through the read-only inspector and writes nothing.
//
// The observation's cursor is read first: a shortcut is recorded before the
// cursor of the observation that found it, so every shortcut that cursor
// covers is among the records read after it.
func ShortcutChildMountIDsAt(ctx context.Context, dbPath string, logger *slog.Logger) (childMountIDs []string, known bool, err error) {
	observed := false
	records, err := readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) ([]syncshortcut.ShortcutRootRecord, error) {
		if scanErr := inspector.db.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM observation_state WHERE cursor <> '')`).Scan(&observed); scanErr != nil {
			return nil, fmt.Errorf("syncstore: reading whether the drive was observed: %w", scanErr)
		}

		return queryShortcutRootRecords(ctx, inspector.db, "syncstore: querying shortcut_roots", "syncstore: iterating shortcut_roots")
	})
	if err != nil {
		return nil, false, fmt.Errorf("%w: %s: %w", ErrShortcutRootsUnreadable, dbPath, err)
	}
	if !observed {
		return nil, false, nil
	}
	for i := range records {
		childMountID := config.ChildMountID(records[i].NamespaceID, records[i].BindingItemID)
		if childMountID == "" {
			return nil, false, nil
		}
		childMountIDs = append(childMountIDs, childMountID)
	}

	return childMountIDs, true, nil
}

// RenameShortcutRootNamespaceAt gives every shortcut root the store at dbPath
// records under the namespace from the namespace to, in one write, and says
// whether it changed one: a parent mount's ID holds its account's email, and
// a record left under the old one would be another mount's to its parent,
// which would then neither protect the shortcut's folder nor run its child.
// It is idempotent, and opens the store for writing only when a record needs
// the new name. The caller holds the store's lock.
func RenameShortcutRootNamespaceAt(ctx context.Context, dbPath string, from string, to string, logger *slog.Logger) (bool, error) {
	records, err := shortcutRootsAt(ctx, dbPath, logger)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(records, func(record syncshortcut.ShortcutRootRecord) bool { return record.NamespaceID == from }) {
		return false, nil
	}

	store, err := NewSyncStore(ctx, dbPath, logger)
	if err != nil {
		return false, fmt.Errorf("open sync state %s: %w", dbPath, err)
	}
	changed, changeErr := store.changeShortcutRoots(ctx,
		func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
			renamed := false
			for i := range current {
				if current[i].NamespaceID == from {
					current[i].NamespaceID = to
					renamed = true
				}
			}

			return current, renamed
		})
	if closeErr := store.Close(ctx); closeErr != nil {
		changeErr = errors.Join(changeErr, fmt.Errorf("close sync state %s: %w", dbPath, closeErr))
	}

	return changed && changeErr == nil, changeErr
}

// shortcutRootsAt reads the shortcut roots of the store at dbPath through
// the read-only inspector.
func shortcutRootsAt(ctx context.Context, dbPath string, logger *slog.Logger) ([]syncshortcut.ShortcutRootRecord, error) {
	records, err := readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) ([]syncshortcut.ShortcutRootRecord, error) {
		return queryShortcutRootRecords(ctx, inspector.db, "syncstore: querying shortcut_roots", "syncstore: iterating shortcut_roots")
	})
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrShortcutRootsUnreadable, dbPath, err)
	}

	return records, nil
}

// ErrShortcutRootsUnreadable reports a store whose shortcut roots could not
// be read at all (not a database, damaged, another schema), as opposed to a
// write that failed.
var ErrShortcutRootsUnreadable = errors.New("the shared folders of the sync state could not be read")

func (s *SyncStore) MarkShortcutChildFinalDrainReleasePending(
	ctx context.Context,
	ack syncshortcut.ShortcutChildDrainAck,
) (bool, error) {
	if ack.Ref.IsZero() {
		return false, nil
	}
	return s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		plan := syncshortcut.PlanShortcutRootDrainReleasePending(current, ack)

		return plan.Records, plan.Changed
	})
}

func (s *SyncStore) AcknowledgeShortcutChildArtifactsPurged(
	ctx context.Context,
	ack syncshortcut.ShortcutChildArtifactCleanupAck,
) (bool, error) {
	if ack.Ref.IsZero() {
		return false, nil
	}
	return s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		plan := syncshortcut.PlanShortcutRootArtifactCleanupAck(current, ack)

		return plan.Records, plan.Changed
	})
}

// ReplaceShortcutRoot puts the record after in the place of the record before,
// and reports whether it did. A stored record that is no
// longer before was changed by someone else since it was read: it stays, and
// the caller's next pass works from it.
func (s *SyncStore) ReplaceShortcutRoot(
	ctx context.Context,
	before *syncshortcut.ShortcutRootRecord,
	after *syncshortcut.ShortcutRootRecord,
) (bool, error) {
	return s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		return syncshortcut.PlanShortcutRootReplacement(current, before, after)
	})
}

// ForgetShortcutRootFolders forgets which local folder is each shared
// folder's, keeping everything else: the next pass takes the folder it finds
// at the path.
func (s *SyncStore) ForgetShortcutRootFolders(ctx context.Context) error {
	_, err := s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		changed := false
		for i := range current {
			changed = changed || current[i].LocalRootIdentity != nil
			current[i].LocalRootIdentity = nil
		}

		return current, changed
	})

	return err
}

// ShortcutChildWorkSnapshot is the child work the stored shortcut roots
// declare, projected through the parent's content filter: a shortcut the
// filter excludes has no run command, and a child's filter hides what the
// parent's hides below the shortcut. The caller owns the filter (it is
// configuration, not stored state); an empty one would publish work the user
// excluded.
func (s *SyncStore) ShortcutChildWorkSnapshot(
	ctx context.Context,
	namespaceID string,
	parentSyncRoot string,
	parentContentFilter syncdomain.ContentFilterConfig,
) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	if s == nil {
		return syncshortcut.ShortcutChildWorkSnapshot{NamespaceID: namespaceID}, nil
	}
	records, err := s.ListShortcutRoots(ctx)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, err
	}
	return syncshortcut.ShortcutChildWorkSnapshotFromRootsWithParentRoot(
		namespaceID, parentSyncRoot, parentContentFilter, records,
	), nil
}

// ListShortcutRoots returns parent-engine-owned shortcut root state.
func (s *SyncStore) ListShortcutRoots(ctx context.Context) ([]syncshortcut.ShortcutRootRecord, error) {
	return queryShortcutRootRecords(ctx, s.db, "syncstore: querying shortcut_roots", "syncstore: iterating shortcut_roots")
}

// shortcutRootQuerier is what reads the table: the store's connection, or the
// transaction that changes it.
type shortcutRootQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryShortcutRootRecords(
	ctx context.Context,
	db shortcutRootQuerier,
	queryContext string,
	iterContext string,
) ([]syncshortcut.ShortcutRootRecord, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT namespace_id, binding_item_id, relative_local_path, local_alias,
		       remote_drive_id, remote_item_id, remote_is_folder, state,
		       protected_paths_json, blocked_detail, local_root_device,
		       local_root_inode, local_root_birth_time, local_root_has_identity
		FROM shortcut_roots
		ORDER BY relative_local_path, binding_item_id`)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", queryContext, err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor; iteration errors are reported by rows.Err

	records := make([]syncshortcut.ShortcutRootRecord, 0)
	for rows.Next() {
		record, scanErr := scanShortcutRootRecord(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		records = append(records, record)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("%s: %w", iterContext, err)
	}
	return records, nil
}

// changeShortcutRoots is the one way the recorded shortcut roots change: it
// reads them, lets plan answer the records to keep and whether they differ,
// and writes those, all in one transaction. The watch's loop and the
// orchestrator's acknowledgements change the records from two goroutines; with
// the read outside the transaction, the later write would undo the earlier.
// plan must not use the store, whose one connection the transaction holds. It
// begins through beginPerfTx like every other write of the sync's store, so
// the change counts in status --perf.
func (s *SyncStore) changeShortcutRoots(
	ctx context.Context,
	plan func(current []syncshortcut.ShortcutRootRecord) (next []syncshortcut.ShortcutRootRecord, changed bool),
) (changed bool, err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return false, fmt.Errorf("syncstore: beginning shortcut_roots change: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback shortcut_roots change")
	}()

	current, err := queryShortcutRootRecords(ctx, tx, "syncstore: querying shortcut_roots", "syncstore: iterating shortcut_roots")
	if err != nil {
		return false, err
	}
	previous := len(current)
	records, changed := plan(current)
	if !changed {
		return false, nil
	}
	if writeErr := writeShortcutRootsTx(ctx, tx, records); writeErr != nil {
		return false, writeErr
	}
	if err = tx.Commit(); err != nil {
		return false, fmt.Errorf("syncstore: committing shortcut_roots change: %w", err)
	}
	states := make(map[string]int)
	for i := range records {
		states[string(syncshortcut.NormalizeShortcutRootRecord(&records[i]).State)]++
	}
	s.logger.Debug("shortcut roots changed",
		slog.Int("previous", previous),
		slog.Int("roots", len(records)),
		slog.Any("states", states),
	)

	return true, nil
}

// writeShortcutRootsTx makes records the whole table.
func writeShortcutRootsTx(ctx context.Context, tx sqlTxRunner, records []syncshortcut.ShortcutRootRecord) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM shortcut_roots`); err != nil {
		return fmt.Errorf("syncstore: clearing shortcut_roots: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO shortcut_roots (
			namespace_id, binding_item_id, relative_local_path, local_alias,
			remote_drive_id, remote_item_id, remote_is_folder, state,
			protected_paths_json, blocked_detail, local_root_device,
			local_root_inode, local_root_birth_time, local_root_has_identity
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("syncstore: preparing shortcut_roots insert: %w", err)
	}
	defer stmt.Close() //nolint:errcheck // statement handle release; the write itself is checked at Exec

	for i := range records {
		record := syncshortcut.NormalizeShortcutRootRecord(&records[i])
		protectedPaths, marshalErr := json.Marshal(record.ProtectedPaths)
		if marshalErr != nil {
			return fmt.Errorf("syncstore: encoding protected paths for shortcut root %s: %w", record.BindingItemID, marshalErr)
		}
		identity, hasIdentity := shortcutRootIdentitySQL(record.LocalRootIdentity)
		if _, err = stmt.ExecContext(ctx,
			record.NamespaceID,
			record.BindingItemID,
			record.RelativeLocalPath,
			record.LocalAlias,
			record.RemoteDriveID.String(),
			record.RemoteItemID,
			boolInt(record.RemoteIsFolder),
			string(record.State),
			string(protectedPaths),
			record.BlockedDetail,
			identity.Device,
			identity.Inode,
			identity.BirthTime,
			boolInt(hasIdentity),
		); err != nil {
			return fmt.Errorf("syncstore: inserting shortcut root %s: %w", record.BindingItemID, err)
		}
	}
	return nil
}

type shortcutRootScanner interface {
	Scan(dest ...any) error
}

func scanShortcutRootRecord(row shortcutRootScanner) (syncshortcut.ShortcutRootRecord, error) {
	var (
		remoteIsFolder       int
		protectedPathsJSON   string
		localRootDevice      uint64
		localRootInode       uint64
		localRootBirthTime   int64
		localRootHasIdentity int
		state                string
		record               syncshortcut.ShortcutRootRecord
	)
	if err := row.Scan(
		&record.NamespaceID,
		&record.BindingItemID,
		&record.RelativeLocalPath,
		&record.LocalAlias,
		&record.RemoteDriveID,
		&record.RemoteItemID,
		&remoteIsFolder,
		&state,
		&protectedPathsJSON,
		&record.BlockedDetail,
		&localRootDevice,
		&localRootInode,
		&localRootBirthTime,
		&localRootHasIdentity,
	); err != nil {
		return syncshortcut.ShortcutRootRecord{}, fmt.Errorf("syncstore: scanning shortcut_roots row: %w", err)
	}
	if err := json.Unmarshal([]byte(protectedPathsJSON), &record.ProtectedPaths); err != nil {
		return syncshortcut.ShortcutRootRecord{}, fmt.Errorf(
			"syncstore: decoding shortcut root protected paths for %s: %w", record.BindingItemID, err)
	}
	record.RemoteIsFolder = remoteIsFolder != 0
	record.State = syncshortcut.ShortcutRootState(state)
	if localRootHasIdentity != 0 {
		record.LocalRootIdentity = &synctree.FileIdentity{
			Device:    localRootDevice,
			Inode:     localRootInode,
			BirthTime: localRootBirthTime,
		}
	}
	return syncshortcut.NormalizeShortcutRootRecord(&record), nil
}

func shortcutRootIdentitySQL(identity *synctree.FileIdentity) (synctree.FileIdentity, bool) {
	if identity == nil {
		return synctree.FileIdentity{}, false
	}
	return *identity, true
}
