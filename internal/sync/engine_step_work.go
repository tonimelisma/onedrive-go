package sync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	slashpath "path"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// itemLook is what a decision is made from: what is remembered, and
// what both sides hold.
type itemLook struct {
	gaps  lookGaps
	known syncdecide.Known
	seen  *syncdecide.Seen
	// notRead are the folders here that nobody looked into (syncstore.LookOptions.NotRead).
	notRead []syncdomain.UnreadFolder
}

// readItemLook reads the look at both sides from store, and from OneDrive
// what its listing cannot answer.
func (flow *engineFlow) readItemLook(
	ctx context.Context, store *syncstore.SyncStore, local *localLook,
) (*itemLook, error) {
	protected, shortcuts, gone := flow.roots.asLookedAt(local)
	now := syncdomain.StoredTimeNano(flow.deps.now())
	options := &syncstore.LookOptions{
		Began: flow.remoteBegan, Now: now, Answers: map[syncdecide.Read]*syncdecide.Entry{},
		Filter: syncdomain.NewContentFilter(flow.cfg.contentFilter), Protected: protected, Shortcuts: shortcuts,
		IsUnsettled: local.isUnsettled, Lost: local.lost, Unsure: local.unsure, Away: local.away,
		SharedGone: gone, NotRead: slices.Clip(local.notRead),
	}
	reader := directReader{source: flow.remote, rootID: flow.cfg.remoteRootItemID}
	missed := map[syncdecide.Read]bool{}
	learned := map[syncdecide.Read]*syncdecide.Entry{}
	for {
		known, look, seen, reads, err := recognizeItems(ctx, store, options)
		if err != nil {
			return nil, err
		}
		if len(reads) == 0 {
			lacks := seen.Lacks()
			forgot, err := flow.saveLearned(ctx, store, learned, lacks)
			if err != nil {
				return nil, err
			}
			if forgot { // what OneDrive lost is new to it
				learned = map[syncdecide.Read]*syncdecide.Entry{}

				continue
			}

			if err := flow.saveOutOfSight(ctx, store, options.NotRead); err != nil {
				return nil, err
			}
			maps.Copy(missed, lacks)

			gaps := gapsOf(missed, protected, look)
			gaps.lost = len(local.lost) > 0

			return &itemLook{known: known, seen: seen, gaps: gaps, notRead: options.NotRead}, nil
		}
		for _, read := range reads {
			if _, answered := options.Answers[read]; answered { // by a read of the item by its name
				continue
			}
			if len(missed) > 0 { // OneDrive has just failed to answer
				missed[read] = true
				options.Answers[read] = notRead(read, known, look)

				continue
			}
			entry, err := reader.answer(ctx, read)
			switch {
			case err == nil:
				flow.noteAnswer(read, entry, options.Answers, learned)
			case errors.Is(err, errUnplaced): // reading it again would say no more
				entry = notRead(read, known, look)
				options.Answers[read], learned[read] = entry, entry
				flow.deps.logger.Debug("leaving an item alone until OneDrive reports it whole",
					slog.String("item_id", read.Ref), slog.Any("error", err))
			case ctx.Err() != nil || graph.SignInReason(err) != "":
				return nil, fmt.Errorf("sync: reading an item on OneDrive that its listing left open: %w", err)
			default:
				missed[read] = true
				options.Answers[read] = notRead(read, known, look)
				flow.deps.logger.Debug("could not read an item the listing left open; leaving it and the rest as they are",
					slog.String("item_id", read.Ref), slog.Any("error", err))
			}
		}
		flow.deps.logger.Debug("read items the listing left open directly", slog.Int("reads", len(reads)))
	}
}

// recognizeItems reads the look from store and recognizes the items in it, and again
// where another folder stands in front of a synced one: both sides of that are left
// alone (syncstore.LookOptions.NotRead).
func recognizeItems(ctx context.Context, store *syncstore.SyncStore, options *syncstore.LookOptions) (
	known syncdecide.Known, look *syncdecide.Look, seen *syncdecide.Seen, reads []syncdecide.Read, err error,
) {
	for {
		if known, look, err = store.ReadLook(ctx, options); err != nil {
			return known, nil, nil, nil, fmt.Errorf(errReadingPlanningState, err)
		}
		if seen, reads, err = syncdecide.Recognize(known, look); err != nil {
			return known, nil, nil, nil, fmt.Errorf("sync: recognizing the items: %w", err)
		}
		if len(reads) > 0 || len(seen.OutOfSight) == 0 {
			return known, look, seen, reads, nil
		}
		for _, path := range seen.OutOfSight {
			options.NotRead = append(options.NotRead, syncdomain.UnreadFolder{Path: path, Reason: syncdomain.IssueLocalMountMissing})
		}
	}
}

// saveOutOfSight makes those of the folders status say where a disk is missing. The look alone
// finds them, so it replaces what the one before found.
func (flow *engineFlow) saveOutOfSight(ctx context.Context, store *syncstore.SyncStore, notRead []syncdomain.UnreadFolder) error {
	var skipped []syncdomain.SkippedItem
	for _, folder := range notRead {
		if folder.Reason == syncdomain.IssueLocalMountMissing {
			skipped = append(skipped, syncobserve.MountMissingSkippedItem(folder.Path))
		}
	}

	return flow.saveFindings(ctx, store, syncdomain.IssueLocalMountMissing, skipped)
}

// saveFindings makes skipped the issues of the type, and logs those that are new.
func (flow *engineFlow) saveFindings(
	ctx context.Context, store *syncstore.SyncStore, issueType syncdomain.IssueType, skipped []syncdomain.SkippedItem,
) error {
	flow.logSkippedObservationFindings(skipped, flow.knownObservationIssues(ctx))
	findings := localObservationFindingsBatchFromSkippedItems(flow.cfg.driveID, skipped)
	findings.ManagedIssueTypes = []syncdomain.IssueType{issueType}
	if err := store.ReconcileObservationFindings(ctx, &findings); err != nil {
		return fmt.Errorf("sync: saving the findings of %s: %w", issueType, err)
	}

	return nil
}

// noteAnswer keeps what a direct read found, nil for nothing. One answer stands
// for an item, however it was found: the last.
func (flow *engineFlow) noteAnswer(read syncdecide.Read, found *syncdecide.Entry, into ...map[syncdecide.Read]*syncdecide.Entry) {
	byID := read
	if found != nil {
		byID = syncdecide.Read{Ref: found.Ref}
	}
	for _, answers := range into {
		answers[read], answers[byID] = found, found
	}
	flow.deps.logger.Debug("read an item on OneDrive directly", slog.String("item_id", read.Ref),
		slog.String("parent_id", read.Parent), slog.String("name", read.Name), slog.Bool("found", found != nil),
		slog.String("found_id", byID.Ref))
}

// saveLearned saves what direct reads found. That OneDrive did not find an item
// which may only be late is no answer, and where a shortcut is, the record of its
// shared folder says.
func (flow *engineFlow) saveLearned(
	ctx context.Context, store *syncstore.SyncStore, learned map[syncdecide.Read]*syncdecide.Entry, lacks map[syncdecide.Read]bool,
) (forgot bool, err error) {
	maps.DeleteFunc(learned, func(read syncdecide.Read, found *syncdecide.Entry) bool {
		return found == nil && lacks[syncdecide.Read{Ref: read.Ref}] || found != nil && found.Shared
	})
	if len(learned) == 0 {
		return false, nil
	}
	if forgot, err = store.SaveAnswers(ctx, learned); err != nil {
		return false, fmt.Errorf("sync: saving what OneDrive answered: %w", err)
	}

	return forgot, nil
}

// gapsOf is what a look leaves open: missed, and the items of the drive's own that
// OneDrive's listing has at a path where the folder of a shared folder is. They cannot
// come here before that is moved.
func gapsOf(
	missed map[syncdecide.Read]bool, kept map[string]syncstore.ProtectedPath, look *syncdecide.Look,
) lookGaps {
	gaps := lookGaps{missed: missed}
	if len(kept) == 0 {
		return gaps
	}
	entries := look[syncdecide.OneDrive].Entries
	byRef := make(map[string]*syncdecide.Entry, len(entries))
	for i := range entries {
		byRef[entries[i].Ref] = &entries[i]
	}

	for i := range entries {
		e := &entries[i]
		path := e.Name
		for up, n := byRef[e.Parent], 0; up != nil && n < syncdecide.MaxFolders; up, n = byRef[up.Parent], n+1 {
			path = slashpath.Join(up.Name, path)
		}
		if at := kept[namekey.StoredPath(path)]; at.There && e.Facts.ID != "" {
			gaps.covered = gaps.covered || !at.Fixed
			gaps.blocked = gaps.blocked || at.Fixed
		}
	}

	return gaps
}

// notRead stands for what a direct read could not tell: something is, or was,
// at the place, and sync leaves it alone until the next look.
func notRead(read syncdecide.Read, known syncdecide.Known, look *syncdecide.Look) *syncdecide.Entry {
	if read.Ref == "" {
		return &syncdecide.Entry{
			Ref: "unread:" + read.Parent + "/" + read.Name, Parent: read.Parent, Name: read.Name,
			Type: syncdomain.ItemTypeFile, LeftAlone: true,
		}
	}
	listed := look[syncdecide.OneDrive].Entries
	for i := range listed {
		if listed[i].Ref == read.Ref && (listed[i].Parent == "" ||
			slices.ContainsFunc(listed, func(e syncdecide.Entry) bool { return e.Ref == listed[i].Parent })) {
			entry := listed[i]
			entry.LeftAlone = true

			return &entry
		}
	}
	entry := &syncdecide.Entry{Ref: read.Ref, Name: "unread:" + read.Ref, Type: syncdomain.ItemTypeFolder, LeftAlone: true}
	parent := syncdecide.Root
	for i := range known.Items {
		if there := &known.Items[i].Sides[syncdecide.OneDrive]; there.ID() == read.Ref {
			place, _ := there.Stood()
			entry.Name, entry.Type, parent = place.Name, known.Items[i].Type, place.Parent
		}
	}
	for i := range known.Items {
		if known.Items[i].Key == parent {
			entry.Parent = known.Items[i].Sides[syncdecide.OneDrive].Facts.ID
		}
	}

	return entry
}

// directReader reads single items of OneDrive for a look.
type directReader struct {
	source *remoteSource
	// rootID is the synced folder's own ID, empty until it is met when that is
	// the drive's root.
	rootID string
}

// answer reads one item, nil when the synced folder does not hold it.
func (r *directReader) answer(ctx context.Context, read syncdecide.Read) (*syncdecide.Entry, error) {
	item, err := r.get(ctx, read)
	if err == nil {
		err = readWhole(read, item)
	}
	switch {
	case errors.Is(err, graph.ErrNotFound):
		return nil, nil //nolint:nilnil // an item that is not there is an answer
	case err != nil:
		return nil, err
	}
	if r.source.remoteRootItemID != "" {
		if r.source.liveItemLeftMount(ctx, item) {
			return nil, nil //nolint:nilnil // as above
		}
	} else if r.rootID == "" {
		if err := r.meetRoot(ctx, item); err != nil {
			return nil, err
		}
	}

	entry := syncexec.RemoteEntry(item, r.rootID)
	entry.Shared = r.source.remoteRootItemID == "" && item.IsShortcut()

	return entry, nil
}

// errUnplaced says that OneDrive answered about an item without saying in
// which folder it is or what it is (R-2.4.16, R-2.4.20).
var errUnplaced = errors.New("OneDrive does not say where the item is or whether it is a file or a folder")

// readWhole says why the answer to read is none: there is no such item, or
// OneDrive does not say all that a look needs of it.
func readWhole(read syncdecide.Read, item *graph.Item) error {
	switch {
	case item == nil || item.IsDeleted || item.IsRoot:
		return graph.ErrNotFound
	case item.ID == "" || item.Name == "":
		return fmt.Errorf("OneDrive answered with an item %q named %q", item.ID, item.Name)
	case read.Ref != "" && (item.ParentID == "" && !item.ParentPathKnown || item.TypeFacetMissing):
		return fmt.Errorf("item %s: %w", item.ID, errUnplaced)
	default:
		return nil
	}
}

func (r *directReader) get(ctx context.Context, read syncdecide.Read) (*graph.Item, error) {
	if read.Ref != "" {
		item, err := r.source.items.GetItem(ctx, r.source.driveID, read.Ref)
		if err != nil {
			return nil, fmt.Errorf("reading an item by its ID: %w", err)
		}

		return item, nil
	}
	parent := read.Parent
	if parent == "" {
		parent = r.root()
	}

	return r.source.items.GetChildByName(ctx, r.source.driveID, parent, read.Name) //nolint:wrapcheck // as above
}

func (r *directReader) root() string {
	if r.source.remoteRootItemID != "" {
		return r.source.remoteRootItemID
	}

	return syncexec.GraphRootID
}

// meetRoot learns the drive root's ID from an item that may be in it.
func (r *directReader) meetRoot(ctx context.Context, item *graph.Item) error {
	if item.ParentPathKnown {
		if item.ParentPath == "" {
			r.rootID = item.ParentID
		}

		return nil
	}
	root, err := r.source.items.GetItem(ctx, r.source.driveID, syncexec.GraphRootID)
	if err != nil {
		return fmt.Errorf("reading the drive's root: %w", err)
	}
	r.rootID = root.ID

	return nil
}

// buildPlan decides what the look shows. The plan it returns
// lists the steps as they would run if all went well, for the report, the dry
// run and the retry records; the steps that run come from its Steps.
func (flow *engineFlow) buildPlan(
	ctx context.Context, mode syncdomain.SyncMode, opts RunOptions, observation *currentObservation,
) (*runtimePlan, error) {
	start := flow.deps.now()
	policy, err := flow.itemPolicy(ctx, observation)
	if err != nil {
		return nil, err
	}
	decision, err := syncdecide.Decide(observation.items.seen, policy)
	if err != nil {
		return nil, fmt.Errorf("sync: deciding: %w", err)
	}
	flow.approved = decision.Approved
	steps := newStepWork(syncdecide.OpenWork(decision, mode), flow, nil)
	if endingErr := flow.resumeRunning(steps); endingErr != nil {
		return nil, endingErr
	}
	forecast, err := flow.forecastPlan(ctx, observation, decision, mode, opts)
	if err != nil {
		return nil, err
	}
	plan := forecast.plan
	steps.leftOut = forecast.leftOut
	plan.DeferredByMode = steps.deferred()
	observation.shortcuts.judge(observation.deletedShortcuts, plan.HeldDeletes)
	plan.deferShortcuts(observation, mode)
	if err = flow.deps.store.SaveDecision(ctx, decision, observation.items.notRead); err != nil {
		return nil, fmt.Errorf("sync: saving a decision: %w", err)
	}
	steps.said = steps.waits()
	if err := flow.saveWaits(ctx, steps.said); err != nil {
		return nil, err
	}
	if observation.items.known.Releasing && !opts.ReleaseLocalTree { // the folder is shared again
		if err := flow.deps.store.EndRelease(ctx); err != nil {
			return nil, fmt.Errorf("sync: ending the release of the local tree: %w", err)
		}
	}
	gaps := observation.items.gaps
	logDeleteSafetyHold(flow.deps.logger, plan.HeldDeletes)
	duration := flow.deps.since(start)
	flow.deps.perf.RecordPlan(plan.Count(), duration)
	flow.deps.logger.Debug("plan built",
		slog.String("run_id", flow.runID),
		slog.Int("items", len(observation.items.known.Items)),
		slog.Int("settled", observation.items.known.Settled),
		slog.Int("steps", plan.Count()),
		countsLogGroup(forecast.counts),
		slog.Int("held_deletes", len(plan.HeldDeletes)),
		slog.Int("deferred_by_mode", plan.DeferredByMode.Total()),
		slog.Duration("duration", duration),
	)
	report := &Report{Mode: mode, DryRun: opts.DryRun, DeferredByMode: plan.DeferredByMode}
	report.HeldLocalDeletes, report.HeldRemoteDeletes = countHeldDeletesBySide(plan.HeldDeletes)

	observation.items = nil // the steps have what they need of it

	return &runtimePlan{
		Plan: plan, Report: report, Steps: steps, Progress: forecast.progress, Gaps: gaps,
		Shortcuts: observation.shortcuts, Leftovers: forecast.partialsToRemove(),
	}, nil
}

// errTransfersEnding: the look met transfers that are not wanted any more. They
// are being ended, which may change what it saw.
var errTransfersEnding = errors.New("sync: a transfer that is no longer wanted is being ended")

// resumeRunning takes the running transfers over into steps, or ends those that
// the decision does not want.
func (flow *engineFlow) resumeRunning(steps *stepWork) (err error) {
	for _, work := range flow.sched.RunningSteps() {
		if !steps.Resume(&work.Step) {
			flow.gate.Drop(work)
			flow.deps.logger.Debug("ending a transfer that is no longer wanted", flow.stepLogFields(work)...)
			err = errTransfersEnding
		}
		work.TakenOver = true
	}

	return err
}

// itemPolicy is what a decision needs besides the look.
func (flow *engineFlow) itemPolicy(ctx context.Context, observation *currentObservation) (*syncdecide.Policy, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("sync: building current plan from observed state: %w", err)
	}
	recent, err := flow.deps.store.RecentUnconfirmedDeletes(ctx, flow.deps.now().Add(-syncdomain.DeleteSafetyWindow))
	if err != nil {
		return nil, fmt.Errorf("sync: reading the recent deletes the hold counts: %w", err)
	}
	policy := &syncdecide.Policy{
		Approved: flow.approved, Now: flow.deps.now(), SharedFolders: observation.sharedFolders,
	}
	for i := range observation.deletedShortcuts {
		shortcut := &observation.deletedShortcuts[i]
		policy.Shortcuts = append(policy.Shortcuts, syncdecide.Shortcut{
			ID: shortcut.ItemID, In: flow.roots.folderOnline(shortcut.ItemID),
		})
	}
	policy.RecentDeletes[syncdecide.Here] = recent[syncdomain.DeleteSafetySideLocal]
	policy.RecentDeletes[syncdecide.OneDrive] = recent[syncdomain.DeleteSafetySideRemote]

	return policy, nil
}

func decideSide(side syncdomain.DeleteSafetySide) syncdecide.Side {
	if side == syncdomain.DeleteSafetySideLocal {
		return syncdecide.Here
	}

	return syncdecide.OneDrive
}

// itemsByKey finds an item, nil when it is not known.
type itemsByKey map[syncdecide.Key]*syncdecide.Item

func knownItems(known *syncdecide.Known) itemsByKey {
	items := make(itemsByKey, len(known.Items))
	for i := range known.Items {
		items[known.Items[i].Key] = &known.Items[i]
	}

	return items
}

// stepWork carries a decision out: it hands its steps to the scheduler and
// tells the decision how each ended. The run's goroutine owns it; a step that
// is with a worker is the worker's.
type stepWork struct {
	*syncdecide.Work

	flow *engineFlow
	// said are the waits that the store has for status.
	said map[string]string
	// leftOut are the items a tree being released does not get (newToTree).
	leftOut map[syncdecide.Key]bool
	// goneThere are the IDs of the items that OneDrive has answered a step are gone.
	goneThere map[string]bool
}

func newStepWork(work *syncdecide.Work, flow *engineFlow, leftOut map[syncdecide.Key]bool) *stepWork {
	return &stepWork{Work: work, flow: flow, leftOut: leftOut, goneThere: map[string]bool{}}
}

// stepWords say what is to be done with {it}, by the side it is done on; {to} is where it goes.
//
//nolint:gochecknoglobals // a table
var stepWords = [2]map[syncdecide.StepKind]string{
	syncdecide.Here: {
		syncdecide.Make: "bringing {it} here", syncdecide.Write: "bringing the change of {it} here",
		syncdecide.Move: "moving {it} to {to} here", syncdecide.SetAside: "moving {it} here", syncdecide.Delete: "deleting {it} here",
	},
	syncdecide.OneDrive: {
		syncdecide.Make: "sending {it} to OneDrive", syncdecide.Write: "sending the change of {it} to OneDrive",
		syncdecide.Move: "moving {it} to {to} on OneDrive", syncdecide.SetAside: "moving {it} on OneDrive",
		syncdecide.Delete: "deleting {it} on OneDrive",
	},
}

// waitWords say what a change waits for, by why the end of its wait is not done; {x} is what is
// in the way there, and {step} what is to be done with it. What only comes later has no row.
//
//exhaustive:enforce
//nolint:gochecknoglobals // a table
var waitWords = map[syncdecide.Reason]string{
	syncdecide.Waits:       "{x} waits for something that waits for it",
	syncdecide.HeldBack:    "the delete of {x} waits for your confirmation",
	syncdecide.Vanished:    "everything on that side is gone, which waits for your confirmation",
	syncdecide.NotSeen:     "{x} can't be read, or is something that sync leaves alone",
	syncdecide.Missing:     "{x} was not found, and may be in what can't be read",
	syncdecide.Unplaced:    "",
	syncdecide.NameTaken:   "{x} has the name; rename one of the two if that stays so",
	syncdecide.BehindLink:  "it would go through a symbolic link, or lead a relative one elsewhere: {x}",
	syncdecide.SameName:    "{x} has the name; rename one of the two if that stays so",
	syncdecide.HoldsOthers: "the folder holds something that sync leaves alone: {x}",
	syncdecide.HoldsHeld:   "the folder holds something whose delete waits for your confirmation",
	syncdecide.OtherWay:    "first comes {step}, which this run does not do",
	syncdecide.Stays:       "{x} stays here, since OneDrive has it where sync leaves it alone",
	syncdecide.Running:     "",
	syncdecide.Refused:     "",
}

// waits are the changes that nothing which runs or is still to run will make, by the path of the
// item as it is now: what is to be done and what it waits for. A tree being released has none: the
// run says itself what it leaves here.
func (s *stepWork) waits() map[string]string {
	waits := map[string]string{}
	if s.leftOut != nil {
		return waits
	}
	causes := s.Causes()
	for _, left := range s.Left() {
		end := causes[left.ItemSide]
		if left.Fate(&end) == syncdecide.Blocked && !s.isSaidByTheLook(left.Item) {
			why := waitWords[end.Reason]
			if left.ForName {
				why = "the name belongs to " + s.pathOn(left.On) + "; " + why
			}
			why = strings.NewReplacer("{x}", s.inTheWay(&end), "{step}", s.stepText(&end, left.Item)).Replace(why)
			at := s.pathOf(left.Item)
			waits[at] = strings.TrimPrefix(fmt.Sprintf("%s; %s waits: %s", waits[at], s.stepText(&left, left.Item), why), "; ")
		}
	}

	return waits
}

// isSaidByTheLook reports whether the look says of the item that it is here where it can't go up
// from, at the path where it was synced last. One that OneDrive has none of is said with the folder
// it is in.
func (s *stepWork) isSaidByTheLook(key syncdecide.Key) bool {
	x := s.Item(key)
	isOnlyHere := x.Sides[syncdecide.OneDrive].Presence == syncdecide.None
	for range syncdecide.MaxFolders {
		here := &x.Sides[syncdecide.Here]
		if here.Away.Path != "" {
			return !here.Unseen
		}
		up := s.Item(here.On().Parent)
		if up == nil || !isOnlyHere {
			return false
		}
		x = up
	}

	return false
}

// itself is what a row of status calls the item that it is of.
const itself = "it"

// stepText is what is to be done, said of the item of: another one is named.
func (s *stepWork) stepText(left *syncdecide.Left, of syncdecide.Key) string {
	it, ofIt := itself, ""
	if left.Item != of {
		it = s.pathOf(left.Item)
		ofIt = " of " + it
	}

	return strings.NewReplacer(" of {it}", ofIt, "{it}", it, "{to}", s.shown(left.Side, s.StepLeft(left).To)).
		Replace(stepWords[left.Side][left.Kind])
}

// inTheWay is the path of what keeps a step from being done, where that is: the item itself
// when nothing else is.
func (s *stepWork) inTheWay(end *syncdecide.Left) string {
	switch {
	case end.On.Item != syncdecide.Root:
		return s.pathOn(end.On)
	case end.At.Name != "":
		return s.shown(end.Side, end.At)
	default:
		return s.pathOf(end.Item)
	}
}

// sayWhatStillWaits saves what waits again once the steps of the plan are done, if that is not what
// was said when it was made.
func (flow *engineFlow) sayWhatStillWaits(ctx context.Context) error {
	if flow.steps == nil {
		return nil
	}
	waits := flow.steps.waits()
	if maps.Equal(waits, flow.steps.said) {
		return nil
	}
	flow.steps.said = waits

	return flow.saveWaits(ctx, waits)
}

// saveWaits makes waits the changes that status says are waiting. What the look found at a path
// says it already.
func (flow *engineFlow) saveWaits(ctx context.Context, waits map[string]string) error {
	waits = maps.Clone(waits)
	for known := range flow.knownObservationIssues(ctx) {
		if known.issueType != syncdomain.IssueChangeWaits {
			delete(waits, known.path)
		}
	}
	skipped := make([]syncdomain.SkippedItem, 0, len(waits))
	for _, path := range slices.Sorted(maps.Keys(waits)) {
		skipped = append(skipped, syncobserve.ChangeWaitsSkippedItem(path, waits[path]))
	}

	return flow.saveFindings(ctx, flow.deps.store, syncdomain.IssueChangeWaits, skipped)
}

// newToTree are the items of OneDrive that this side never had, except the
// folders that hold one it has. A tree being released gets nothing new: what
// an earlier release took would be downloaded back.
func newToTree(known *syncdecide.Known, d *syncdecide.Decision) map[syncdecide.Key]bool {
	items := knownItems(known)
	for _, x := range d.Items {
		items[x.Key] = x
	}
	for _, key := range d.Removed {
		delete(items, key)
	}
	fresh := map[syncdecide.Key]bool{}
	for key, x := range items {
		if x.Sides[syncdecide.Here].Presence == syncdecide.None {
			fresh[key] = true
		}
	}
	for _, x := range items {
		if x.Sides[syncdecide.Here].Presence != syncdecide.Has {
			continue
		}
		up := items[x.Sides[syncdecide.OneDrive].On().Parent]
		for n := 0; up != nil && n < syncdecide.MaxFolders; n++ {
			delete(fresh, up.Key)
			up = items[up.Sides[syncdecide.OneDrive].On().Parent]
		}
	}

	return fresh
}

// ready are the steps that can run now, without those of items left out: they
// end as refused, so that what is in a folder left out waits for it.
func (s *stepWork) ready() []syncdecide.Step {
	for {
		steps := s.Ready()
		run := make([]syncdecide.Step, 0, len(steps))
		for i := range steps {
			if s.leftOut[steps[i].Item] && steps[i].Side == syncdecide.Here {
				s.Done(&steps[i], nil)
			} else {
				run = append(run, steps[i])
			}
		}
		if len(run) > 0 || len(steps) == 0 {
			return run
		}
	}
}

// take registers the steps that can run now. A flow has none before its first
// plan.
func (s *stepWork) take() []*syncexec.StepWork {
	if s == nil {
		return nil
	}
	steps := s.ready()
	works := make([]*syncexec.StepWork, 0, len(steps))
	for i := range steps {
		work := &syncexec.StepWork{Step: steps[i]}
		work.Clash = s.address(work)
		works = append(works, work)
	}
	for _, work := range works {
		s.flow.sched.Track(work)
		s.flow.deps.logger.Debug("step planned", append(append(s.flow.stepLogFields(work),
			slog.Int64("item", int64(work.Step.Item))), stepReasonFields(work)...)...)
	}

	return works
}

// mayRun reports whether the step can run beside those that run (Work.Collide).
// The paths of one that may are brought up to date.
func (s *stepWork) mayRun(work *syncexec.StepWork) bool {
	if s == nil {
		return true
	}
	if s.flow.sched.AnyRunning(func(running *syncexec.StepWork) bool {
		return s.Collide(&running.Step, &work.Step)
	}) {
		return false
	}
	if err := s.address(work); err != nil {
		work.Clash = err
	}
	if work.Step.Side == syncdecide.OneDrive && work.Step.Kind == syncdecide.Delete {
		work.StandsAt = s.standing(work.Path)
	}

	return true
}

// standing answers what is known to stand here at path and at the folders above it
// (StepWork.StandsAt): what the decision knows now, and else what the store says when it is
// asked. The decision has only the items of its part of the drive, so that it knows nothing
// there does not say that nothing is. The answer can be the item that is to be deleted: a
// folder that gives way goes on both sides.
func (s *stepWork) standing(path string) func(context.Context, string) (*syncexec.Standing, error) {
	decided := map[string]*syncexec.Standing{}
	for ; path != "."; path = slashpath.Dir(path) {
		if known, at := s.StandsHere(path); known != nil {
			decided[path] = &syncexec.Standing{Path: at, Type: known.Type, Facts: known.Sides[syncdecide.Here].Facts}
		}
	}
	store := s.flow.deps.store

	return func(ctx context.Context, path string) (*syncexec.Standing, error) {
		if known := decided[path]; known != nil {
			return known, nil
		}
		known, err := store.StandsAt(ctx, path)
		if err != nil {
			return nil, fmt.Errorf("sync: reading what stands at %s: %w", path, err)
		}
		if known == nil {
			return nil, nil
		}
		identity, has := known.FileIdentity()

		return &syncexec.Standing{Path: known.Path, Type: known.ItemType, Facts: syncdecide.Facts{
			Size: known.LocalSize, ModTime: known.LocalMtime, Identity: identity, HasIdentity: has,
		}}, nil
	}
}

// done tells the decision how a step ended.
func (s *stepWork) done(work *syncexec.StepWork) {
	if s == nil {
		return
	}
	if work.Kept {
		s.KeepFolder(work.Step.Item)
	}
	s.Done(&work.Step, work.Result)
}

func (s *stepWork) find(key syncdecide.Key) (*syncdecide.Item, error) { return s.Item(key), nil }

// stepPaths names the places of one step, and keeps the first that has no path.
type stepPaths struct {
	find func(syncdecide.Key) (*syncdecide.Item, error)
	err  error
}

func (p *stepPaths) at(side syncdecide.Side, place syncdecide.Place) string {
	path, err := syncdecide.PathOf(p.find, side, place)
	p.err = cmp.Or(p.err, err)

	return path
}

// address brings what a step knows of its item up to date and names it by the
// paths it has now. A step with a place that has no path cannot run.
func (s *stepWork) address(work *syncexec.StepWork) error {
	paths := &stepPaths{find: s.find}
	step := &work.Step
	x := s.Item(step.Item)
	begun := step.Before.Begun
	step.Before, step.Source = x.Sides[step.Side], x.Sides[step.Side.Other()]
	step.Before.Begun = begun
	work.DriveID = s.flow.cfg.driveID
	work.Path, work.OldPath = paths.of(step, &x.Sides[syncdecide.Here], &x.Sides[syncdecide.OneDrive])
	work.SecondName, work.In, work.Into, work.IntoIsNew = "", "", "", false
	work.PutInto = s.folderHere(step.To.Parent)
	if there := &x.Sides[syncdecide.OneDrive]; there.Presence == syncdecide.Has {
		work.In = s.folderID(there.On().Parent)
	}
	if step.Side == syncdecide.OneDrive && step.Kind != syncdecide.Delete {
		if folder := s.folderID(step.To.Parent); !s.goneThere[folder] {
			work.Into, work.IntoIsNew = folder, s.isNewThere(step.To.Parent)
		}
	}
	if second, has := step.Before.SecondName(); has && step.Side == syncdecide.Here {
		work.SecondName = paths.at(syncdecide.Here, second)
	}
	if paths.err != nil {
		return fmt.Errorf("sync: naming the %s of item %d by path: %w", step.Kind, step.Item, paths.err)
	}

	return nil
}

// folderHere is what the look saw here of a folder, nil for the sync folder.
func (s *stepWork) folderHere(folder syncdecide.Key) *syncdecide.Facts {
	x := s.Item(folder)
	if x == nil {
		return nil
	}

	seen := x.Sides[syncdecide.Here].Facts // a copy, which a worker reads

	return &seen
}

// folderID is OneDrive's ID of a folder, empty when OneDrive does not have it.
func (s *stepWork) folderID(folder syncdecide.Key) string {
	if folder == syncdecide.Root {
		return cmp.Or(s.flow.cfg.remoteRootItemID, syncexec.GraphRootID)
	}
	if x := s.Item(folder); x != nil {
		return x.Sides[syncdecide.OneDrive].Facts.ID
	}

	return ""
}

// isNewThere reports whether sync changed a folder on OneDrive, as making it
// does, so lately that OneDrive may lack it still.
func (s *stepWork) isNewThere(folder syncdecide.Key) bool {
	x := s.Item(folder)

	return x != nil && x.Sides[syncdecide.OneDrive].ChangedSince(syncdomain.StoredTimeNano(s.flow.deps.now().Add(-syncstore.ListingLag)))
}

// goneFromOneDrive says that OneDrive answered a step that an item is gone. A
// step that puts something into it ends without asking again.
func (s *stepWork) goneFromOneDrive(itemID string) {
	if s != nil {
		s.goneThere[itemID] = true
	}
}

// of names the item of a step as the user knows it: by where it is here, or was,
// or goes, and by the side a move is on. A delete on OneDrive of what is not
// gone here is of what OneDrive has. from is empty for all but a move.
func (p *stepPaths) of(step *syncdecide.Step, here, there *syncdecide.Held) (path, from string) {
	herePath, therePath := p.at(syncdecide.Here, here.On()), p.at(syncdecide.OneDrive, there.On())
	switch {
	case step.Kind == syncdecide.Move || step.Kind == syncdecide.SetAside:
		if from = therePath; step.Side == syncdecide.Here {
			from = herePath
		}

		return p.at(step.Side, step.To), from
	case step.Kind == syncdecide.Make && step.Side == syncdecide.Here:
		return p.at(syncdecide.Here, step.To), ""
	case step.Kind == syncdecide.Delete && step.Side == syncdecide.OneDrive && (here.Presence != syncdecide.Gone || here.Place.Name == ""):
		return therePath, ""
	}

	return herePath, ""
}

// stepRecords keeps the steps in the store.
type stepRecords struct {
	*syncstore.SyncStore

	roots *protectedRootSet
	tree  *synctree.Root
}

func (r *stepRecords) RecordStep(ctx context.Context, work *syncexec.StepWork) error {
	step := &work.Step
	if step.Kind == syncdecide.Make && step.Side == syncdecide.Here && step.To.Parent == syncdecide.Root && work.Result != nil {
		var err error
		if work.Result.BesideNone, err = r.roots.isEmptied(ctx, r.tree, nil); err != nil {
			return err
		}
	}

	return r.CommitStep(ctx, &syncstore.StepCommit{Step: &work.Step, Result: work.Result, Kept: work.Kept, KeptAsOf: work.KeptAsOf})
}

// stepPlan lists what a decision does if every step goes well, for the report,
// the dry run and the retry records.
type stepPlan struct {
	// Steps are what a dry run shows, and otherwise the steps something is
	// remembered about: a first sync has one for every file. Unlisted is how
	// many more there are.
	Steps    []*syncexec.StepWork
	Unlisted int
	// DeferredByMode is the work the selected sync direction leaves.
	DeferredByMode syncdomain.DeferredCounts
	// HeldDeletes are the deletes the delete-safety hold keeps back until the
	// user confirms them.
	HeldDeletes []syncdomain.HeldDelete
}

// deferShortcuts counts the removal of the shortcuts that the hold let go and that the
// placement of the shared folders leaves to a sync of the other direction.
func (p *stepPlan) deferShortcuts(observation *currentObservation, mode syncdomain.SyncMode) {
	if syncshortcut.PlaceStepRemoveShortcut.AllowedIn(mode) {
		return
	}
	for i := range observation.deletedShortcuts {
		if observation.shortcuts.deletes[observation.deletedShortcuts[i].ItemID] {
			p.DeferredByMode.RemoteDeletes++
		}
	}
}

// Count is how many steps the plan has.
func (p *stepPlan) Count() int { return len(p.Steps) + p.Unlisted }

// planForecast is what the steps of a decision do if every one goes well.
type planForecast struct {
	plan     *stepPlan
	counts   map[ActivityKind]int
	progress Progress
	// leftOut are the items a tree being released does not get.
	leftOut map[syncdecide.Key]bool
	// leftovers are the partial files the look met, by what each is a partial of,
	// without those a step goes on from or writes.
	leftovers map[string][]string
}

func (f *planForecast) add(work *syncexec.StepWork, listed bool) {
	if len(f.leftovers) > 0 {
		delete(f.leftovers, driveops.PartialOf(work.Partial()))
	}
	f.counts[activityOf(&work.Step)]++
	f.progress.plan(work)
	if !listed {
		f.plan.Unlisted++

		return
	}
	f.plan.Steps = append(f.plan.Steps, work)
}

// partialsToRemove are the partial files nothing wants any more: the file
// changed, moved or went on OneDrive. A plan whose direction left downloads out
// says nothing about them.
func (f *planForecast) partialsToRemove() []string {
	if f.plan.DeferredByMode.Downloads > 0 {
		return nil
	}

	var remove []string
	for _, met := range f.leftovers {
		remove = append(remove, met...)
	}

	return remove
}

func (flow *engineFlow) forecastPlan(
	ctx context.Context, observation *currentObservation, decision *syncdecide.Decision, mode syncdomain.SyncMode, opts RunOptions,
) (*planForecast, error) {
	known := &observation.items.known
	isListed, err := flow.rememberedSteps(ctx, opts)
	if err != nil {
		return nil, err
	}
	f := &planForecast{
		plan: &stepPlan{}, counts: map[ActivityKind]int{}, progress: Progress{Kind: ProgressPlanned},
		leftovers: map[string][]string{},
	}
	for _, met := range observation.partials {
		of := driveops.PartialOf(met)
		f.leftovers[of] = append(f.leftovers[of], met)
	}
	if opts.ReleaseLocalTree {
		f.leftOut = newToTree(known, decision)
		flow.deps.logger.Debug("plan of a tree being released leaves out items new to it", slog.Int("left_out", len(f.leftOut)))
	}
	s := newStepWork(syncdecide.OpenWork(decision, mode), flow, f.leftOut)
	s.logRules(known, decision.Notes)
	for _, held := range decision.Held {
		if held.Item == syncdecide.Root {
			f.plan.HeldDeletes = append(f.plan.HeldDeletes, observation.heldShortcut(&held))

			continue
		}
		x := s.Item(held.Item)
		side := syncdomain.DeleteSafetySideRemote
		if held.From == syncdecide.Here {
			side = syncdomain.DeleteSafetySideLocal
		}
		path, err := syncdecide.PathOf(s.find, held.From, x.Sides[held.From].On())
		if err != nil {
			return nil, fmt.Errorf("sync: naming held item %d by path: %w", x.Key, err)
		}
		f.plan.HeldDeletes = append(f.plan.HeldDeletes, syncdomain.HeldDelete{
			Path: path, Side: side, Reason: held.Reason, ItemType: x.Type, ItemID: held.ID,
		})
	}
	for _, running := range flow.sched.RunningSteps() {
		s.Resume(&running.Step)
		// It keeps the name it was begun with, and a partial is in its folder's place by now.
		work := &syncexec.StepWork{Step: running.Step, Path: running.Path, OldPath: running.OldPath}
		if path, err := syncdecide.PathOf(s.find, syncdecide.Here, work.Step.To); err == nil && work.Partial() != "" {
			work.Path = path
		}
		f.add(work, isListed(work))
		s.Done(&work.Step, work.Step.WentWell())
	}
	if err := s.forecast(func(work *syncexec.StepWork) {
		f.add(work, isListed(work))
		if opts.DryRun {
			flow.deps.logger.Debug("dry run: step planned, not run",
				append(plannedStepLogFields(work), stepReasonFields(work)...)...)
		}
	}); err != nil {
		return nil, err
	}
	s.logLeft(mode)

	return f, nil
}

// rememberedSteps tells the steps a plan lists: all of a dry run, and
// otherwise those of the items with unfinished work in the store, which ends with
// the plan that no longer has their step.
func (flow *engineFlow) rememberedSteps(ctx context.Context, opts RunOptions) (func(*syncexec.StepWork) bool, error) {
	if opts.DryRun {
		return func(*syncexec.StepWork) bool { return true }, nil
	}
	saved, err := flow.deps.store.ListSavedWork(ctx)
	if err != nil {
		return nil, fmt.Errorf("sync: listing the unfinished work for the plan: %w", err)
	}
	remembered := map[syncdecide.Key]bool{}
	for i := range saved {
		remembered[saved[i].Item] = true
	}

	return func(work *syncexec.StepWork) bool { return remembered[work.Step.Item] }, nil
}

// forecast carries the decision out as if every step went well, and shows the
// operation of each. An error stops the pass before any step runs.
func (s *stepWork) forecast(show func(*syncexec.StepWork)) error {
	for steps := s.ready(); len(steps) > 0; steps = s.ready() {
		for i := range steps {
			if err := syncexec.CheckStep(&steps[i]); err != nil {
				return fmt.Errorf("sync: %q: %w", s.pathOf(steps[i].Item), err)
			}
			work := &syncexec.StepWork{Step: steps[i]}
			if err := s.address(work); err != nil {
				return err
			}
			show(work)
			s.Done(&work.Step, work.Step.WentWell())
		}
	}

	return nil
}

// itemLogLimit is how many items one record is written for each: what one run
// leaves as it is, the next one leaves again.
const itemLogLimit = 100

// logRules says at Debug which rule decided about an item, and at Info where a
// move the user made here does not stand as they made it.
func (s *stepWork) logRules(known *syncdecide.Known, notes []syncdecide.Note) {
	if len(notes) == 0 {
		return
	}
	before := knownItems(known)
	for _, note := range notes {
		s.logMoveNotice(before[note.Item], note)
	}
	const record = "a rule decided about an item"
	for _, note := range notes[:min(len(notes), itemLogLimit)] {
		s.flow.deps.logger.Debug(record, slog.String("run_id", s.flow.runID),
			slog.Int64("item", int64(note.Item)), slog.String("path", s.pathOf(note.Item)), slog.String("rule", note.Rule))
	}
	s.logRest(record, len(notes))
}

// logMoveNotice names the item by where both sides had it before the decision,
// which counts a move that does not stand as answered.
func (s *stepWork) logMoveNotice(before *syncdecide.Item, note syncdecide.Note) {
	var notice string
	switch note.Rule {
	case syncdecide.RuleMovedApart:
		notice = "Renamed differently on both sides; keeping the OneDrive name and moving the local copy"
	case syncdecide.RuleNested:
		notice = "Moves on both sides would nest the folders inside each other; keeping the OneDrive move"
	case syncdecide.RuleNameTaken:
		notice = "A local move collides with another item's place; giving it a conflict name"
	}
	x := s.Item(note.Item)
	if notice == "" || x == nil || before == nil || before.Agreed == nil { // what both sides never had was not moved: it is a conflict copy
		return
	}
	s.flow.deps.logger.Info(notice, slog.String("path", s.shown(syncdecide.OneDrive, before.Agreed.Place)),
		slog.String("local_path", s.shown(syncdecide.Here, x.Sides[syncdecide.Here].Place)),
		slog.String("remote_path", s.shown(syncdecide.OneDrive, x.Sides[syncdecide.OneDrive].Place)))
}

// logLeft says of every item that stays as it is though every step went well,
// which side of it, why, and which item it waits for.
func (s *stepWork) logLeft(mode syncdomain.SyncMode) {
	const record = "an item is left as it is"
	all := s.Left()
	for _, left := range all[:min(len(all), itemLogLimit)] {
		side := "local"
		if left.Side == syncdecide.OneDrive {
			side = "remote"
		}
		s.flow.deps.logger.Debug(record, slog.String("run_id", s.flow.runID), slog.String("mode", mode.String()),
			slog.Int64("item", int64(left.Item)), slog.String("path", s.pathOf(left.Item)),
			slog.String("side", side), slog.String("because", string(left.Reason)), slog.String("waits_for", s.pathOf(left.On.Item)))
	}
	s.logRest(record, len(all))
}

func (s *stepWork) logRest(record string, total int) {
	if total > itemLogLimit {
		s.flow.deps.logger.Debug("more of these are not logged one by one", slog.String("run_id", s.flow.runID),
			slog.String("record", record), slog.Int("total", total), slog.Int("logged", itemLogLimit))
	}
}

// pathOf names an item for the user: where it is here, or else on OneDrive.
func (s *stepWork) pathOf(key syncdecide.Key) string {
	return s.pathOn(syncdecide.ItemSide{Item: key, Side: syncdecide.Here})
}

// pathOn is where the side has the item, or else where the other has it.
func (s *stepWork) pathOn(at syncdecide.ItemSide) string {
	x, side := s.Item(at.Item), at.Side
	if x == nil {
		return ""
	}
	if away := x.Sides[side].Away.Path; away != "" {
		return away
	}
	isAt := func(side syncdecide.Side) bool { // which is known
		return x.Sides[side].Presence == syncdecide.Has && x.Sides[side].On().Name != ""
	}
	if !isAt(side) && isAt(side.Other()) {
		side = side.Other()
	}

	return s.shown(side, x.Sides[side].On())
}

// shown is where a side has a place, for a log, or why no path leads there.
func (s *stepWork) shown(side syncdecide.Side, place syncdecide.Place) string {
	path, err := syncdecide.PathOf(s.find, side, place)
	if err != nil {
		return err.Error()
	}

	return path
}

// deferred counts what a one-way run leaves on the side that it does not change.
func (s *stepWork) deferred() syncdomain.DeferredCounts {
	counts, causes := map[ActivityKind]int{}, s.Causes()
	for _, left := range s.Left() {
		end := causes[left.ItemSide]
		if left.Fate(&end) == syncdecide.OtherSide {
			step := s.StepLeft(&left)
			counts[activityOf(&step)]++
		}
	}

	return syncdomain.DeferredCounts{
		FolderCreates: counts[ActivityFolderCreate],
		Moves:         counts[ActivityLocalMove] + counts[ActivityRemoteMove],
		Downloads:     counts[ActivityDownload], Uploads: counts[ActivityUpload],
		LocalDeletes: counts[ActivityLocalDelete], RemoteDeletes: counts[ActivityRemoteDelete],
	}
}
