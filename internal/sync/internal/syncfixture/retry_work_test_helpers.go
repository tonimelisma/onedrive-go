package syncfixture

import (
	"hash/fnv"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ItemAt is the item a test's store or plan has at path: the same number for
// the same path, wherever the test names it.
func ItemAt(path string) int64 {
	h := fnv.New32a()
	h.Write([]byte(path)) // a hash never fails to write

	return int64(h.Sum32()) + 1
}

func TestRetryWork(path string, oldPath string, actionType syncdomain.ActionType) syncdomain.RetryWork {
	return syncdomain.RetryWork{
		Item:       ItemAt(path),
		Path:       path,
		OldPath:    oldPath,
		ActionType: actionType,
	}
}

func TestRetryWorkFailure(path string, oldPath string, actionType syncdomain.ActionType) *syncdomain.RetryWorkFailure {
	return &syncdomain.RetryWorkFailure{
		Work: TestRetryWork(path, oldPath, actionType),
	}
}

func TestRetryWorkRow(path string, oldPath string, actionType syncdomain.ActionType) syncdomain.RetryWorkRow {
	return syncdomain.RetryWorkRow{
		Item:       ItemAt(path),
		Path:       path,
		OldPath:    oldPath,
		ActionType: actionType,
	}
}
