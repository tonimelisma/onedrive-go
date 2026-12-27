package syncobserve

import (
	"errors"
	"fmt"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Cross-platform smoke tests: verify inotify functions compile and don't panic.

// Validates: R-2.8.22
//
// Every limit says what the user can do about it, however the error is wrapped.
func TestWatchLimit_SaysWhatLiftsIt(t *testing.T) {
	t.Parallel()

	for err, fix := range map[error]string{
		syscall.ENOSPC:             "max_user_watches",
		syscall.EMFILE:             "ulimit -n",
		syscall.ENFILE:             "ulimit -n",
		syscall.ENOMEM:             "free memory",
		errDescriptorBudget:        "ulimit -n",
		syscall.EPERM:              "",
		errors.New("not possible"): "",
	} {
		limit, said := WatchLimit(fmt.Errorf("watch %q: %w", "/x", err))
		assert.Equal(t, fix == "", limit == "", err)
		assert.Equal(t, fix == "", said == "", err)
		assert.Contains(t, said, fix, err)
	}
}
