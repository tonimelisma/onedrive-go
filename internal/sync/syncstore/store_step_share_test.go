package syncstore

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	stdsync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// holdWriter has one write stay in its transaction until released, so that
// others have to wait.
func holdWriter(t *testing.T, store *SyncStore) (release func()) {
	t.Helper()

	began, let, ended := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		ended <- store.shareTx(&stepWrite{ctx: context.WithoutCancel(t.Context()), write: func(context.Context, sqlTxRunner) error {
			close(began)
			<-let

			return nil
		}})
	}()
	<-began

	return func() {
		close(let)
		require.NoError(t, <-ended)
	}
}

func waitForWaiting(t *testing.T, store *SyncStore, count int) {
	t.Helper()

	waiting := func() int {
		store.stepWrites.mu.Lock()
		defer store.stepWrites.mu.Unlock()

		return len(store.stepWrites.waiting)
	}
	for waiting() != count {
		runtime.Gosched()
	}
}

func insertPath(path string) func(context.Context, sqlTxRunner) error {
	return func(ctx context.Context, tx sqlTxRunner) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO local_state (path, item_type) VALUES (?, 'file')`, path); err != nil {
			return fmt.Errorf("insert %s: %w", path, err)
		}

		return nil
	}
}

func countPaths(t *testing.T, store *SyncStore) (count int) {
	t.Helper()
	require.NoError(t, store.db.QueryRowContext(t.Context(), `SELECT COUNT(*) FROM local_state`).Scan(&count))

	return count
}

// Steps that end while another is written share the next transaction. One that
// cannot be written fails alone, for its own reason.
//
// Validates: R-2.5.7
//
//stress:repeat
func TestShareTx_WritesWhatWaitsTogetherAndFailsOneByOne(t *testing.T) {
	t.Parallel()

	for _, broken := range []bool{false, true} {
		t.Run(fmt.Sprintf("one is broken %t", broken), func(t *testing.T) {
			t.Parallel()

			store := newTestStore(t)
			errBroken := errors.New("broken")
			release := holdWriter(t, store)
			const writers = 6
			var (
				group    stdsync.WaitGroup
				mu       stdsync.Mutex
				inOne    = map[sqlTxRunner]int{}
				failures [writers]error
			)
			for i := range writers {
				group.Go(func() {
					write := insertPath(fmt.Sprintf("f%d", i))
					failures[i] = store.shareTx(&stepWrite{ctx: t.Context(), write: func(ctx context.Context, tx sqlTxRunner) error {
						mu.Lock()
						inOne[tx]++
						mu.Unlock()
						if broken && i == 3 {
							return errBroken
						}

						return write(ctx, tx)
					}})
				})
			}
			waitForWaiting(t, store, writers)
			release()
			group.Wait()

			for i, err := range failures {
				if broken && i == 3 {
					require.ErrorIs(t, err, errBroken)
				} else {
					require.NoError(t, err)
				}
			}
			if broken {
				assert.Equal(t, writers-1, countPaths(t, store))
			} else {
				assert.Len(t, inOne, 1, "one transaction for all")
				assert.Equal(t, writers, countPaths(t, store))
			}
			require.NoError(t, store.shareTx(&stepWrite{ctx: t.Context(), write: insertPath("after")}))
		})
	}
}

// A step whose run ends while it waits is not written, and nobody waits for it.
//
// Validates: R-2.5.7
//
//stress:repeat
func TestShareTx_AStepThatIsCanceledWhileItWaitsIsNotWritten(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	release := holdWriter(t, store)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- store.shareTx(&stepWrite{ctx: ctx, write: insertPath("canceled")}) }()
	waitForWaiting(t, store, 1)
	cancel()
	require.ErrorIs(t, <-ended, context.Canceled)
	release()
	require.NoError(t, store.shareTx(&stepWrite{ctx: t.Context(), write: insertPath("next")}))
	assert.Equal(t, 1, countPaths(t, store))
}

// Steps that end while another process holds the store wait for it together: when
// the wait is over, it is over for all of them.
//
// Validates: R-2.5.2
func TestShareTx_StepsWaitForAnotherConnectionOnce(t *testing.T) {
	t.Parallel()

	const steps, wait = 6, time.Second
	store, _ := storeHeldByAnother(t)
	_, err := store.db.ExecContext(t.Context(), fmt.Sprintf(`PRAGMA busy_timeout = %d`, wait.Milliseconds()))
	require.NoError(t, err)
	ended := make(chan error, steps)
	asked := time.Now()
	for i := range steps {
		go func() {
			ended <- store.shareTx(&stepWrite{ctx: t.Context(), write: insertPath(fmt.Sprintf("step-%d", i))})
		}()
	}
	for range steps {
		require.ErrorContains(t, synctest.ReceiveWithin(t, ended, "a step"), "database is locked")
	}
	assert.Less(t, time.Since(asked), 2*wait)
}

// The transaction of several steps cannot begin once the step that writes it is
// stopped. That is no word on the store: the others are written.
func TestShareTx_AStoppedStepStopsNoOther(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	other := &stepWrite{ctx: t.Context(), write: insertPath("other"), turn: make(chan stepTurn, 1)}
	store.stepWrites.waiting = []*stepWrite{other}
	stopped, stop := context.WithCancel(t.Context())
	stop()

	require.ErrorIs(t, store.shareTx(&stepWrite{ctx: stopped, write: insertPath("stopped")}), context.Canceled)
	require.Equal(t, stepWritten, synctest.ReceiveWithin(t, other.turn, "the other step"))
	require.NoError(t, other.err)
}
