package config

import (
	"errors"
	"io/fs"
	"syscall"
)

// ErrInvalidConfig marks a failure that lasts until somebody changes the
// configuration, or the catalog or a saved sign-in beside it: what was read is
// no config or catalog, a value failed validation, a drive selector matched
// nothing, or the path to read cannot be read as it stands (MarkFailedRead).
// Callers branch on it with errors.Is (the CLI exits 78, EX_CONFIG, so a
// service manager does not restart a run that would fail the same way). The
// wrapped error's text is unchanged.
var ErrInvalidConfig = errors.New("invalid configuration")

// invalidConfigError tags err as ErrInvalidConfig without changing its text
// or hiding its chain from errors.Is/As.
type invalidConfigError struct {
	err error
}

func (e *invalidConfigError) Error() string { return e.err.Error() }

func (e *invalidConfigError) Unwrap() error { return e.err }

func (e *invalidConfigError) Is(target error) bool { return target == ErrInvalidConfig }

// MarkFailedRead judges a config file, a catalog, a saved sign-in or a sync folder that
// could not be read or looked at. An answer about the path itself lasts until somebody
// changes it, so it is ErrInvalidConfig: the right is denied, something else stands
// there or on the way, a link leads back to itself, or no file can have that name.
// Every other failure (a failing disk, no free file handle) says nothing about the
// path or the content, and the next read may succeed.
func MarkFailedRead(err error) error {
	errno, _ := errors.AsType[syscall.Errno](err)
	switch {
	case errors.Is(err, fs.ErrPermission),
		errno == syscall.ENOTDIR, errno == syscall.EISDIR, errno == syscall.ELOOP,
		errno == syscall.ENAMETOOLONG, errno == syscall.EINVAL:
		return markInvalidConfig(err)
	default:
		return err
	}
}

// markInvalidConfig tags a failure at the place that judged what was read. It
// is idempotent, so entrypoints that call one another do not stack tags.
func markInvalidConfig(err error) error {
	if err == nil || errors.Is(err, ErrInvalidConfig) {
		return err
	}

	return &invalidConfigError{err: err}
}
