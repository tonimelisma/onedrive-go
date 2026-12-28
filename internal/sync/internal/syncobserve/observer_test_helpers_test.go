package syncobserve

import (
	"context"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// observerTestClock is the observer-side counterpart to ManualClock: one clock
// value supplying whatever a test needs to control, with the real clock behind
// it for everything else. Tests set only the hooks they care about, so a test
// that controls the safety-scan tick still gets coherent timers and sleeps
// rather than a mix of controlled and wall-clock time.
type observerTestClock struct {
	syncdomain.SyncClock

	// tickCh, when non-nil, backs every ticker this clock hands out.
	tickCh <-chan time.Time
	// sleep, when non-nil, replaces the real sleep.
	sleep func(context.Context, time.Duration) error
	// afterFunc, when non-nil, replaces the real delayed callback.
	afterFunc func(time.Duration, func()) syncdomain.SyncTimer
}

func newObserverTestClock() *observerTestClock {
	return &observerTestClock{SyncClock: syncdomain.RealClock{}}
}

// fixedTicker delivers on a channel the test owns and ignores its interval.
type fixedTicker struct {
	ch <-chan time.Time
}

func (t *fixedTicker) Chan() <-chan time.Time { return t.ch }

func (t *fixedTicker) Stop() {}

func (c *observerTestClock) NewTicker(interval time.Duration) syncdomain.SyncTicker {
	if c.tickCh != nil {
		return &fixedTicker{ch: c.tickCh}
	}

	return c.SyncClock.NewTicker(interval)
}

func (c *observerTestClock) Sleep(ctx context.Context, delay time.Duration) error {
	if c.sleep != nil {
		return c.sleep(ctx, delay)
	}

	//nolint:wrapcheck // decorator delegates to the wrapped clock; adding context here would attribute the failure to the test seam rather than the clock that produced it
	return c.SyncClock.Sleep(ctx, delay)
}

func (c *observerTestClock) AfterFunc(delay time.Duration, fn func()) syncdomain.SyncTimer {
	if c.afterFunc != nil {
		return c.afterFunc(delay, fn)
	}

	return c.SyncClock.AfterFunc(delay, fn)
}

// rootWatchForTest is a watch of the drive obs reads, as the engine builds one.
func rootWatchForTest(
	obs *RemoteObserver, position string, batches chan<- RemoteObservationBatch, interval time.Duration, wake <-chan struct{},
) *RootWatch {
	return NewRootWatch(&RootWatchInputs{
		Observe: func(ctx context.Context, position string, whole bool, refused error) (RemoteObservationBatch, error) {
			window, err := obs.ChangeList(ctx, position)
			batch := RemoteObservationBatch{Observed: window.Items, ShortcutTopology: window.Topology}
			if whole {
				batch.Covers = syncdomain.ResyncKindOf(refused).Extent()
			}
			if window.Reported > 0 || window.Topology.ShouldApply() {
				batch.CursorToken = window.Position
			}

			return batch, err
		},
		UntilFullCheck: func(context.Context) (time.Duration, error) { return time.Hour, nil },
		Position:       position,
		Batches:        batches,
		Interval:       interval,
		Wake:           wake,
		Subject:        "OneDrive",
		Logger:         obs.logger,
		Clock:          obs.clock,
	})
}

// relistsWith has watch list everything with relist.
func relistsWith(watch *RootWatch, relist func(syncdomain.Extent) (RemoteObservationBatch, error)) {
	observe := watch.in.Observe
	watch.in.Observe = func(ctx context.Context, position string, whole bool, refused error) (RemoteObservationBatch, error) {
		if whole {
			return relist(syncdomain.ResyncKindOf(refused).Extent())
		}

		return observe(ctx, position, whole, refused)
	}
}
