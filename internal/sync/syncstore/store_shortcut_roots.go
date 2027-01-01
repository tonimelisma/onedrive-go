package syncstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/fsroot"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// ApplyShortcutTopology persists parent-owned shortcut-root state. Callers run
// this before committing remote observation progress so topology facts replay if
// the parent namespace state cannot be durably accepted.
func (s *SyncStore) ApplyShortcutTopology(ctx context.Context, batch *syncshortcut.ShortcutTopologyBatch) (bool, error) {
	if s == nil || !batch.ShouldApply() {
		return false, nil
	}
	return s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		return syncshortcut.PlanShortcutRootTopology(current, batch)
	})
}

// This file keeps which folder here is which shared folder's, in a file beside the
// database (config.SharedFoldersPath). Where the user put a shared folder is nowhere
// else, so the record outlives a database that is made anew (ADR 0027).
//
// A record is written before what the database says after it: before the cursor of
// the observation that told of a shortcut, and before the scan that saw a folder. A
// stop in between has the same said again.

const (
	sharedFoldersVersion  = 1
	sharedFoldersFilePerm = 0o600
	sharedFoldersTemp     = ".shared-folders-*.tmp"
)

// errSharedFoldersDamaged is a record that is there and is not as it was written.
var errSharedFoldersDamaged = errors.New("syncstore: the record of the shared folders is damaged")

// KeepSharedFolders has a record of the drive's shared folders be there from now on.
// Without one, or with a damaged one, nothing knows of the shortcuts that OneDrive told
// of before, so it is asked for the whole drive again: first, for a stop in between
// leaves no record that says there are none. A record that cannot be read otherwise is
// left as it is, and the drive does not open.
func (s *SyncStore) KeepSharedFolders(ctx context.Context) error {
	_, err := readSharedFolders(s.sharedFoldersPath)
	switch {
	case err == nil:
		s.keepsSharedFolders.Store(true)

		return nil
	case errors.Is(err, errSharedFoldersDamaged):
		s.logger.Warn("the record of which folders are shared ones is damaged; finding them anew",
			slog.String("path", s.sharedFoldersPath), slog.Any("error", err))
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE observation_state SET cursor = ''`); err != nil {
		return fmt.Errorf("syncstore: forget how far the drive was observed: %w", err)
	}

	return s.writeSharedFolders(nil)
}

// readSharedFolders reads the record at path. It is there and is as it was written, or
// there is none (os.ErrNotExist), or nobody can say what it holds.
func readSharedFolders(path string) ([]syncshortcut.ShortcutRootRecord, error) {
	root, name, err := fsroot.OpenPath(path)
	if err != nil {
		return nil, fmt.Errorf("syncstore: locate the record of the shared folders: %w", err)
	}
	data, err := root.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("syncstore: read the record of the shared folders: %w", err)
	}
	records, err := decodeSharedFolders(data)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(records, syncshortcut.CompareShortcutRoots)

	return records, nil
}

// sharedFoldersFile is the record as it is on disk. Sum is the SHA-256 of Folders as
// it stands in the file: whatever happened to the file, it is not taken for a record.
type sharedFoldersFile struct {
	Version int
	Sum     string
	Folders json.RawMessage
}

func sharedFoldersSum(folders []byte) string {
	sum := sha256.Sum256(folders)

	return hex.EncodeToString(sum[:])
}

func decodeSharedFolders(data []byte) ([]syncshortcut.ShortcutRootRecord, error) {
	var version struct{ Version int }
	if err := json.Unmarshal(data, &version); err != nil {
		return nil, fmt.Errorf("%w: %w", errSharedFoldersDamaged, err)
	}
	if version.Version > sharedFoldersVersion {
		return nil, &StateStoreIncompatibleError{
			Reason: StateStoreIncompatibleReasonNewerVersion,
			Cause:  fmt.Errorf("syncstore: the record of the shared folders has version %d", version.Version),
		}
	}
	var file sharedFoldersFile
	if err := json.Unmarshal(data, &file); err != nil {
		return nil, fmt.Errorf("%w: %w", errSharedFoldersDamaged, err)
	}
	if file.Version != sharedFoldersVersion || file.Sum != sharedFoldersSum(file.Folders) {
		return nil, fmt.Errorf("%w: version %d with another checksum", errSharedFoldersDamaged, file.Version)
	}
	var records []syncshortcut.ShortcutRootRecord
	if err := json.Unmarshal(file.Folders, &records); err != nil {
		return nil, fmt.Errorf("%w: %w", errSharedFoldersDamaged, err)
	}

	return records, nil
}

// encodeSharedFolders is records as the file has them. Records that would not be read
// back as they are, such as one with a path that is not UTF-8, are refused.
func encodeSharedFolders(records []syncshortcut.ShortcutRootRecord) ([]byte, error) {
	written := make([]syncshortcut.ShortcutRootRecord, 0, len(records))
	for i := range records {
		written = append(written, syncshortcut.NormalizeShortcutRootRecord(&records[i]))
	}
	folders, err := json.Marshal(written)
	if err != nil {
		return nil, fmt.Errorf("syncstore: encode the shared folders: %w", err)
	}
	data, err := json.Marshal(sharedFoldersFile{Version: sharedFoldersVersion, Sum: sharedFoldersSum(folders), Folders: folders})
	if err != nil {
		return nil, fmt.Errorf("syncstore: encode the record of the shared folders: %w", err)
	}
	read, err := decodeSharedFolders(data)
	if err != nil {
		return nil, fmt.Errorf("syncstore: read the record of the shared folders back: %w", err)
	}
	if !slices.EqualFunc(written, read, func(a, b syncshortcut.ShortcutRootRecord) bool {
		return syncshortcut.ShortcutRootRecordsEqual(&a, &b)
	}) {
		return nil, errors.New("syncstore: encode the record of the shared folders: it would be read back as another")
	}

	return data, nil
}

func (s *SyncStore) writeSharedFolders(records []syncshortcut.ShortcutRootRecord) error {
	data, err := encodeSharedFolders(records)
	if err != nil {
		return err
	}
	root, name, err := fsroot.OpenPath(s.sharedFoldersPath)
	if err != nil {
		return fmt.Errorf("syncstore: locate the record of the shared folders: %w", err)
	}
	if err := root.AtomicWrite(name, data, sharedFoldersFilePerm, syncStoreDirPerm, sharedFoldersTemp); err != nil {
		return fmt.Errorf("syncstore: write the record of the shared folders: %w", err)
	}
	s.keepsSharedFolders.Store(true)

	return nil
}

// ShortcutChildMountIDsAt returns the mount IDs of the shortcut children the
// drive with the store at dbPath records, whatever their state. known is false when
// nothing can say which there are: no observation of the drive has completed in the
// store yet (a new or rebuilt one), there is no record, or one names no parent.
// It writes nothing.
//
// The observation's cursor is read first: a shortcut is recorded before the
// cursor of the observation that found it, so every shortcut that cursor
// covers is among the records read after it.
func ShortcutChildMountIDsAt(ctx context.Context, dbPath string, logger *slog.Logger) (childMountIDs []string, known bool, err error) {
	observed, err := readWithInspector(ctx, dbPath, logger, func(inspector *storeInspector) (observed bool, err error) {
		if err = inspector.db.QueryRowContext(ctx,
			`SELECT EXISTS (SELECT 1 FROM observation_state WHERE cursor <> '')`).Scan(&observed); err != nil {
			return false, fmt.Errorf("syncstore: reading whether the drive was observed: %w", err)
		}

		return observed, nil
	})
	if err != nil {
		return nil, false, fmt.Errorf("read whether the drive of the sync state %s was observed: %w", dbPath, err)
	}
	records, err := readSharedFolders(config.SharedFoldersPath(dbPath))
	if errors.Is(err, os.ErrNotExist) || err == nil && !observed {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	for i := range records {
		childMountID := config.ChildMountID(records[i].NamespaceID, records[i].ID())
		if childMountID == "" {
			return nil, false, nil
		}
		childMountIDs = append(childMountIDs, childMountID)
	}

	return childMountIDs, true, nil
}

func (s *SyncStore) MarkShortcutChildFinalDrainReleasePending(
	ctx context.Context,
	ack syncshortcut.ShortcutChildDrainAck,
) (bool, error) {
	if ack.Ref.IsZero() {
		return false, nil
	}
	return s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		return syncshortcut.PlanShortcutRootDrainReleasePending(current, ack)
	})
}

func (s *SyncStore) AcknowledgeShortcutChildArtifactCleanup(
	ctx context.Context,
	ack syncshortcut.ShortcutChildArtifactCleanupAck,
) (bool, error) {
	if ack.Ref.IsZero() {
		return false, nil
	}
	return s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		return syncshortcut.PlanShortcutRootArtifactCleanupAck(current, ack)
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

// ShortcutChildWorkSnapshot is the child work the stored shortcut roots
// declare, as the parent's content filter lets them: a shortcut the
// filter excludes has no run command, and a child's filter hides what the
// parent's hides below the shortcut. The caller owns the filter (it is
// configuration, not stored state); an empty one would publish work the user
// excluded. toMake is the shared folders whose folder a preview would make, by record ID.
func (s *SyncStore) ShortcutChildWorkSnapshot(
	ctx context.Context,
	namespaceID string,
	parentSyncRoot string,
	parentContentFilter syncdomain.ContentFilterConfig,
	toMake map[string]bool,
) (syncshortcut.ShortcutChildWorkSnapshot, error) {
	if s == nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, nil
	}
	records, err := s.ListShortcutRoots(ctx)
	if err != nil {
		return syncshortcut.ShortcutChildWorkSnapshot{}, err
	}
	return syncshortcut.ShortcutChildWorkSnapshotFromRootsWithParentRoot(
		namespaceID, parentSyncRoot, parentContentFilter, records, toMake,
	), nil
}

// ListShortcutRoots returns parent-engine-owned shortcut root state. A store that keeps
// a record has one: that it is gone or cannot be read is an error, and says nothing of
// the shared folders. Another store, a shared folder's own, has none.
func (s *SyncStore) ListShortcutRoots(ctx context.Context) ([]syncshortcut.ShortcutRootRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("syncstore: read the shared folders: %w", err)
	}
	records, err := readSharedFolders(s.sharedFoldersPath)
	if errors.Is(err, os.ErrNotExist) && !s.keepsSharedFolders.Load() {
		return nil, nil
	}

	return records, err
}

// changeShortcutRoots is the one way the recorded shortcut roots change: it reads
// them, lets plan answer the records to keep and whether they differ, and writes
// those, all under one lock. It refuses a change of state no shared folder can make, and
// logs what became of each shared folder, whoever changed it.
func (s *SyncStore) changeShortcutRoots(
	ctx context.Context,
	plan func(current []syncshortcut.ShortcutRootRecord) (next []syncshortcut.ShortcutRootRecord, changed bool),
) (bool, error) {
	s.sharedFoldersMu.Lock()
	defer s.sharedFoldersMu.Unlock()
	current, err := s.ListShortcutRoots(ctx)
	if err != nil {
		return false, err
	}
	before := slices.Clone(current)
	records, changed := plan(current)
	if !changed {
		return false, nil
	}
	states := make(map[string]int)
	was := make([]syncshortcut.ShortcutRootRecord, len(records))
	for i := range records {
		states[string(syncshortcut.NormalizeShortcutRootRecord(&records[i]).State)]++
		for j := range before {
			if before[j].ID() != records[i].ID() {
				continue
			}
			if err := syncshortcut.ValidateShortcutRootChange(&before[j], &records[i]); err != nil {
				return false, fmt.Errorf("syncstore: %w", err)
			}
			was[i] = before[j]
		}
	}
	if err := s.writeSharedFolders(records); err != nil {
		return false, err
	}
	s.logger.Debug("shortcut roots changed",
		slog.Int("previous", len(before)),
		slog.Int("roots", len(records)),
		slog.Any("states", states),
	)
	for i := range records {
		if syncshortcut.ShortcutRootRecordsEqual(&was[i], &records[i]) {
			continue
		}
		s.logger.Debug("shared folder state changed",
			slog.String("binding_id", records[i].BindingItemID),
			slog.String("path", records[i].DisplayPath()),
			slog.String("old_path", was[i].DisplayPath()),
			slog.String("from", string(was[i].State)),
			slog.String("to", string(records[i].State)),
			slog.String("detail", records[i].StateDetail),
		)
	}

	return true, nil
}

// recordFolderSightings records what a scan says of the shared folders' folders,
// bound being whether it is the first of this sync folder with this store.
func (s *SyncStore) recordFolderSightings(
	ctx context.Context, sightings []syncshortcut.FolderSighting, bound bool,
) (outcome syncshortcut.SightingOutcome, err error) {
	if len(sightings) == 0 {
		return outcome, nil
	}
	_, err = s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		outcome = syncshortcut.PlanFolderSightings(current, sightings, bound)
		return outcome.Records, outcome.Changed
	})

	return outcome, err
}

// moveSharedFolders has the shared folders' folders in the drive's folder that moved
// from oldPath to newPath be there. One that is not recorded so is found by the next
// scan.
func (s *SyncStore) moveSharedFolders(ctx context.Context, oldPath, newPath string) {
	_, err := s.changeShortcutRoots(ctx, func(current []syncshortcut.ShortcutRootRecord) ([]syncshortcut.ShortcutRootRecord, bool) {
		moved := false
		for i := range current {
			if below, in := strings.CutPrefix(current[i].LocalPath, oldPath+"/"); in {
				current[i].LocalPath, moved = newPath+"/"+below, true
			}
		}

		return current, moved
	})
	if err != nil {
		s.logger.Warn("could not record that shared folders moved with the folder they are in; the next scan finds them",
			slog.String("old_path", oldPath), slog.String("path", newPath), slog.Any("error", err))
	}
}
