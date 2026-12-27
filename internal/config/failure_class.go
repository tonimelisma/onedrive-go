package config

import (
	"errors"
	"io/fs"
)

// ErrInvalidConfig marks a failure that lasts until somebody changes the
// configuration or the catalog beside it: what was read is no config or
// catalog, a value failed validation, a drive selector matched nothing, or the
// right to read is denied (markFailedRead). Callers branch on it with errors.Is
// (the CLI exits 78, EX_CONFIG, so a service manager does not restart a run
// that would fail the same way). The wrapped error's text is unchanged.
var ErrInvalidConfig = errors.New("invalid configuration")

// invalidConfigError tags err as ErrInvalidConfig without changing its text
// or hiding its chain from errors.Is/As.
type invalidConfigError struct {
	err error
}

func (e *invalidConfigError) Error() string { return e.err.Error() }

func (e *invalidConfigError) Unwrap() error { return e.err }

func (e *invalidConfigError) Is(target error) bool { return target == ErrInvalidConfig }

// markFailedRead judges a config file, a catalog or a sync folder that could
// not be read or looked at. A failed read says nothing about the content, and
// the next one may succeed, so it is not ErrInvalidConfig. A denied right is:
// it lasts until somebody changes it.
func markFailedRead(err error) error {
	if errors.Is(err, fs.ErrPermission) {
		return markInvalidConfig(err)
	}

	return err
}

// markInvalidConfig tags a failure at the place that judged what was read. It
// is idempotent, so entrypoints that call one another do not stack tags.
func markInvalidConfig(err error) error {
	if err == nil || errors.Is(err, ErrInvalidConfig) {
		return err
	}

	return &invalidConfigError{err: err}
}
