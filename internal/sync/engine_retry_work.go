package sync

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// retryWork is the engine's one path to the retry_work table, which is the
// one authority for retry work. rows is a cache of the table for this run's
// decisions (admission reads it): it is written only here, and only
// from what a store call returned, so it never becomes a second authority.
// Nothing else in the engine calls a retry_work mutator of the store, which a
// test holds to the sources (TestRetryWork_IsTheOnlyEngineWriterOfRetryWork).
// Owned by the goroutine that runs the engine's RunOnce or RunWatch.
type retryWork struct {
	rows map[syncdecide.Task]syncstore.RetryWorkRow
	// installed is set once a plan has installed the cache; before that the
	// cache holds only what this run wrote, so it is not compared with the
	// store (matchesStore).
	installed bool
	// waitsAsStale is the work this run has warned about: it keeps going stale and
	// waits (recordStaleTry). It is forgotten with the row.
	waitsAsStale map[syncdecide.Task]bool
}

// install replaces the cache with the rows the store listed for a plan.
func (w *retryWork) install(rows []syncstore.RetryWorkRow) {
	w.rows = make(map[syncdecide.Task]syncstore.RetryWorkRow, len(rows))
	w.installed = true
	for i := range rows {
		w.rows[rows[i].Task] = rows[i]
	}
}

// startsCondition reports whether a failure of task for condition is the first: the
// retry work does not hold that condition yet.
func (w *retryWork) startsCondition(task syncdecide.Task, condition syncdomain.IssueType) bool {
	row, held := w.rows[task]
	return !held || row.ConditionType != condition
}

// due is when the work of task is due again, no time without a row.
func (w *retryWork) due(task syncdecide.Task) time.Time {
	row, ok := w.rows[task]
	if !ok {
		return time.Time{}
	}

	return row.Due()
}

// cache records row as the store returned it.
func (w *retryWork) cache(row *syncstore.RetryWorkRow) {
	if w.rows == nil {
		w.rows = make(map[syncdecide.Task]syncstore.RetryWorkRow)
	}
	w.rows[row.Task] = *row
}

// recordFailure records a failure of failure.Work and returns the row the
// store holds afterwards.
func (w *retryWork) recordFailure(
	ctx context.Context,
	store *syncstore.SyncStore,
	failure *syncstore.RetryWorkFailure,
	delay func(int) time.Duration,
) (*syncstore.RetryWorkRow, error) {
	row, err := store.RecordRetryWorkFailure(ctx, failure, delay)
	if err != nil {
		return nil, fmt.Errorf("record retry_work failure for %s: %w", failure.Work.Path, err)
	}
	if row == nil {
		return nil, fmt.Errorf("record retry_work failure for %s: missing persisted row", failure.Work.Path)
	}
	w.cache(row)

	return row, nil
}

// startsToWaitAsStale reports whether row, of a try refused as stale, is the first
// in this run that has the step wait.
func (w *retryWork) startsToWaitAsStale(row *syncstore.RetryWorkRow) bool {
	if row.AttemptCount <= staleTriesAtOnce || w.waitsAsStale[row.Task] {
		return false
	}
	if w.waitsAsStale == nil {
		w.waitsAsStale = map[syncdecide.Task]bool{}
	}
	w.waitsAsStale[row.Task] = true

	return true
}

// resolve deletes work's row after its action succeeded, and drops the
// cached row whether or not the store had one.
func (w *retryWork) resolve(
	ctx context.Context, store *syncstore.SyncStore, work syncstore.RetryWork,
) (*syncstore.RetryWorkRow, bool, error) {
	row, found, err := store.ResolveRetryWork(ctx, work)
	if err != nil {
		return nil, false, fmt.Errorf("resolve retry_work for %s: %w", work.Path, err)
	}
	delete(w.rows, work.Task)
	delete(w.waitsAsStale, work.Task)

	return row, found, nil
}

// prune deletes the rows of work no current action names, in the store and
// then in the cache, and returns the paths no upload is going on with: those of
// work sync gave up, and of an upload whose file has another path by now.
// The caller ends their upload sessions. The store's answer
// decides, not the cache: a one-shot run prunes before any plan installed it.
func (w *retryWork) prune(ctx context.Context, store *syncstore.SyncStore, keep []syncstore.RetryWork) ([]string, error) {
	pruned, err := store.PruneRetryWorkToCurrentActions(ctx, keep)
	if err != nil {
		return nil, fmt.Errorf("prune retry_work to current actions: %w", err)
	}
	kept := make(map[syncdecide.Task]syncstore.RetryWorkRow, len(keep))
	for _, key := range keep {
		if row, cached := w.rows[key.Task]; cached {
			row.Path, row.OldPath = key.Path, key.OldPath
			kept[key.Task] = row
		}
	}
	w.rows = kept
	maps.DeleteFunc(w.waitsAsStale, func(task syncdecide.Task, _ bool) bool { _, planned := kept[task]; return !planned })
	// The step of an upload changes when OneDrive gets the file it did not have.
	uploads := map[string]bool{}
	for _, key := range keep {
		uploads[key.Path] = uploads[key.Path] || key.Sends()
	}
	var prunedUploads []string
	for _, key := range pruned {
		if key.Sends() && !uploads[key.Path] {
			prunedUploads = append(prunedUploads, key.Path)
		}
	}

	return prunedUploads, nil
}

// matchesStore reports the first difference between the cache and rows, the
// store's listing, or nil when they agree. A cache no plan has installed is
// not compared.
func (w *retryWork) matchesStore(rows []syncstore.RetryWorkRow) error {
	if !w.installed {
		return nil
	}
	if len(rows) != len(w.rows) {
		return fmt.Errorf("retry_work cache holds %d rows, the store %d", len(w.rows), len(rows))
	}
	for i := range rows {
		cached, ok := w.rows[rows[i].Task]
		if !ok {
			return fmt.Errorf("retry_work cache lacks the store's row for %s", rows[i].Path)
		}
		if cached != rows[i] {
			return fmt.Errorf("retry_work cache row for %s differs from the store's", rows[i].Path)
		}
	}

	return nil
}
