package multisync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	gosync "sync"

	"github.com/tonimelisma/onedrive-go/internal/panicguard"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

// oneShotChildRuns owns child runner timing for a single RunOnce call. It is
// not shortcut policy: parents publish exact child work snapshots and children
// execute ordinary Engine.RunOnce work. State machine:
// parent registered -> exact snapshot accepted -> parent safe point reached ->
// child work started -> final-drain/artifact cleanup acked. If the context is
// canceled before the safe point, no child work starts; the parent's record of its
// shared folders and the child artifacts remain the recovery source.
type oneShotChildRuns struct {
	orchestrator *Orchestrator
	mode         syncdomain.SyncMode
	opts         syncengine.RunOptions

	// cache holds what each drive last published, under its own lock.
	cache *parentChildWorkSnapshots

	// mu guards every field below it: parents, parentAckers, parentDone,
	// started, startup, childReports and stuckCloses. Parent and child mount
	// goroutines all write here as they finish. Every holder releases it with
	// defer: a panic boundary of the pass reports through it, and would wait
	// forever on a lock a panic left held.
	mu           gosync.Mutex
	parents      map[mountID]*mountSpec
	parentAckers map[mountID]shortcutChildAckHandle
	parentDone   map[mountID]bool
	started      map[mountID]bool
	startup      []MountStartupResult
	childReports []*MountReport
	// stuckCloses are the shortcut engines that did not close within their
	// bound or whose close panicked (closeRunOnceEngines), one joined error
	// per parent.
	stuckCloses   []error
	childRunGroup gosync.WaitGroup
}

func newOneShotChildRuns(
	orchestrator *Orchestrator,
	mode syncdomain.SyncMode,
	opts syncengine.RunOptions,
	parents []*mountSpec,
) *oneShotChildRuns {
	parentByID := make(map[mountID]*mountSpec, len(parents))
	for _, parent := range parents {
		parentByID[parent.id] = parent
	}
	return &oneShotChildRuns{
		orchestrator: orchestrator,
		mode:         mode,
		opts:         opts,
		cache:        newParentChildWorkSnapshots(),
		parents:      parentByID,
		parentAckers: make(map[mountID]shortcutChildAckHandle),
		parentDone:   make(map[mountID]bool),
		started:      make(map[mountID]bool),
	}
}

func (c *oneShotChildRuns) registerParents(work []indexedMountWork) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, item := range work {
		if item.work.engine != nil {
			c.parentAckers[item.work.mount.id] = item.work.engine
		}
	}
}

func (c *oneShotChildRuns) markParentDone(ctx context.Context, parentID mountID) {
	c.recordParentDone(parentID)
	c.startChildrenForParent(ctx, parentID)
}

// recordParentDone marks parentID's own run finished.
func (c *oneShotChildRuns) recordParentDone(parentID mountID) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.parentDone[parentID] = true
}

func (c *oneShotChildRuns) startChildrenForParent(ctx context.Context, parentID mountID) {
	if ctx.Err() != nil {
		c.orchestrator.logger.Debug("not starting the drive's shortcuts: the pass was canceled",
			slog.String("parent_mount_id", parentID.String()))
		return
	}
	parent, snapshot, claimed := c.claimChildRun(parentID)
	if !claimed {
		return
	}

	go c.runChildrenForParent(ctx, parentID, parent, snapshot)
}

// claimChildRun marks parentID's shortcuts started, once the parent has
// finished and published work, and counts their run in childRunGroup; the
// caller then starts that run. It reports false when there is nothing to
// start yet, or nothing at all.
func (c *oneShotChildRuns) claimChildRun(parentID mountID) (*mountSpec, syncshortcut.ShortcutChildWorkSnapshot, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.started[parentID] || !c.parentDone[parentID] {
		return nil, syncshortcut.ShortcutChildWorkSnapshot{}, false
	}
	parent := c.parents[parentID]
	if parent == nil {
		return nil, syncshortcut.ShortcutChildWorkSnapshot{}, false
	}
	snapshot := c.cache.latestFor(parentID)
	if !shortcutChildWorkSnapshotHasWork(snapshot) {
		return nil, syncshortcut.ShortcutChildWorkSnapshot{}, false
	}
	c.started[parentID] = true
	c.childRunGroup.Add(1)

	return parent, snapshot, true
}

func (c *oneShotChildRuns) wait() {
	c.childRunGroup.Wait()
}

func (c *oneShotChildRuns) startupResults() []MountStartupResult {
	c.mu.Lock()
	defer c.mu.Unlock()
	results := append([]MountStartupResult(nil), c.startup...)
	sort.SliceStable(results, func(i, j int) bool {
		return results[i].SelectionIndex < results[j].SelectionIndex
	})
	return results
}

// appendStuck records the shortcut engines of one parent that did not close.
func (c *oneShotChildRuns) appendStuck(err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stuckCloses = append(c.stuckCloses, err)
}

// stuck joins the errors of every shortcut engine that did not close.
func (c *oneShotChildRuns) stuck() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return errors.Join(c.stuckCloses...)
}

func (c *oneShotChildRuns) reports() []*MountReport {
	c.mu.Lock()
	defer c.mu.Unlock()
	reports := append([]*MountReport(nil), c.childReports...)
	sort.SliceStable(reports, func(i, j int) bool {
		return reports[i].SelectionIndex < reports[j].SelectionIndex
	})
	return reports
}

func (c *oneShotChildRuns) runChildrenForParent(
	ctx context.Context,
	parentID mountID,
	parent *mountSpec,
	snapshot syncshortcut.ShortcutChildWorkSnapshot,
) {
	defer c.childRunGroup.Done()
	// Each shortcut's own run recovers its panic into its report
	// (MountRunner). A panic in the work around them becomes a report against
	// the drive, as a failed cleanup does, so the pass still finishes and
	// fails; an engine it did not get to close is left to the process exit.
	defer func() {
		if r := recover(); r != nil {
			c.appendReports(mountReport(parent, nil, panicguard.Recovered(c.orchestrator.logger,
				"while syncing the shortcuts of "+parent.label(), r)))
		}
	}()
	c.orchestrator.logger.Debug("starting the drive's shortcuts",
		slog.String("parent_mount_id", parentID.String()),
		slog.Int("children", len(snapshot.RunCommands)),
		slog.Int("cleanups", len(snapshot.CleanupCommands)),
	)
	decisions, err := c.orchestrator.buildRuntimeWorkForParentSnapshot(parent, snapshot)
	if err != nil {
		c.orchestrator.logger.Debug("the drive's shortcuts did not start",
			slog.String("parent_mount_id", parentID.String()),
			slog.Any("error", err),
		)
		c.appendStartup(mountStartupResultForMount(parent, fmt.Errorf("set up shared-folder shortcuts: %w", err)))
		return
	}

	children := childMounts(decisions.Mounts)
	if c.opts.DryRun {
		removeScratch, scratchErr := previewInScratch(children)
		defer func() {
			if err := removeScratch(); err != nil {
				c.appendReports(mountReport(parent, nil, fmt.Errorf("clean up after a preview: %w", err)))
			}
		}()
		if scratchErr != nil {
			c.appendReports(mountReport(parent, nil, scratchErr))
			return
		}
	}
	childWork, childStartup, childReports := c.orchestrator.prepareRunOnceWork(
		ctx,
		c.mode,
		children,
		decisions.Skipped,
		c.opts,
		nil,
	)
	c.appendStartup(childStartup.Results...)
	runIndexedMountWork(ctx, childWork, childReports, nil)
	stuckErr := c.orchestrator.closeRunOnceEngines(ctx, childWork, MountKindChild)
	c.appendReports(childReports...)
	if stuckErr != nil {
		// A shortcut whose engine may still be writing its store gets no
		// cleanup and no final-drain acknowledgement: either would act on
		// that store. The next run retries both.
		c.appendStuck(stuckErr)
		return
	}

	if c.opts.DryRun {
		// Nothing is done, so there is nothing to finish or to clean up.
		tellPlannedFolderDeletes(parent, children, childReports, c.orchestrator.cfg)
		return
	}

	parentAckers := c.parentAckersFor(parentID)
	finalized, finalizeErr := c.orchestrator.finalizeSuccessfulFinalDrainMounts(ctx, decisions.Mounts, childReports, parentAckers)
	if finalizeErr != nil {
		c.appendReports(mountReport(parent, nil, fmt.Errorf("finish removing shortcuts: %w", finalizeErr)))
	}
	// What the drive asks for by now has the cleanup of the shortcuts it just released.
	cleanups, purgeErr := shortcutChildArtifactCleanups(parentID, c.cache.latestFor(parentID).CleanupCommands)
	if purgeErr == nil {
		purgeErr = c.orchestrator.purgeAndAcknowledgeShortcutChildArtifacts(ctx, cleanups, parentAckers)
	}
	if purgeErr != nil {
		// The report is the user-facing channel for this failure; logging it
		// at WARN as well would print it twice.
		c.appendReports(mountReport(parent, nil, fmt.Errorf("clean up removed shortcuts: %w", purgeErr)))
	} else if finalized {
		c.orchestrator.logger.Info("Finished removing shortcuts",
			slog.String("drive", parent.label()),
			slog.String("parent_mount_id", parentID.String()),
		)
	}
}

func (c *oneShotChildRuns) parentAckersFor(parentID mountID) map[mountID]shortcutChildAckHandle {
	c.mu.Lock()
	defer c.mu.Unlock()
	acker := c.parentAckers[parentID]
	if acker == nil {
		return nil
	}
	return map[mountID]shortcutChildAckHandle{parentID: acker}
}

func (c *oneShotChildRuns) appendStartup(results ...MountStartupResult) {
	if len(results) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.startup = append(c.startup, results...)
}

func (c *oneShotChildRuns) appendReports(reports ...*MountReport) {
	if len(reports) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.childReports = append(c.childReports, reports...)
}
