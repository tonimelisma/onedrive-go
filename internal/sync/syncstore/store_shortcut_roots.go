package syncstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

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
	current, err := s.ListShortcutRoots(ctx)
	if err != nil {
		return false, err
	}
	plan := syncshortcut.PlanShortcutRootTopology(current, batch)
	if !plan.Changed {
		return false, nil
	}
	if err := s.ReplaceShortcutRoots(ctx, plan.Records); err != nil {
		return false, err
	}
	return true, nil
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
	changed := false
	for i := range records {
		if records[i].NamespaceID == from {
			records[i].NamespaceID = to
			changed = true
		}
	}
	if !changed {
		return false, nil
	}

	store, err := NewSyncStore(ctx, dbPath, logger)
	if err != nil {
		return false, fmt.Errorf("open sync state %s: %w", dbPath, err)
	}
	replaceErr := store.ReplaceShortcutRoots(ctx, records)
	if closeErr := store.Close(ctx); closeErr != nil {
		replaceErr = errors.Join(replaceErr, fmt.Errorf("close sync state %s: %w", dbPath, closeErr))
	}

	return replaceErr == nil, replaceErr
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
	if s == nil || ack.Ref.IsZero() {
		return false, nil
	}
	current, err := s.ListShortcutRoots(ctx)
	if err != nil {
		return false, err
	}
	plan := syncshortcut.PlanShortcutRootDrainReleasePending(current, ack)
	if !plan.Changed {
		return false, nil
	}
	if err := s.ReplaceShortcutRoots(ctx, plan.Records); err != nil {
		return false, err
	}
	return true, nil
}

func (s *SyncStore) AcknowledgeShortcutChildArtifactsPurged(
	ctx context.Context,
	ack syncshortcut.ShortcutChildArtifactCleanupAck,
) (bool, error) {
	if s == nil || ack.Ref.IsZero() {
		return false, nil
	}
	current, err := s.ListShortcutRoots(ctx)
	if err != nil {
		return false, err
	}
	plan := syncshortcut.PlanShortcutRootArtifactCleanupAck(current, ack)
	if !plan.Changed {
		return false, nil
	}
	if err := s.ReplaceShortcutRoots(ctx, plan.Records); err != nil {
		return false, err
	}
	return true, nil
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

func queryShortcutRootRecords(
	ctx context.Context,
	db *sql.DB,
	queryContext string,
	iterContext string,
) ([]syncshortcut.ShortcutRootRecord, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT namespace_id, binding_item_id, relative_local_path, local_alias,
		       remote_drive_id, remote_item_id, remote_is_folder, state,
		       protected_paths_json, blocked_detail, local_root_device,
		       local_root_inode, local_root_birth_time, local_root_has_identity, waiting_binding_item_id,
		       waiting_relative_local_path, waiting_local_alias,
		       waiting_remote_drive_id, waiting_remote_item_id,
		       waiting_remote_is_folder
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

// ReplaceShortcutRoots atomically replaces the parent shortcut-root table. It
// begins through beginPerfTx like every other write of the sync's store, so
// the replacement counts in status --perf.
func (s *SyncStore) ReplaceShortcutRoots(ctx context.Context, records []syncshortcut.ShortcutRootRecord) (err error) {
	tx, err := beginPerfTx(ctx, s.db)
	if err != nil {
		return fmt.Errorf("syncstore: beginning shortcut_roots replacement: %w", err)
	}
	defer func() {
		err = finalizeTxRollback(err, tx, "syncstore: rollback shortcut_roots replacement")
	}()

	cleared, err := tx.ExecContext(ctx, `DELETE FROM shortcut_roots`)
	if err != nil {
		return fmt.Errorf("syncstore: clearing shortcut_roots: %w", err)
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO shortcut_roots (
			namespace_id, binding_item_id, relative_local_path, local_alias,
			remote_drive_id, remote_item_id, remote_is_folder, state,
			protected_paths_json, blocked_detail, local_root_device,
			local_root_inode, local_root_birth_time, local_root_has_identity, waiting_binding_item_id,
			waiting_relative_local_path, waiting_local_alias,
			waiting_remote_drive_id, waiting_remote_item_id,
			waiting_remote_is_folder
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return fmt.Errorf("syncstore: preparing shortcut_roots upsert: %w", err)
	}
	defer stmt.Close() //nolint:errcheck // statement handle release; the write itself is checked at Exec

	for i := range records {
		record := syncshortcut.NormalizeShortcutRootRecord(&records[i])
		protectedPaths, marshalErr := json.Marshal(record.ProtectedPaths)
		if marshalErr != nil {
			return fmt.Errorf("syncstore: encoding protected paths for shortcut root %s: %w", record.BindingItemID, marshalErr)
		}
		identity, hasIdentity := shortcutRootIdentitySQL(record.LocalRootIdentity)
		waiting := record.Waiting
		if waiting == nil {
			waiting = &syncshortcut.ShortcutRootReplacement{}
		}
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
			waiting.BindingItemID,
			waiting.RelativeLocalPath,
			waiting.LocalAlias,
			waiting.RemoteDriveID.String(),
			waiting.RemoteItemID,
			boolInt(waiting.RemoteIsFolder),
		); err != nil {
			return fmt.Errorf("syncstore: inserting shortcut root %s: %w", record.BindingItemID, err)
		}
	}
	if err = tx.Commit(); err != nil {
		return fmt.Errorf("syncstore: committing shortcut_roots replacement: %w", err)
	}
	states := make(map[string]int)
	for i := range records {
		states[string(syncshortcut.NormalizeShortcutRootRecord(&records[i]).State)]++
	}
	s.logger.Debug("shortcut roots replaced",
		slog.Int64("previous", changedRows(cleared)),
		slog.Int("roots", len(records)),
		slog.Any("states", states),
	)

	return nil
}

type shortcutRootScanner interface {
	Scan(dest ...any) error
}

func scanShortcutRootRecord(row shortcutRootScanner) (syncshortcut.ShortcutRootRecord, error) {
	var (
		remoteIsFolder        int
		protectedPathsJSON    string
		localRootDevice       uint64
		localRootInode        uint64
		localRootBirthTime    int64
		localRootHasIdentity  int
		waitingRemoteIsFolder int
		state                 string
		record                syncshortcut.ShortcutRootRecord
		waiting               syncshortcut.ShortcutRootReplacement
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
		&waiting.BindingItemID,
		&waiting.RelativeLocalPath,
		&waiting.LocalAlias,
		&waiting.RemoteDriveID,
		&waiting.RemoteItemID,
		&waitingRemoteIsFolder,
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
	waiting.RemoteIsFolder = waitingRemoteIsFolder != 0
	if waiting.BindingItemID != "" {
		record.Waiting = &waiting
	}
	return syncshortcut.NormalizeShortcutRootRecord(&record), nil
}

func shortcutRootIdentitySQL(identity *synctree.FileIdentity) (synctree.FileIdentity, bool) {
	if identity == nil {
		return synctree.FileIdentity{}, false
	}
	return *identity, true
}
