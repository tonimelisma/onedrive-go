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

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// itemLook is what a decision is made from: what is remembered, and
// what both sides hold.
type itemLook struct {
	gaps  lookGaps
	known syncdecide.Known
	seen  *syncdecide.Seen
}

// readItemLook reads the look at both sides from store, and from OneDrive
// what its listing cannot answer.
func (flow *engineFlow) readItemLook(
	ctx context.Context, store *syncstore.SyncStore, goneFolders map[string]bool,
) (*itemLook, error) {
	protected, shortcuts := flow.roots.asLookedAt(goneFolders)
	now := syncdomain.StoredTimeNano(flow.deps.now())
	options := &syncstore.LookOptions{
		Began: flow.remoteBegan, Now: now, Answers: map[syncdecide.Read]*syncdecide.Entry{},
		Filter: syncdomain.NewContentFilter(flow.cfg.contentFilter), Protected: protected, Shortcuts: shortcuts,
	}
	reader := directReader{source: flow.remote, rootID: flow.cfg.remoteRootItemID}
	missed := map[syncdecide.Read]bool{}
	learned := map[syncdecide.Read]*syncdecide.Entry{}
	for {
		known, look, err := store.ReadLook(ctx, options)
		if err != nil {
			return nil, fmt.Errorf(errReadingPlanningState, err)
		}
		seen, reads, err := syncdecide.Recognize(known, look)
		if err != nil {
			return nil, fmt.Errorf("sync: recognizing the items: %w", err)
		}
		if len(reads) == 0 {
			late := seen.Late()
			forgot, err := flow.saveLearned(ctx, store, learned, late)
			if err != nil {
				return nil, err
			}
			if forgot { // what OneDrive lost is new to it
				learned = map[syncdecide.Read]*syncdecide.Entry{}

				continue
			}

			for itemID := range late {
				missed[syncdecide.Read{Ref: itemID}] = true
			}

			return &itemLook{known: known, seen: seen, gaps: lookGaps{missed: missed, covered: covers(protected, look)}}, nil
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
			case ctx.Err() != nil || errors.Is(err, graph.ErrUnauthorized):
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
	ctx context.Context, store *syncstore.SyncStore, learned map[syncdecide.Read]*syncdecide.Entry, late map[string]bool,
) (forgot bool, err error) {
	maps.DeleteFunc(learned, func(read syncdecide.Read, found *syncdecide.Entry) bool {
		return found == nil && late[read.Ref] || found != nil && found.Shared
	})
	if len(learned) == 0 {
		return false, nil
	}
	if forgot, err = store.SaveAnswers(ctx, flow.cfg.driveID, learned); err != nil {
		return false, fmt.Errorf("sync: saving what OneDrive answered: %w", err)
	}

	return forgot, nil
}

// covers reports whether OneDrive's listing has an item of the drive's own at one
// of the paths where the folder of a shared folder is. It cannot come here
// before that is moved.
func covers(kept map[string]syncstore.ProtectedPath, look *syncdecide.Look) bool {
	if len(kept) == 0 {
		return false
	}
	entries := look[syncdecide.OneDrive].Entries
	byRef := make(map[string]*syncdecide.Entry, len(entries))
	for i := range entries {
		byRef[entries[i].Ref] = &entries[i]
	}

	return slices.ContainsFunc(entries, func(e syncdecide.Entry) bool {
		path := e.Name
		for up, n := byRef[e.Parent], 0; up != nil && n < maxPathFolders; up, n = byRef[up.Parent], n+1 {
			path = slashpath.Join(up.Name, path)
		}

		return e.Facts.ID != "" && kept[namekey.StoredPath(path)].There
	})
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
	policy, approved, err := flow.itemPolicy(ctx, opts, observation)
	if err != nil {
		return nil, err
	}
	decision, err := syncdecide.Decide(observation.items.seen, policy)
	if err != nil {
		return nil, fmt.Errorf("sync: deciding: %w", err)
	}
	forecast, err := flow.forecastPlan(ctx, observation, decision, mode, opts)
	if err != nil {
		return nil, err
	}
	plan := forecast.plan
	if plan.DeferredByMode, err = flow.forecastDeferred(decision, mode); err != nil {
		return nil, err
	}
	if !opts.DryRun {
		if err = flow.deps.store.SaveDecision(ctx, decision); err != nil {
			return nil, fmt.Errorf("sync: saving a decision: %w", err)
		}
		if observation.items.known.Releasing && !opts.ReleaseLocalTree { // the folder is shared again
			if err = flow.deps.store.EndRelease(ctx); err != nil {
				return nil, fmt.Errorf("sync: ending the release of the local tree: %w", err)
			}
		}
		if len(approved) > 0 {
			if err = flow.deps.store.ClearDeleteLedger(ctx, heldDeleteSides(approved)); err != nil {
				return nil, fmt.Errorf("sync: clearing the confirmed sides of the delete ledger: %w", err)
			}
		}
	}
	gaps := observation.items.gaps
	logDeleteSafetyHold(flow.deps.logger, plan.HeldDeletes)
	observation.shortcuts.judge(observation.deletedShortcuts, plan.HeldDeletes)
	duration := flow.deps.since(start)
	flow.deps.perf.RecordPlan(plan.Count(), duration)
	flow.deps.logger.Debug("plan built",
		slog.String("run_id", flow.runID),
		slog.Int("items", len(observation.items.known.Items)),
		slog.Int("settled", observation.items.known.Settled),
		slog.Int("actions", plan.Count()),
		countsLogGroup(forecast.counts),
		slog.Int("held_deletes", len(plan.HeldDeletes)),
		slog.Int("deferred_by_mode", plan.DeferredByMode.Total()),
		slog.Duration("duration", duration),
	)
	report := buildReportFromCounts(forecast.counts, plan.DeferredByMode, mode, opts)
	report.HeldLocalDeletes, report.HeldRemoteDeletes = countHeldDeletesBySide(plan.HeldDeletes)

	observation.items = nil // the steps have what they need of it
	steps := newStepWork(syncdecide.OpenWork(decision, mode), flow, forecast.leftOut)
	if steps.clashes, err = steps.takenNames(); err != nil {
		return nil, err
	}

	return &runtimePlan{
		Plan: plan, Report: report, PendingRemoteObservation: observation.pendingRemoteObservation,
		Steps: steps, Progress: forecast.progress, Gaps: gaps, Shortcuts: observation.shortcuts,
	}, nil
}

// itemPolicy is what a decision needs besides the look.
func (flow *engineFlow) itemPolicy(
	ctx context.Context, opts RunOptions, observation *currentObservation,
) (*syncdecide.Policy, []syncdomain.HeldDelete, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, fmt.Errorf("sync: building current plan from observed state: %w", err)
	}
	approved, err := flow.approvedHeldDeletes(ctx, opts)
	if err != nil {
		return nil, nil, err
	}
	recent, err := flow.deps.store.RecentUnconfirmedDeletes(ctx, flow.deps.now().Add(-syncdomain.DeleteSafetyWindow))
	if err != nil {
		return nil, nil, fmt.Errorf("sync: reading the recent deletes the hold counts: %w", err)
	}
	boundaries, err := flow.deps.store.ListMountBoundaries(ctx)
	if err != nil {
		return nil, nil, fmt.Errorf("sync: reading the recorded mount points the hold guards: %w", err)
	}
	policy := &syncdecide.Policy{
		Approved: map[syncdecide.ItemDelete]bool{}, MountPoints: map[syncdecide.Key]bool{},
		Now: flow.deps.now(), SharedFolders: observation.sharedFolders,
	}
	for i := range observation.deletedShortcuts {
		shortcut := &observation.deletedShortcuts[i]
		policy.Shortcuts = append(policy.Shortcuts, syncdecide.Shortcut{
			ID: shortcut.ItemID, In: flow.roots.folderOnline(shortcut.ItemID), MountPoint: slices.Contains(boundaries, shortcut.Path),
		})
	}
	policy.RecentDeletes[syncdecide.Here] = recent[syncdomain.DeleteSafetySideLocal]
	policy.RecentDeletes[syncdecide.OneDrive] = recent[syncdomain.DeleteSafetySideRemote]

	for i := range approved {
		policy.Approved[syncdecide.ItemDelete{ID: approved[i].ItemID, From: decideSide(approved[i].Side)}] = true
	}
	if len(boundaries) == 0 {
		return policy, approved, nil
	}
	items := knownItems(&observation.items.known)
	for _, boundary := range boundaries {
		for key, x := range items {
			path, err := syncdecide.PathOf(items.find, syncdecide.Here, x.Sides[syncdecide.Here].On())
			if err != nil {
				return nil, nil, fmt.Errorf("sync: looking for the item at mount point %s: %w", boundary, err)
			}
			if path == boundary {
				policy.MountPoints[key] = true
			}
		}
	}

	return policy, approved, nil
}

func decideSide(side syncdomain.DeleteSafetySide) syncdecide.Side {
	if side == syncdomain.DeleteSafetySideLocal {
		return syncdecide.Here
	}

	return syncdecide.OneDrive
}

// itemsByKey finds an item, nil when it is not known.
type itemsByKey map[syncdecide.Key]*syncdecide.Item

func (items itemsByKey) find(key syncdecide.Key) (*syncdecide.Item, error) { return items[key], nil }

func knownItems(known *syncdecide.Known) itemsByKey {
	items := make(itemsByKey, len(known.Items))
	for i := range known.Items {
		items[known.Items[i].Key] = &known.Items[i]
	}

	return items
}

// maxPathFolders is deeper than any path either side can hold.
const maxPathFolders = 4096

// stepWork carries a decision out: it hands its steps to the scheduler as
// actions and tells the decision how each ended. The run's goroutine owns it;
// a step that is with a worker is the worker's.
type stepWork struct {
	*syncdecide.Work

	flow  *engineFlow
	steps map[int64]*syncexec.StepWork
	// leftOut are the items a tree being released does not get (newToTree).
	leftOut map[syncdecide.Key]bool
	// clashes are the creates not yet with the scheduler that end at once as
	// failed (takenNames).
	clashes []*syncexec.StepWork
	// goneThere are the IDs of the items that OneDrive has answered a step are gone.
	goneThere map[string]bool
}

func newStepWork(work *syncdecide.Work, flow *engineFlow, leftOut map[syncdecide.Key]bool) *stepWork {
	return &stepWork{
		Work: work, flow: flow, steps: map[int64]*syncexec.StepWork{}, leftOut: leftOut, goneThere: map[string]bool{},
	}
}

// takenNames are the creates an upload-only run cannot do because OneDrive
// holds the name in another spelling (syncdecide.NameTaken).
func (s *stepWork) takenNames() (clashes []*syncexec.StepWork, err error) {
	for _, left := range s.Left() {
		if left.Reason != syncdecide.NameTaken || left.On.Item == syncdecide.Root {
			continue
		}
		x, theirs := s.Item(left.Item), s.Item(left.On.Item).Sides[left.On.Side].On().Name
		at := x.Sides[left.Side].On()
		work := &syncexec.StepWork{
			Step: syncdecide.Step{
				Kind: syncdecide.Make, Item: x.Key, Type: x.Type, Side: syncdecide.OneDrive, To: at,
			},
		}
		if err := s.address(work); err != nil {
			return nil, err
		}
		work.Clash = syncexec.NewRemoteNameTakenError(at.Name, theirs)
		clashes = append(clashes, work)
	}

	return clashes, nil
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
		for n := 0; up != nil && n < maxPathFolders; n++ {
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
func (s *stepWork) take() []*syncdomain.TrackedAction {
	if s == nil {
		return nil
	}
	works := s.clashes
	s.clashes = nil
	steps := s.ready()
	for i := range steps {
		work := &syncexec.StepWork{Step: steps[i]}
		work.Clash = s.address(work)
		works = append(works, work)
	}
	ids := s.flow.sched.AllocateIDs(len(works))
	taken := make([]*syncdomain.TrackedAction, 0, len(works))
	for i, work := range works {
		s.steps[ids[i]] = work
		s.flow.deps.logger.Debug("action planned", append(append(
			s.flow.actionLogFields(&syncdomain.TrackedAction{Action: work.Action, ID: ids[i]}),
			slog.String("step", string(work.Step.Kind)), slog.Int64("item", int64(work.Step.Item))),
			plannedActionReasonFields(work)...)...)
		taken = append(taken, s.flow.sched.Track(&work.Action, ids[i]))
	}

	return taken
}

// mayRun reports whether no step of the same item runs, which a move changes
// the tag of on OneDrive, and the step of an action shares no path with a
// running step that moves or deletes a folder, nor the other way round. The
// paths of one that may are brought up to date, and its worker finds it in the
// book.
func (s *stepWork) mayRun(ta *syncdomain.TrackedAction) bool {
	if s == nil || s.steps[ta.ID] == nil {
		return true
	}
	work := s.steps[ta.ID]
	if s.flow.sched.AnyRunning(func(id int64) bool {
		running := s.steps[id]

		return running != nil && (running.Step.Item == work.Step.Item ||
			s.disturbs(&running.Step, &work.Step) || s.disturbs(&work.Step, &running.Step))
	}) {
		return false
	}
	if err := s.address(work); err != nil {
		work.Clash = err
	}
	ta.Action = work.Action
	s.flow.stepBook.Put(ta.ID, work)

	return true
}

// disturbs reports whether folder, a step that moves or deletes a folder,
// changes a path the other step uses.
func (s *stepWork) disturbs(folder, other *syncdecide.Step) bool {
	if folder.Type != syncdomain.ItemTypeFolder || folder.Kind == syncdecide.Make || folder.Item == other.Item {
		return false
	}

	return s.isIn(other.Item, folder) || other.Side == folder.Side && s.isIn(other.To.Parent, folder)
}

func (s *stepWork) isIn(key syncdecide.Key, folder *syncdecide.Step) bool {
	for n := 0; key != syncdecide.Root && n < maxPathFolders; n++ {
		if key == folder.Item {
			return true
		}
		x := s.Item(key)
		if x == nil {
			return false
		}
		key = x.Sides[folder.Side].On().Parent
	}

	return false
}

// done tells the decision how the step of an action ended.
func (s *stepWork) done(actionID int64) {
	if s == nil || s.steps[actionID] == nil {
		return
	}
	work := s.steps[actionID]
	delete(s.steps, actionID)
	s.flow.stepBook.Drop(actionID)
	if taken := (*syncexec.RemoteNameTakenError)(nil); !errors.As(work.Clash, &taken) { // which nothing handed out
		s.Done(&work.Step, work.Result)
	}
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

// itemOf is the item an action works on.
func (s *stepWork) itemOf(actionID int64) syncdecide.Key {
	if s == nil || s.steps[actionID] == nil {
		return syncdecide.Root
	}

	return s.steps[actionID].Step.Item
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
	work.Action = stepAction(s, paths, step, s.flow)
	work.SecondName, work.In, work.Into, work.IntoIsNew, work.StandsHere = "", "", "", false, nil
	if there := &x.Sides[syncdecide.OneDrive]; there.Presence == syncdecide.Has {
		work.In = s.folderID(there.On().Parent)
	}
	if step.Side == syncdecide.OneDrive && step.Kind == syncdecide.Delete {
		if known, at := s.StandsHere(work.Path); known != nil && known != x {
			work.StandsHere = &syncexec.Standing{Path: at, Type: known.Type, Facts: known.Sides[syncdecide.Here].Facts}
		}
	} else if step.Side == syncdecide.OneDrive {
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

// stepAction is the operation that carries a step out that checkStep passed.
func stepAction(s *stepWork, paths *stepPaths, step *syncdecide.Step, flow *engineFlow) syncdomain.Action {
	here, there := &s.Item(step.Item).Sides[syncdecide.Here], &s.Item(step.Item).Sides[syncdecide.OneDrive]
	herePath := paths.at(syncdecide.Here, here.On())
	therePath := paths.at(syncdecide.OneDrive, there.On())
	action := syncdomain.Action{
		Item: int64(step.Item), ItemType: step.Type, DriveID: flow.cfg.driveID, ItemID: there.Facts.ID,
	}
	folder := step.Type == syncdomain.ItemTypeFolder
	switch {
	case step.Side == syncdecide.Here && step.Kind == syncdecide.Make:
		action.Path = paths.at(syncdecide.Here, step.To)
		action.Type = syncdomain.ActionDownload
		if folder {
			action.Type, action.CreateSide = syncdomain.ActionFolderCreate, syncdomain.CreateLocal
		}
	case step.Side == syncdecide.Here && step.Kind == syncdecide.Write:
		action.Type, action.Path = syncdomain.ActionDownload, herePath
	case step.Side == syncdecide.Here && step.Kind == syncdecide.Delete:
		action.Type, action.Path = syncdomain.ActionLocalDelete, herePath
	case step.Side == syncdecide.Here:
		action.Type, action.OldPath, action.Path = localMoveType(step), herePath, paths.at(syncdecide.Here, step.To)
	case step.Kind == syncdecide.Make && folder:
		action.Type, action.CreateSide, action.Path = syncdomain.ActionFolderCreate, syncdomain.CreateRemote, herePath
		action.ItemID = ""
	case step.Kind == syncdecide.Make:
		action.Type, action.Path, action.ItemID = syncdomain.ActionUpload, herePath, ""
	case step.Kind == syncdecide.Write:
		action.Type, action.Path = syncdomain.ActionUpload, herePath
	case step.Kind == syncdecide.Delete:
		action.Type, action.Path = syncdomain.ActionRemoteDelete, therePath
		if here.Presence == syncdecide.Gone {
			action.Path = herePath
		}
	default:
		action.Type, action.OldPath, action.Path = syncdomain.ActionRemoteMove, therePath, paths.at(syncdecide.OneDrive, step.To)
	}

	return action
}

// localMoveType tells a move here from a conflict copy: what OneDrive does not
// have moves only to get out of the way.
func localMoveType(step *syncdecide.Step) syncdomain.ActionType {
	if step.Kind == syncdecide.Move && step.Source.Presence != syncdecide.Has {
		return syncdomain.ActionConflictCopy
	}

	return syncdomain.ActionLocalMove
}

// stepRecords keeps the steps in the store.
type stepRecords struct {
	*syncstore.SyncStore

	driveID driveid.ID
}

func (r *stepRecords) RecordStep(ctx context.Context, work *syncexec.StepWork) error {
	commit := &syncstore.StepCommit{
		Step: &work.Step, Result: work.Result, DriveID: r.driveID,
		Kept: work.Kept,
	}

	return r.CommitStep(ctx, commit)
}

// planForecast is what the steps of a decision do if every one goes well.
type planForecast struct {
	// plan has what is held back and the number of actions. Of the actions it
	// lists what a dry run shows, and otherwise those something is remembered
	// about: a first sync has one for every file.
	plan     *syncdomain.ActionPlan
	counts   map[syncdomain.ActionType]int
	progress Progress
	// leftOut are the items a tree being released does not get.
	leftOut map[syncdecide.Key]bool
}

func (f *planForecast) add(work *syncexec.StepWork, listed bool) {
	f.counts[work.Type]++
	f.progress.plan(work)
	if !listed {
		f.plan.Unlisted++

		return
	}
	f.plan.Actions = append(f.plan.Actions, work.Action)
}

func (flow *engineFlow) forecastPlan(
	ctx context.Context, observation *currentObservation, decision *syncdecide.Decision, mode syncdomain.SyncMode, opts RunOptions,
) (*planForecast, error) {
	known := &observation.items.known
	isListed, err := flow.rememberedActions(ctx, opts)
	if err != nil {
		return nil, err
	}
	f := &planForecast{
		plan: &syncdomain.ActionPlan{}, counts: map[syncdomain.ActionType]int{}, progress: Progress{Kind: ProgressPlanned},
	}
	if opts.ReleaseLocalTree {
		f.leftOut = newToTree(known, decision)
		flow.deps.logger.Debug("plan of a tree being released leaves out items new to it", slog.Int("left_out", len(f.leftOut)))
	}
	s := newStepWork(syncdecide.OpenWork(decision, mode), flow, f.leftOut)
	clashes, err := s.takenNames()
	if err != nil {
		return nil, err
	}
	for _, clash := range clashes {
		f.add(clash, isListed(&clash.Action))
	}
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
	if err := s.forecast(func(work *syncexec.StepWork) {
		f.add(work, isListed(&work.Action))
		if opts.DryRun {
			flow.deps.logger.Debug("dry run: action planned, not run",
				append(plannedActionLogFields(&work.Action), plannedActionReasonFields(work)...)...)
		}
	}); err != nil {
		return nil, err
	}
	s.logLeft(mode)

	return f, nil
}

// rememberedActions tells the actions a plan lists: all of a dry run, and
// otherwise those with a retry in the store or a streak of supersedes, which
// end with the plan that no longer has them.
func (flow *engineFlow) rememberedActions(ctx context.Context, opts RunOptions) (func(*syncdomain.Action) bool, error) {
	if opts.DryRun {
		return func(*syncdomain.Action) bool { return true }, nil
	}
	rows, err := flow.deps.store.ListRetryWork(ctx)
	if err != nil {
		return nil, fmt.Errorf("sync: listing retry_work for the plan: %w", err)
	}
	retried := make(map[syncdomain.RetryWorkKey]bool, len(rows))
	for i := range rows {
		retried[rows[i].Work().Key()] = true
	}

	return func(action *syncdomain.Action) bool {
		if retried[syncdomain.RetryWorkForAction(action).Key()] {
			return true
		}
		if len(flow.supersedeStreaks) == 0 {
			return false
		}
		_, streak := flow.supersedeStreaks[syncdomain.RetryWorkForAction(action).Key()]

		return streak
	}, nil
}

// forecast carries the decision out as if every step went well, and shows the
// operation of each. An error stops the pass before any step runs.
func (s *stepWork) forecast(show func(*syncexec.StepWork)) error {
	for steps := s.ready(); len(steps) > 0; steps = s.ready() {
		for i := range steps {
			if err := s.checkStep(&steps[i]); err != nil {
				return err
			}
			work := &syncexec.StepWork{Step: steps[i]}
			if err := s.address(work); err != nil {
				return err
			}
			show(work)
			s.Done(&work.Step, forecastResult(&work.Step))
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

// errUnknownStep says that sync has no operation for a step. It is a bug.
var errUnknownStep = errors.New("sync: no operation carries this step out")

// checkStep refuses a step that stepAction would carry out as something else:
// one of a kind, a side or an item type it does not name, and a folder that
// would be transferred as the content of a file.
func (s *stepWork) checkStep(step *syncdecide.Step) error {
	folder := step.Type == syncdomain.ItemTypeFolder
	known := folder || step.Type == syncdomain.ItemTypeFile
	switch step.Kind {
	case syncdecide.Write:
		known = known && !folder
	case syncdecide.Make, syncdecide.Move, syncdecide.SetAside, syncdecide.Delete:
	default:
		known = false
	}
	if known && (step.Side == syncdecide.Here || step.Side == syncdecide.OneDrive) {
		return nil
	}

	return fmt.Errorf("%w: %q: kind %q, side %d, item type %s", errUnknownStep, s.pathOf(step.Item), step.Kind, step.Side, step.Type)
}

// pathOf names an item for the user: where it is here, or else on OneDrive.
func (s *stepWork) pathOf(key syncdecide.Key) string {
	x := s.Item(key)
	if x == nil {
		return ""
	}
	side := syncdecide.Here
	if x.Sides[side].Presence == syncdecide.None {
		side = syncdecide.OneDrive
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

// forecastDeferred counts what a one-way run leaves: the steps a run in both
// directions takes on the side this one does not change.
func (flow *engineFlow) forecastDeferred(
	decision *syncdecide.Decision, mode syncdomain.SyncMode,
) (deferred syncdomain.DeferredCounts, err error) {
	left := syncdecide.Here
	switch mode {
	case syncdomain.SyncBidirectional:
		return deferred, nil
	case syncdomain.SyncDownloadOnly:
		left = syncdecide.OneDrive
	case syncdomain.SyncUploadOnly:
	}
	s := newStepWork(syncdecide.OpenWork(decision, syncdomain.SyncBidirectional), flow, nil)
	counts := map[syncdomain.ActionType]int{}
	if err := s.forecast(func(work *syncexec.StepWork) {
		if work.Step.Side == left {
			counts[work.Type]++
		}
	}); err != nil {
		return deferred, err
	}
	deferred = syncdomain.DeferredCounts{
		FolderCreates: counts[syncdomain.ActionFolderCreate],
		Moves:         counts[syncdomain.ActionLocalMove] + counts[syncdomain.ActionRemoteMove],
		Downloads:     counts[syncdomain.ActionDownload], Uploads: counts[syncdomain.ActionUpload],
		LocalDeletes: counts[syncdomain.ActionLocalDelete], RemoteDeletes: counts[syncdomain.ActionRemoteDelete],
	}

	return deferred, nil
}

func forecastResult(step *syncdecide.Step) *syncdecide.Result {
	result := &syncdecide.Result{Facts: step.Before.Facts, Version: step.Version}
	switch step.Kind {
	case syncdecide.Delete:
		result.Facts = syncdecide.Facts{}
	case syncdecide.Make, syncdecide.Write:
		result.Facts = step.Source.Facts
		result.Facts.ID = step.Before.Facts.ID
	case syncdecide.Move, syncdecide.SetAside:
		result.Version = step.Before.Version
	}
	if step.Side == syncdecide.OneDrive && result.Facts.ID == "" {
		result.Facts.ID = fmt.Sprintf("new:%d", step.Item)
	}

	return result
}
