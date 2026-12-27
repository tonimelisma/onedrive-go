// The full scan's hash phase.

package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	stdsync "sync"
	"sync/atomic"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// hashJob describes a file that needs hashing during FullScan phase 2.
type hashJob struct {
	fsPath string
	row    syncdomain.LocalStateRow // the walk's row, still without its hash
	isNew  bool                     // true for creates, false for modifies
}

// hashPhase hashes the jobs on at most checkWorkers goroutines and returns a
// row for every hashed file, the ones whose content differs from the
// synced state, and the skipped items of files that could not be read or
// whose hashing panicked: one corrupted file cannot end the scan. It fails
// only when ctx is canceled before every job has started.
func (o *LocalObserver) hashPhase(
	ctx context.Context, jobs []hashJob,
) (*hashPhaseResults, error) {
	workers := max(1, o.checkWorkers)
	start := o.clock.Now()

	o.logger.Debug("starting parallel hash phase",
		slog.Int("jobs", len(jobs)),
		slog.Int("workers", workers),
	)

	hashFn := o.hooks.HashFile
	if hashFn == nil {
		hashFn = driveops.ComputeQuickXorHashContext
	}

	results := &hashPhaseResults{}
	recorder := newHashCacheRecorder(o.hashCache, o.logger)
	defer recorder.flush(ctx)

	err := o.runHashWorkers(ctx, jobs, workers, hashFn, results, recorder)
	o.logger.Debug("parallel hash phase finished",
		slog.Int("jobs", len(jobs)),
		slog.Int("hashed", len(results.rows)),
		slog.Int("new_or_changed", len(results.changed)),
		slog.Int("skipped", len(results.skipped)),
		slog.Bool("canceled", err != nil),
		slog.Duration("elapsed", o.clock.Now().Sub(start)),
	)
	if err != nil {
		return nil, fmt.Errorf("syncobserve: hash phase: %w", err)
	}

	return results, nil
}

// hashPhaseResults collects what the hash workers find. mu guards the three
// slices; skip and keep are its only holders and release it with defer: a
// worker's panic boundary records the file through skip, and would wait
// forever on a lock a panic left held.
type hashPhaseResults struct {
	mu      stdsync.Mutex // guards changed, rows and skipped
	changed []syncdomain.LocalStateRow
	rows    []syncdomain.LocalStateRow
	skipped []syncdomain.SkippedItem
}

func (r *hashPhaseResults) skip(item syncdomain.SkippedItem) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.skipped = append(r.skipped, item)
}

func (r *hashPhaseResults) keep(row *syncdomain.LocalStateRow, changed bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if changed {
		r.changed = append(r.changed, *row)
	}
	r.rows = append(r.rows, *row)
}

// runHashWorkers hashes every job on a goroutine of its own, started through
// the observer's clock so a test that owns the clock owns the scan's
// goroutines (SyncClock.Go), with at most workers running at once (the
// slots channel), and waits for every started worker before it returns.
// A canceled ctx stops it starting workers and is its error; a worker that
// starts after the cancel hashes nothing. The workers' own failures are
// findings in results, never an error.
func (o *LocalObserver) runHashWorkers(
	ctx context.Context,
	jobs []hashJob,
	workers int,
	hashFn func(context.Context, string) (string, error),
	results *hashPhaseResults,
	recorder *hashCacheRecorder,
) error {
	slots := make(chan struct{}, workers)
	var running stdsync.WaitGroup
	var canceled atomic.Bool

	for _, job := range jobs {
		// A slot freed by a worker that saw the cancel must not start the
		// next job, so the cancel is checked again once a slot is taken.
		select {
		case slots <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			canceled.Store(true)
			break
		}

		running.Add(1)
		o.clock.Go(func() {
			defer running.Done()
			defer func() { <-slots }()
			// Recover from panics in hash computation (e.g., corrupt file
			// triggering a nil dereference in the hash library). Convert to
			// SkippedItem so the rest of the scan completes normally.
			defer func() {
				if r := recover(); r != nil {
					panicErr := panicguard.Recovered(o.logger, "while hashing "+job.row.Path, r,
						slog.String("path", job.row.Path))
					results.skip(syncdomain.SkippedItem{
						Path:   job.row.Path,
						Reason: syncdomain.IssueHashError,
						Detail: panicErr.Error(),
					})
				}
			}()

			if ctx.Err() != nil {
				canceled.Store(true)
				return
			}
			o.hashJobResult(ctx, &job, hashFn, results, recorder)
		})
	}

	running.Wait()
	if canceled.Load() {
		return fmt.Errorf("start hash workers: %w", ctx.Err())
	}

	return nil
}

// hashJobResult hashes one job's file and records its row, also as a
// change when the content is new or differs from the synced state. A file it cannot read
// keeps an empty hash; a read failure other than "not found" is also a
// skipped item, so the empty hash does not read as a content change.
func (o *LocalObserver) hashJobResult(
	ctx context.Context,
	job *hashJob,
	hashFn func(context.Context, string) (string, error),
	results *hashPhaseResults,
	recorder *hashCacheRecorder,
) {
	hash, err := hashFn(ctx, job.fsPath)
	if err != nil {
		// Debug: this repeats on every safety scan for a file that
		// stats but cannot be opened. An unreadable file is recorded
		// as a skipped item instead, reported once and in `status`.
		o.scanLog.unreadable.Add(1)
		o.logSkip("hash computation failed, emitting event with empty hash", job.row.Path, slog.Any("error", err))
		switch {
		case errors.Is(err, os.ErrPermission):
			results.skip(syncdomain.SkippedItem{
				Path:   job.row.Path,
				Reason: syncdomain.IssueLocalReadDenied,
				Detail: "file not readable (check filesystem permissions)",
			})
		case !errors.Is(err, os.ErrNotExist):
			// An I/O error is not a content change: without the
			// issue the empty hash would read as "changed", and an
			// upload that failed the same way would be planned on
			// every pass. The issue makes the path
			// unavailable truth.
			results.skip(syncdomain.SkippedItem{
				Path:   job.row.Path,
				Reason: syncdomain.IssueHashError,
				Detail: fmt.Sprintf("could not read the file to check its content (%v)", err),
			})
		}
	}

	row := job.row
	row.Hash = hash

	// For modifies: check if hash matches the synced state (no real change).
	if !job.isNew && hash != "" {
		if existing, found := o.synced.GetByPath(job.row.Path); found && hash == existing.LocalHash {
			results.keep(&row, false)
			o.scanLog.sameContent.Add(1)
			return
		}
	}

	recorder.addJob(ctx, job, hash)
	if err == nil {
		msg := "a local file's content changed"
		if job.isNew {
			msg = "found a new local file"
		}
		o.logScanChange(msg, job.row.Path, hash, slog.Int64("size", job.row.Size), slog.String("hash", hash))
	}

	results.keep(&row, true)
}
