package driveops

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/fsroot"
)

// sessionSubdir is the subdirectory within the data dir for upload session files.
const sessionSubdir = "upload-sessions"

// sessionRecordSuffix ends every record file's name (sessionKey), and
// sessionTempPattern names the temporary file a Save writes first. The
// pattern must never end in sessionRecordSuffix: scope cleanup reads only
// record files, so it never touches a Save in progress.
const (
	sessionRecordSuffix = ".json"
	sessionTempPattern  = ".session-*.tmp"
)

// sessionFilePerms restricts session files to owner-only because they contain
// pre-authenticated upload URLs.
const sessionFilePerms = 0o600

// sessionDirPerms for the session directory itself.
const sessionDirPerms = 0o700

// StaleSessionAge is the default TTL for upload session files.
// Graph API sessions expire in ~48 hours; 7 days is generous.
const StaleSessionAge = 7 * 24 * time.Hour

// currentSessionVersion is the record version Save writes and the only one
// Load reads.
const currentSessionVersion = 4

// SessionRecord is the on-disk JSON format for a persisted upload session.
type SessionRecord struct {
	Version int    `json:"version"`
	DriveID string `json:"drive_id"`
	// LocalPath is the absolute path of the uploaded file.
	LocalPath  string    `json:"local_path"`
	MountID    string    `json:"mount_id,omitempty"`
	SessionURL string    `json:"session_url"`
	FileHash   string    `json:"file_hash"`
	CreatedAt  time.Time `json:"created_at"`
	// ExpiresAt is the session's expirationDateTime. A session that is gone
	// before it expired was invalidated, not expired (L-02). Zero when
	// Graph's answer carried no expiration.
	ExpiresAt time.Time `json:"expires_at,omitzero"`
	// ItemID is the item the session writes: an overwrite's, or the empty item
	// a create made. ParentID, Name and CreatedETag are a create's alone: the
	// name it took in its parent, and the item's eTag then.
	ParentID    string `json:"parent_id,omitempty"`
	Name        string `json:"name,omitempty"`
	ItemID      string `json:"item_id,omitempty"`
	CreatedETag string `json:"created_etag,omitempty"`
}

// decodeSessionRecord reads data as a record in the one format Save writes:
// a single JSON object of known fields at the current version. Anything else
// is an error; the client reads no format it does not write.
func decodeSessionRecord(data []byte) (*SessionRecord, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	var rec SessionRecord
	if err := dec.Decode(&rec); err != nil {
		return nil, fmt.Errorf("decoding session record: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("decoding session record: data after the record")
	}
	if rec.Version != currentSessionVersion {
		return nil, fmt.Errorf("session record version %d, want %d", rec.Version, currentSessionVersion)
	}

	return &rec, nil
}

// SessionStore manages file-based upload session persistence. Session files
// are JSON files named by sha256(len(driveID):driveID:key), stored in a
// dedicated directory: one record for each local file and the item it is
// uploaded to (recordKey). Thread-safe for concurrent Save/Load/Delete.
type SessionStore struct {
	dir    string
	logger *slog.Logger
}

// NewSessionStore creates a SessionStore rooted at dataDir/upload-sessions.
func NewSessionStore(dataDir string, logger *slog.Logger) *SessionStore {
	return &SessionStore{
		dir:    filepath.Join(dataDir, sessionSubdir),
		logger: logger,
	}
}

// Load reads the session record saved for the drive under key, by readRecord's
// rules.
func (s *SessionStore) Load(driveID, key string) (*SessionRecord, bool, error) {
	root, err := fsroot.Open(s.dir)
	if err != nil {
		return nil, false, fmt.Errorf("opening session root: %w", err)
	}

	return s.readRecord(root, sessionKey(driveID, key))
}

// Save persists a session record under key. Creates the session directory if
// needed.
func (s *SessionStore) Save(driveID, key string, rec *SessionRecord) error {
	root, err := fsroot.Open(s.dir)
	if err != nil {
		return fmt.Errorf("opening session root: %w", err)
	}

	rec.Version = currentSessionVersion
	rec.DriveID = driveID

	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}

	data, err := json.Marshal(rec)
	if err != nil {
		return fmt.Errorf("marshaling session record: %w", err)
	}

	name := filepath.Base(s.filePath(driveID, key))
	if err := root.AtomicWrite(name, data, sessionFilePerms, sessionDirPerms, sessionTempPattern); err != nil {
		return fmt.Errorf("writing session file: %w", err)
	}

	return nil
}

// Delete removes the session file of the drive saved under key.
// No error if the file doesn't exist.
func (s *SessionStore) Delete(driveID, key string) error {
	root, err := fsroot.Open(s.dir)
	if err != nil {
		return fmt.Errorf("opening session root: %w", err)
	}

	if err := root.Remove(filepath.Base(s.filePath(driveID, key))); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("deleting session file: %w", err)
	}

	return nil
}

// DeleteForMount removes a mount's upload sessions and returns how many it
// removed, with every file it could not read or remove, joined, for its caller
// to report once. A mount is known by its ID, never by its folder: another may
// have that folder's place by now. A file no upload can resume from
// (readRecord) is removed too, whatever mount it was written for, and is not
// counted.
func (s *SessionStore) DeleteForMount(mountID string) (int, error) {
	mountID = strings.TrimSpace(mountID)
	if mountID == "" {
		return 0, nil
	}

	root, err := fsroot.Open(s.dir)
	if err != nil {
		return 0, fmt.Errorf("opening session root: %w", err)
	}

	entries, err := root.ReadDir("")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}
		return 0, fmt.Errorf("reading session dir: %w", err)
	}

	var errs []error
	deleted := 0
	for _, entry := range entries {
		// Only record files: a Save in progress writes a temporary file
		// first, and that is no record to decode or remove.
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), sessionRecordSuffix) {
			continue
		}
		removed, err := s.deleteRecordForMount(root, entry.Name(), mountID)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if removed {
			deleted++
		}
	}

	return deleted, errors.Join(errs...)
}

// readRecord reads the record file name. A file no upload can resume from is
// removed and not found: one older than StaleSessionAge, whose session expired
// long ago, and, with one warning naming the file and the reason, one that
// holds anything but a record in the format Save writes. The warning never
// carries the file's content, which may hold a pre-authenticated upload URL. A
// file that is not there is not found; one it cannot read or remove is the
// error.
func (s *SessionStore) readRecord(root *fsroot.Root, name string) (*SessionRecord, bool, error) {
	info, err := root.Stat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("stat session file %s: %w", name, err)
	}
	if age := time.Since(info.ModTime()); age > StaleSessionAge {
		if rmErr := root.Remove(name); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, false, fmt.Errorf("removing expired session file %s: %w", name, rmErr)
		}
		// Debug only: expected housekeeping with nothing for the user to do.
		s.logger.Debug("removed an expired upload session file",
			slog.String("path", filepath.Join(s.dir, name)),
			slog.Duration("age", age.Truncate(time.Hour)),
		)

		return nil, false, nil
	}

	data, err := root.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("reading session file %s: %w", name, err)
	}

	rec, err := decodeSessionRecord(data)
	if err != nil {
		if rmErr := root.Remove(name); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
			return nil, false, fmt.Errorf("removing invalid session file %s (%w): %w", name, err, rmErr)
		}
		s.logger.Warn("Removed an upload session file that is not a valid record",
			slog.String("path", filepath.Join(s.dir, name)),
			slog.Any("reason", err),
		)

		return nil, false, nil
	}

	return rec, true, nil
}

// deleteRecordForMount removes the record file name when it is one of the
// mount's, and reports whether it did.
func (s *SessionStore) deleteRecordForMount(root *fsroot.Root, name, mountID string) (bool, error) {
	rec, found, err := s.readRecord(root, name)
	if err != nil || !found {
		return false, err
	}
	if rec.MountID != mountID {
		return false, nil
	}
	if err := root.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("deleting session file %s: %w", name, err)
	}
	s.logger.Debug("deleted an upload session record of a removed mount",
		slog.String("local_path", rec.LocalPath),
		slog.String("mount_id", rec.MountID),
	)

	return true, nil
}

// RecordsForLocalPaths returns the record of every upload of one of
// localPaths, whatever drive and item it goes to; the records carry both, so
// the caller can drop each.
func (s *SessionStore) RecordsForLocalPaths(localPaths map[string]struct{}) ([]SessionRecord, error) {
	if len(localPaths) == 0 {
		return nil, nil
	}
	root, err := fsroot.Open(s.dir)
	if err != nil {
		return nil, fmt.Errorf("opening session root: %w", err)
	}

	entries, err := root.ReadDir("")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("reading session dir: %w", err)
	}

	var (
		records []SessionRecord
		errs    []error
	)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), sessionRecordSuffix) {
			continue
		}
		rec, found, readErr := s.readRecord(root, entry.Name())
		if readErr != nil {
			errs = append(errs, readErr)
			continue
		}
		if !found {
			continue
		}
		if _, ok := localPaths[rec.LocalPath]; ok {
			records = append(records, *rec)
		}
	}

	return records, errors.Join(errs...)
}

// CleanStale removes session files older than maxAge. It returns the number
// of files deleted and every file it could not check or delete, joined. Safe
// to call concurrently.
func (s *SessionStore) CleanStale(maxAge time.Duration) (int, error) {
	root, err := fsroot.Open(s.dir)
	if err != nil {
		return 0, fmt.Errorf("opening session root: %w", err)
	}

	entries, err := root.ReadDir("")
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return 0, nil
		}

		return 0, fmt.Errorf("reading session dir: %w", err)
	}

	return s.removeStaleEntries(root, entries, time.Now().Add(-maxAge))
}

// removeStaleEntries removes each session file among entries last written
// before cutoff and returns how many it removed. It goes on past a failure and
// returns every one joined, as DeleteForMount does, for the caller to report
// once; a file gone since the listing is not a failure.
func (s *SessionStore) removeStaleEntries(root *fsroot.Root, entries []os.DirEntry, cutoff time.Time) (int, error) {
	var errs []error
	deleted := 0

	for _, e := range entries {
		if e.IsDir() {
			continue
		}

		info, err := e.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("stating session file %s: %w", e.Name(), err))
			continue
		}

		if !info.ModTime().Before(cutoff) {
			continue
		}

		if err := root.Remove(e.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("deleting stale session file %s: %w", e.Name(), err))
			continue
		}

		s.logger.Debug("deleted stale upload session",
			slog.String("file", e.Name()),
			slog.Duration("age", time.Since(info.ModTime()).Truncate(time.Hour)),
		)

		deleted++
	}

	return deleted, errors.Join(errs...)
}

// recordKey is the key of the upload of the file at localPath, an absolute
// path, to an item. A create has one too once it made its item, so the
// overwrite that finishes it after a crash (R-5.2.4) finds the create's record
// under its own key.
func recordKey(localPath, itemID string) string {
	return itemID + ":" + localPath
}

// sessionKey produces a deterministic filename for a (driveID, key) pair.
// Uses length-prefixed driveID to prevent hash collisions from delimiter ambiguity
// (e.g., driveID="a:", key="b" vs driveID="a", key=":b").
func sessionKey(driveID, key string) string {
	h := sha256.Sum256(fmt.Appendf(nil, "%d:%s:%s", len(driveID), driveID, key))
	return fmt.Sprintf("%x", h) + sessionRecordSuffix
}

// filePath returns the absolute path to the session file for the given key.
func (s *SessionStore) filePath(driveID, key string) string {
	return filepath.Join(s.dir, sessionKey(driveID, key))
}
