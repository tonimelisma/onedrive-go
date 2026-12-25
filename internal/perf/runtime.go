package perf

import (
	"context"
	"sync"
)

type Runtime struct {
	collector *Collector
	// captureMu is held for the length of a profile capture, so one runs at a
	// time. It guards no field.
	captureMu sync.Mutex

	// mu guards mounts, which per-mount collectors register into.
	mu     sync.RWMutex
	mounts map[string]*Collector
}

func NewRuntime(parent *Collector) *Runtime {
	return &Runtime{
		collector: NewCollector(parent),
		mounts:    make(map[string]*Collector),
	}
}

func (r *Runtime) Collector() *Collector {
	if r == nil {
		return nil
	}

	return r.collector
}

func (r *Runtime) RegisterMount(mountID string) *Collector {
	if r == nil {
		return nil
	}

	collector := NewCollector(r.collector)

	r.mu.Lock()
	r.mounts[mountID] = collector
	r.mu.Unlock()

	return collector
}

func (r *Runtime) RemoveMount(mountID string) {
	if r == nil {
		return
	}

	r.mu.Lock()
	delete(r.mounts, mountID)
	r.mu.Unlock()
}

func (r *Runtime) SnapshotByMount() map[string]Snapshot {
	if r == nil {
		return nil
	}

	r.mu.RLock()
	defer r.mu.RUnlock()

	snapshots := make(map[string]Snapshot, len(r.mounts))
	for mountID, collector := range r.mounts {
		snapshots[mountID] = collector.Snapshot()
	}

	return snapshots
}

func (r *Runtime) AggregateSnapshot() Snapshot {
	if r == nil {
		return Snapshot{}
	}

	return r.collector.Snapshot()
}

func (r *Runtime) Capture(ctx context.Context, opts CaptureOptions) (CaptureResult, error) {
	if r == nil {
		return CaptureResult{}, ErrCaptureUnavailable
	}

	if !r.captureMu.TryLock() {
		return CaptureResult{}, ErrCaptureInProgress
	}
	defer r.captureMu.Unlock()

	return captureBundle(ctx, opts, r)
}
