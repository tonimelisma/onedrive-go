package multisync

import (
	"cmp"
	"slices"
)

// WatchLifecyclePhase is one transition of a running watch, reported so the
// CLI can tell a service manager (sd_notify READY/RELOADING/STOPPING).
type WatchLifecyclePhase uint8

const (
	// WatchReady: startup finished and every drive that could start is
	// running its watchers.
	WatchReady WatchLifecyclePhase = iota + 1
	// WatchReloading: a config reload started.
	WatchReloading
	// WatchReloaded: a reload finished; Reload says what it did. A reload
	// that ends the watch, because a drive it had to stop did not stop,
	// reports no Reloaded; WatchStopping follows.
	WatchReloaded
	// WatchStopping: the watch loop is shutting down.
	WatchStopping
	// WatchSignInSaveChanged: the set of sign-in files whose refreshed
	// sign-in could not be saved changed; UnsavedSignIns is the new set,
	// empty once every save succeeded.
	WatchSignInSaveChanged
	// WatchDrivesChanged: a drive of the running watch stopped, started or
	// could not start, without a reload; the event carries the drives as they
	// are now.
	WatchDrivesChanged
)

// ReloadOutcome is what a finished reload did with the config. A consumer
// switches on it rather than inferring the outcome from Err, so a new kind of
// outcome cannot be reported as one it is not.
type ReloadOutcome uint8

const (
	// ReloadApplied: the config was applied; SyncRoots, Skipped and Paused
	// describe the drives under it.
	ReloadApplied ReloadOutcome = iota + 1
	// ReloadKeptPreviousSettings: the config would not load or compile, so
	// nothing changed and the drives keep their previous settings; Err says
	// why.
	ReloadKeptPreviousSettings
)

// WatchLifecycleEvent is delivered to OrchestratorConfig.WatchLifecycle.
type WatchLifecycleEvent struct {
	Phase WatchLifecyclePhase
	// Reload is set on WatchReloaded only.
	Reload ReloadOutcome
	// SyncRoots, Skipped, Stopped and Paused are the drives as they are now, on
	// Ready, DrivesChanged and an applied Reloaded. SyncRoots are the local roots
	// of the standalone drives that run, sorted.
	SyncRoots []string
	// Skipped are the selected drives that could not start, Stopped those that
	// ran, stopped with the error named and wait to be started again.
	Skipped, Stopped []MountStartupResult
	// Paused are the selected drives that are paused. A watch whose drives are
	// all paused is Ready with no SyncRoots and every drive here.
	Paused []MountStartupResult
	// Err is the reason of a Reloaded that kept the previous settings.
	Err error
	// UnsavedSignIns are the sign-in files whose refreshed sign-in could not
	// be saved, sorted, on WatchSignInSaveChanged only.
	UnsavedSignIns []string
}

// emitWatchLifecycle reports a transition that does not say how the drives are.
// Like emitWatchDrives it runs on the RunWatch goroutine.
func (o *Orchestrator) emitWatchLifecycle(event *WatchLifecycleEvent) {
	if o.cfg.WatchLifecycle != nil {
		o.cfg.WatchLifecycle(event)
	}
}

// emitWatchDrives reports a transition with the drives as they are now: runners
// are those that run, and the watch's report memory has the others, as it
// announced them. A DrivesChanged that says what the last event said is not sent.
func (o *Orchestrator) emitWatchDrives(event *WatchLifecycleEvent, runners map[mountID]*watchRunner) {
	if o.cfg.WatchLifecycle == nil {
		return
	}

	reports := o.watchReports()
	for _, wr := range runners {
		if wr.mount.kind() == MountKindStandalone {
			event.SyncRoots = append(event.SyncRoots, wr.mount.syncRoot())
		}
	}
	slices.Sort(event.SyncRoots)
	for key := range reports.announcedStartFailures {
		event.Skipped = append(event.Skipped, reports.announcedStartFailures[key].result)
	}
	for id, state := range reports.restarts {
		_, failedToStart := reports.announcedStartFailures[id.String()]
		if state.stopped != nil && runners[id] == nil && !failedToStart {
			event.Stopped = append(event.Stopped, *state.stopped)
		}
	}
	for _, results := range [][]MountStartupResult{event.Skipped, event.Stopped} {
		slices.SortFunc(results, func(a, b MountStartupResult) int {
			return cmp.Or(cmp.Compare(a.SelectionIndex, b.SelectionIndex), cmp.Compare(startupResultKey(&a), startupResultKey(&b)))
		})
	}
	event.Paused = reports.paused

	if event.Phase == WatchDrivesChanged && saysTheSameOfDrives(event, &reports.drivesSaid) {
		return
	}
	reports.drivesSaid = *event
	o.cfg.WatchLifecycle(event)
}

// saysTheSameOfDrives reports whether both events describe the same drives, each
// stopped or not started for the same reason in words.
func saysTheSameOfDrives(a, b *WatchLifecycleEvent) bool {
	same := func(a, b []MountStartupResult) bool {
		return slices.EqualFunc(a, b, func(a, b MountStartupResult) bool {
			return startupResultKey(&a) == startupResultKey(&b) && a.Status == b.Status && errorText(a.Err) == errorText(b.Err)
		})
	}

	return slices.Equal(a.SyncRoots, b.SyncRoots) &&
		same(a.Skipped, b.Skipped) && same(a.Stopped, b.Stopped) && same(a.Paused, b.Paused)
}

// errorText is err in words, empty for none.
func errorText(err error) string {
	if err == nil {
		return ""
	}

	return err.Error()
}
