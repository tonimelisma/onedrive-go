package logfile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/filelock"
	"github.com/tonimelisma/onedrive-go/internal/fsroot"
)

// Limits bound a log's disk use: the file is rotated before a write would
// take it past MaxBytes, and Rotations rotated files are kept beside it
// (name.1 the newest). The zero value never rotates.
type Limits struct {
	MaxBytes  int64
	Rotations int
}

// rotationRetryShare is the share of MaxBytes a log grows after a rotation
// that failed before the next one is tried, so a folder that refuses renames
// does not cost a failed rotation per record.
const rotationRetryShare = 4

// followInterval is how often a File checks that its path still names the
// file it holds. The check costs a hundred times the write, and a record
// written meanwhile goes to the file just rotated, so it is late there, not
// lost.
const followInterval = time.Second

// File is a log open for appending. Several processes write one log at the
// same time (a running watch and every other command), each through its own
// File, so a File checks every followInterval that the path still names the
// file it holds open, and follows a rotation another process, or a tool such
// as logrotate, made.
type File struct {
	root   *fsroot.Root
	name   string
	limits Limits
	now    func() time.Time

	// mu guards the fields below and keeps each record whole.
	mu   sync.Mutex
	file *os.File
	// retryAt is the size at which a rotation is tried again after one
	// failed; zero when the last one worked.
	retryAt int64
	// failureNoted is set once a failed rotation was recorded in the log, and
	// cleared by the next one that works.
	failureNoted bool
	// followedAt is when the path was last checked.
	followedAt time.Time
}

// Open creates or opens the log file at path in append mode, owner-only, and
// creates missing parent directories owner-only.
func Open(path string, limits Limits) (*File, error) {
	root, name, err := fsroot.OpenPath(path)
	if err != nil {
		return nil, fmt.Errorf("open log root: %w", err)
	}

	file, err := openAppend(root, name)
	if err != nil {
		return nil, err
	}

	return &File{root: root, name: name, limits: limits, now: time.Now, file: file, followedAt: time.Now()}, nil
}

// Write appends one record. A rotation that fails never loses the record: it
// goes to the file that is open, and the log itself says why it still grows.
func (f *File) Write(p []byte) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.file == nil {
		return 0, fmt.Errorf("write log file: %w", os.ErrClosed)
	}

	if err := f.prepare(int64(len(p))); err != nil {
		f.noteFailure(err)
	}

	n, err := f.file.Write(p)
	if err != nil {
		return n, fmt.Errorf("write log file: %w", err)
	}

	return n, nil
}

// Close closes the log. A second Close does nothing.
func (f *File) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()

	if f.file == nil {
		return nil
	}

	file := f.file
	f.file = nil
	if err := file.Close(); err != nil {
		return fmt.Errorf("close log file: %w", err)
	}

	return nil
}

// prepare makes the open file the one a record of size next belongs in.
func (f *File) prepare(next int64) error {
	held, err := f.file.Stat()
	if err != nil {
		return fmt.Errorf("check log file: %w", err)
	}
	if !held.Mode().IsRegular() {
		return nil
	}

	if now := f.now(); now.Sub(f.followedAt) >= followInterval {
		f.followedAt = now
		moved, err := f.movedAway(held)
		if err != nil {
			return err
		}
		if moved {
			return f.reopen()
		}
	}

	if !f.full(held.Size(), next) {
		return nil
	}

	if err := f.rotate(held); err != nil {
		f.retryAt = held.Size() + f.limits.MaxBytes/rotationRetryShare
		return err
	}
	f.retryAt = 0
	f.failureNoted = false

	return nil
}

// full reports whether a record of size next would take a log of size held
// past its limit. An empty log takes any record, so one longer than the
// limit is written whole.
func (f *File) full(held, next int64) bool {
	if f.limits.MaxBytes <= 0 || held == 0 {
		return false
	}

	return held+next > max(f.limits.MaxBytes, f.retryAt)
}

// movedAway reports whether the log's path no longer names the open file.
func (f *File) movedAway(held os.FileInfo) (bool, error) {
	named, err := f.root.Stat(f.name)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("check log file: %w", err)
	default:
		return !os.SameFile(held, named), nil
	}
}

// reopen moves the File to the file its path names now. The one it held
// stays open when the path cannot be opened.
func (f *File) reopen() error {
	next, err := openAppend(f.root, f.name)
	if err != nil {
		return err
	}

	previous := f.file
	f.file = next
	if err := previous.Close(); err != nil {
		return fmt.Errorf("close rotated log file: %w", err)
	}

	return nil
}

// rotate renames the log and its rotations one step on and opens a fresh
// log. Only the process that holds the lock beside the log renames: one that
// finds it taken goes on writing where it is, and follows the rotation at its
// next record. The path is checked again under the lock, since another
// process may have rotated between the size check and the lock.
func (f *File) rotate(held os.FileInfo) (err error) {
	// The leading dot keeps the lock out of ownedLogName, so retention never
	// removes a lock another process holds.
	lock, err := f.root.OpenFile("."+f.name+".lock", os.O_CREATE|os.O_RDWR, filePerm)
	if err != nil {
		return fmt.Errorf("open log rotation lock: %w", err)
	}
	defer func() {
		// Closing the descriptor releases the lock.
		if closeErr := lock.Close(); closeErr != nil {
			err = errors.Join(err, fmt.Errorf("close log rotation lock: %w", closeErr))
		}
	}()

	locked, err := filelock.TryLock(nil, int(lock.Fd()))
	if err != nil && !filelock.IsUnsupported(err) {
		return fmt.Errorf("lock log rotation: %w", err)
	}
	if err == nil && !locked {
		return nil
	}

	moved, err := f.movedAway(held)
	if err != nil {
		return err
	}
	if !moved {
		if err := f.shiftRotations(); err != nil {
			return err
		}
	}

	return f.reopen()
}

// shiftRotations renames each rotation to the next number, dropping the
// oldest, and the log to the first.
func (f *File) shiftRotations() error {
	if f.limits.Rotations <= 0 {
		if err := f.root.Remove(f.name); err != nil {
			return fmt.Errorf("remove full log file: %w", err)
		}

		return nil
	}

	for i := f.limits.Rotations - 1; i >= 1; i-- {
		err := f.root.Rename(f.rotation(i), f.rotation(i+1))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("rotate log file: %w", err)
		}
	}
	if err := f.root.Rename(f.name, f.rotation(1)); err != nil {
		return fmt.Errorf("rotate log file: %w", err)
	}

	return nil
}

func (f *File) rotation(i int) string {
	return f.name + "." + strconv.Itoa(i)
}

// noteFailure records in the log itself, once until a rotation works again,
// why it is not being rotated: the logger that would carry the report is the
// one writing here. The record has the shape of the JSON lines around it.
func (f *File) noteFailure(cause error) {
	if f.failureNoted {
		return
	}
	f.failureNoted = true

	line, err := json.Marshal(struct {
		Time  time.Time `json:"time"`
		Level string    `json:"level"`
		Msg   string    `json:"msg"`
		Error string    `json:"error"`
	}{Time: f.now(), Level: "WARN", Msg: "could not rotate the log file; it keeps growing", Error: cause.Error()})
	if err != nil {
		return
	}
	// The record that follows meets the same file, and its write error is
	// the one returned.
	_, _ = f.file.Write(append(line, '\n')) //nolint:errcheck // see above
}
