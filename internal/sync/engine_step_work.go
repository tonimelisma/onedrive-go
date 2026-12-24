package sync

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// itemLook is what a decision by item is made from: what is remembered, and
// what both sides hold.
type itemLook struct {
	// unread says that OneDrive did not answer about every item.
	unread bool
	// covered says that OneDrive has an item of this drive's own where a
	// folder of another engine is here.
	covered bool
	known   syncdecide.Known
	look    *syncdecide.Look
}

// readItemLook reads the look at both sides from store, and from OneDrive
// what its listing cannot answer.
func (flow *engineFlow) readItemLook(ctx context.Context, store *syncstore.SyncStore) (*itemLook, error) {
	protected := make([]string, 0)
	for _, root := range flow.roots.current() {
		protected = append(protected, root.Path)
	}
	options := &syncstore.LookOptions{
		Began: flow.remoteBegan, Answers: map[syncdecide.Read]*syncdecide.Entry{},
		Filter: syncdomain.NewContentFilter(flow.cfg.contentFilter), Protected: protected,
		Raced: flow.scanRaced, JustRaced: flow.scanJustRaced,
	}
	reader := directReader{source: flow.remote, rootID: flow.cfg.remoteRootItemID}
	unread := false
	learned := map[syncdecide.Read]*syncdecide.Entry{}
	for {
		known, look, err := store.ReadLook(ctx, options)
		if err != nil {
			return nil, fmt.Errorf(errReadingPlanningState, err)
		}
		_, reads, err := syncdecide.Recognize(known, look)
		if err != nil {
			return nil, fmt.Errorf("sync: recognizing the items: %w", err)
		}
		if len(reads) == 0 {
			if len(learned) > 0 {
				err = store.SaveAnswers(ctx, flow.cfg.driveID, learned)
			}

			return &itemLook{known: known, look: look, unread: unread, covered: covers(protected, look)}, err
		}
		for _, read := range reads {
			if unread { // OneDrive has just failed to answer
				options.Answers[read] = notRead(read, known, look)

				continue
			}
			entry, err := reader.answer(ctx, read)
			switch {
			case err == nil:
				options.Answers[read], learned[read] = entry, entry
			case ctx.Err() != nil || errors.Is(err, graph.ErrUnauthorized):
				return nil, fmt.Errorf("sync: reading an item on OneDrive that its listing left open: %w", err)
			default:
				unread = true
				options.Answers[read] = notRead(read, known, look)
				flow.deps.logger.Debug("could not read an item the listing left open; leaving it and the rest as they are",
					slog.String("item_id", read.Ref), slog.Any("error", err))
			}
		}
		flow.deps.logger.Debug("read items the listing left open directly", slog.Int("reads", len(reads)))
	}
}

// covers reports whether OneDrive's listing has an item at one of the paths.
// It is left alone there, and cannot come here before the folder is moved.
func covers(paths []string, look *syncdecide.Look) bool {
	if len(paths) == 0 {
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

		return e.LeftAlone && e.Facts.ID != "" && slices.Contains(paths, namekey.StoredPath(path))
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
		if listed[i].Ref == read.Ref {
			entry := listed[i]
			entry.LeftAlone = true

			return &entry
		}
	}
	entry := &syncdecide.Entry{Ref: read.Ref, Name: "unread:" + read.Ref, Type: syncdomain.ItemTypeFolder, LeftAlone: true}
	parent := syncdecide.Root
	for i := range known.Items {
		if there := &known.Items[i].Sides[syncdecide.OneDrive]; there.Facts.ID == read.Ref {
			entry.Name, entry.Type, parent = there.On().Name, known.Items[i].Type, there.Place.Parent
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
	switch {
	case errors.Is(err, graph.ErrNotFound):
		return nil, nil //nolint:nilnil // an item that is not there is an answer
	case err != nil:
		return nil, err
	case item != nil && !item.IsDeleted && !item.IsRoot && (item.ID == "" || item.Name == ""):
		return nil, fmt.Errorf("OneDrive answered with an item %q named %q", item.ID, item.Name)
	case item == nil || item.IsDeleted || item.IsRoot:
		return nil, nil //nolint:nilnil // as above
	}
	if r.source.remoteRootItemID != "" {
		if r.source.liveItemLeftMount(ctx, item, map[string]struct{}{r.source.remoteRootItemID: {}}) {
			return nil, nil //nolint:nilnil // as above
		}
	} else if r.rootID == "" {
		if err := r.meetRoot(ctx, item); err != nil {
			return nil, err
		}
	}

	return syncexec.RemoteEntry(item, r.rootID), nil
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

// decideByItem decides from a look, for as many times as it is asked: each
// decision is carried out on its own copy of the items.
func (look *itemLook) decide(policy *syncdecide.Policy) (*syncdecide.Decision, error) {
	seen, reads, err := syncdecide.Recognize(look.known, look.look)
	if err != nil {
		return nil, fmt.Errorf("sync: recognizing the items: %w", err)
	}
	if len(reads) > 0 {
		return nil, fmt.Errorf("sync: %d items on OneDrive were left open", len(reads))
	}
	decision, err := syncdecide.Decide(seen, policy)
	if err != nil {
		return nil, fmt.Errorf("sync: deciding: %w", err)
	}

	return decision, nil
}

// buildPlanByItem decides what the look shows by item. The plan it returns
// lists the steps as they would run if all went well, for the report, the dry
// run and the retry records; the steps that run come from its Steps.
func (flow *engineFlow) buildPlanByItem(
	ctx context.Context, mode syncdomain.SyncMode, opts RunOptions, observation *currentObservation,
) (*builtCurrentPlan, error) {
	start := flow.deps.now()
	policy, approved, err := flow.itemPolicy(ctx, opts, observation.items)
	if err != nil {
		return nil, err
	}
	// One decision at a time is in memory: each is as big as what changed.
	forecast, err := flow.forecastPlan(ctx, observation.items, policy, mode, opts)
	if err != nil {
		return nil, err
	}
	plan := forecast.plan
	if plan.DeferredByMode, err = flow.forecastDeferred(observation.items, policy, mode); err != nil {
		return nil, err
	}
	decision, err := observation.items.decide(policy)
	if err != nil {
		return nil, err
	}
	if !opts.DryRun {
		if err = flow.deps.store.SaveDecision(ctx, decision); err != nil {
			return nil, fmt.Errorf("sync: saving a decision: %w", err)
		}
		flow.scanJustRaced = false
		if observation.items.known.New {
			if err = flow.deps.store.NoteListing(ctx, flow.remoteBegan); err != nil {
				return nil, fmt.Errorf("sync: saving a decision: %w", err)
			}
		}
		if len(approved) > 0 {
			if err = flow.deps.store.ClearDeleteLedger(ctx, heldDeleteSides(approved)); err != nil {
				return nil, fmt.Errorf("sync: clearing the confirmed sides of the delete ledger: %w", err)
			}
		}
	}
	if observation.items.unread || observation.items.covered ||
		flow.anyMayBeFound(observation.items.known.Items, decision.Items) {
		plan.FollowUp.Dropped, plan.FollowUp.Unfinished = 1, 1
	}
	logDeleteSafetyHold(flow.deps.logger, plan.HeldDeletes)
	duration := flow.deps.since(start)
	flow.deps.perf.RecordPlan(plan.Count(), duration)
	flow.deps.logger.Debug("plan built",
		slog.String("by", "item"),
		slog.String("run_id", flow.runID),
		slog.Int("items", len(observation.items.known.Items)),
		slog.Int("settled", observation.items.known.Settled),
		slog.Int("actions", plan.Count()),
		countsLogGroup(forecast.counts),
		slog.Int("held_deletes", len(plan.HeldDeletes)),
		slog.Int("deferred_by_mode", plan.DeferredByMode.Total()),
		slog.Duration("duration", duration),
	)
	forecast.counts[syncdomain.ActionLocalMove] -= forecast.conflictCopies
	forecast.counts[syncdomain.ActionConflictCopy] += forecast.conflictCopies
	report := buildReportFromCounts(forecast.counts, plan.DeferredByMode, mode, opts)
	report.HeldLocalDeletes, report.HeldRemoteDeletes = countHeldDeletesBySide(plan.HeldDeletes)

	covered := observation.items.covered
	observation.items, decision.Items = nil, nil // the steps have what they need of them
	steps := newStepWork(syncdecide.OpenWork(decision, mode), flow, forecast.leftOut)
	if mode == syncdomain.SyncUploadOnly {
		steps.clashes = steps.nameClashes()
	}

	return &builtCurrentPlan{
		Plan: plan, Report: report, PendingRemoteObservation: observation.pendingRemoteObservation,
		Steps: steps, Forecast: forecast,
		Unread: plan.FollowUp.Unfinished > 0, Covered: covered,
	}, nil
}

// anyMayBeFound reports whether the next look says what became of an item this
// one missed. What is in a folder that cannot be read waits for the folder.
func (flow *engineFlow) anyMayBeFound(known []syncdecide.Item, decided []*syncdecide.Item) bool {
	mayBeFound := func(x *syncdecide.Item) bool {
		return x.Sides[syncdecide.Here].Missed && (!x.Sides[syncdecide.Here].Hidden || flow.scanRaced)
	}
	for i := range known {
		if mayBeFound(&known[i]) {
			return true
		}
	}

	return slices.ContainsFunc(decided, mayBeFound)
}

// itemPolicy is what a decision needs besides the look.
func (flow *engineFlow) itemPolicy(
	ctx context.Context, opts RunOptions, look *itemLook,
) (*syncdecide.Policy, []syncdomain.HeldDelete, error) {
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
		Approved: map[syncdecide.ItemSide]bool{}, MountPoints: map[syncdecide.Key]bool{},
		Now: flow.deps.now(),
	}
	policy.RecentDeletes[syncdecide.Here] = recent[syncdomain.DeleteSafetySideLocal]
	policy.RecentDeletes[syncdecide.OneDrive] = recent[syncdomain.DeleteSafetySideRemote]

	for i := range approved {
		policy.Approved[syncdecide.ItemSide{Item: syncdecide.Key(approved[i].Item), Side: decideSide(approved[i].Side)}] = true
	}
	if len(boundaries) == 0 {
		return policy, approved, nil
	}
	items := knownItems(&look.known)
	for _, boundary := range boundaries {
		for key, x := range items {
			if pathOn(items, syncdecide.Here, x.Sides[syncdecide.Here].On()) == boundary {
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

func (items itemsByKey) Item(key syncdecide.Key) *syncdecide.Item { return items[key] }

func knownItems(known *syncdecide.Known) itemsByKey {
	items := make(itemsByKey, len(known.Items))
	for i := range known.Items {
		items[known.Items[i].Key] = &known.Items[i]
	}

	return items
}

func pathOn(items itemsByKey, side syncdecide.Side, place syncdecide.Place) string {
	return sidePath(items, side, place)
}

// sidePath is where a side has a place, by the names its folders have there. A
// folder the side does not have yet is named by where the other one has it.
func sidePath(items interface {
	Item(key syncdecide.Key) *syncdecide.Item
}, side syncdecide.Side, place syncdecide.Place,
) string {
	path := place.Name
	for key, n := place.Parent, 0; key != syncdecide.Root && n < maxPathFolders; n++ {
		folder := items.Item(key)
		if folder == nil {
			break
		}
		on := folder.Sides[side].On()
		if folder.Sides[side].Presence == syncdecide.None {
			on = folder.Sides[side.Other()].On()
		}
		path, key = slashpath.Join(on.Name, path), on.Parent
	}

	return namekey.StoredPath(path)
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
	// failed (nameClashes).
	clashes []*syncexec.StepWork
}

func newStepWork(work *syncdecide.Work, flow *engineFlow, leftOut map[syncdecide.Key]bool) *stepWork {
	return &stepWork{
		Work: work, flow: flow, steps: map[int64]*syncexec.StepWork{}, leftOut: leftOut,
	}
}

// nameClashes are the creates of an upload-only run whose name OneDrive holds
// in another spelling. A run in both directions gives the item here another
// name first; this one leaves this side as it is, so the user has to rename one.
func (s *stepWork) nameClashes() (clashes []*syncexec.StepWork) {
	type name struct {
		in  syncdecide.Key
		key namekey.Key
	}
	nameOf := func(p syncdecide.Place) name { return name{in: p.Parent, key: namekey.Of(namekey.Stored(p.Name))} }
	var renamed []*syncdecide.Item
	taken := map[name]string{}
	for _, left := range s.Left() {
		x := s.Item(left.Item)
		if left.Side != syncdecide.Here {
			continue
		}
		there := &x.Sides[syncdecide.OneDrive]
		if there.Presence == syncdecide.Has {
			taken[nameOf(there.On())] = there.On().Name
		}
		// Made here and never in step with OneDrive: one that was is renamed.
		if left.Reason == syncdecide.OtherWay && x.Sides[syncdecide.Here].Presence == syncdecide.Has &&
			there.Presence != syncdecide.Gone && x.Agreed == nil {
			renamed = append(renamed, x)
		}
	}
	for _, x := range renamed {
		at := x.Sides[syncdecide.Here].On()
		if theirs := taken[nameOf(at)]; theirs != "" && theirs != at.Name {
			work := &syncexec.StepWork{
				Step: syncdecide.Step{
					Kind: syncdecide.Make, Item: x.Key, Type: x.Type, Side: syncdecide.OneDrive, To: at,
				},
				Clash: syncexec.NewRemoteNameTakenError(at.Name, theirs),
			}
			s.address(work)
			clashes = append(clashes, work)
		}
	}

	return clashes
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

// take registers the steps that can run now.
func (s *stepWork) take() []*syncdomain.TrackedAction {
	works := s.clashes
	s.clashes = nil
	steps := s.ready()
	for i := range steps {
		work := &syncexec.StepWork{Step: steps[i]}
		s.address(work)
		works = append(works, work)
	}
	ids := s.flow.sched.AllocateIDs(len(works))
	taken := make([]*syncdomain.TrackedAction, 0, len(works))
	for i, work := range works {
		s.steps[ids[i]] = work
		s.flow.deps.logger.Debug("action planned", append(append(
			s.flow.actionLogFields(&syncdomain.TrackedAction{Action: work.Action, ID: ids[i]}),
			slog.String("step", string(work.Step.Kind)), slog.Int64("item", int64(work.Step.Item))),
			plannedActionReasonFields(&work.Action)...)...)
		s.flow.sched.Register(&work.Action, ids[i])
		if ta := s.flow.sched.WireDeps(ids[i], nil); ta != nil {
			taken = append(taken, ta)
		}
	}

	return taken
}

// mayRun reports whether no step of the same item runs, which a move changes
// the tag of on OneDrive, and the step of an action shares no path with a
// running step that moves or deletes a folder, nor the other way round. The
// paths of one that may are brought up to date, and its worker finds it in the
// book.
func (s *stepWork) mayRun(ta *syncdomain.TrackedAction) bool {
	work := s.steps[ta.ID]
	if work == nil {
		return true
	}
	if s.flow.sched.AnyRunning(func(id int64) bool {
		running := s.steps[id]

		return running != nil && (running.Step.Item == work.Step.Item ||
			s.disturbs(&running.Step, &work.Step) || s.disturbs(&work.Step, &running.Step))
	}) {
		return false
	}
	s.address(work)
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
	work := s.steps[actionID]
	if work == nil {
		return
	}
	delete(s.steps, actionID)
	s.flow.stepBook.Drop(actionID)
	if work.Clash == nil { // nothing handed it out
		s.Done(&work.Step, work.Result)
	}
}

// address brings what a step knows of its item up to date and names it by the
// paths it has now.
func (s *stepWork) address(work *syncexec.StepWork) {
	step := &work.Step
	x := s.Item(step.Item)
	begun := step.Before.Begun
	step.Before, step.Source = x.Sides[step.Side], x.Sides[step.Side.Other()]
	step.Before.Begun = begun
	work.Action, work.Folders, work.SecondName, work.RemotePath = stepAction(s, step, s.flow), map[string]string{}, "", ""
	if second, has := step.Before.SecondName(); has && step.Side == syncdecide.Here {
		work.SecondName = sidePath(s, syncdecide.Here, second)
	}
	s.nameFolders(work)
}

// nameFolders finds OneDrive's IDs of the folders the step's operation will
// look for by path.
func (s *stepWork) nameFolders(work *syncexec.StepWork) {
	step := &work.Step
	id := func(key syncdecide.Key) string {
		if x := s.Item(key); x != nil {
			return x.Sides[syncdecide.OneDrive].Facts.ID
		}

		return ""
	}
	name := func(path string, folder syncdecide.Key) {
		if dir := slashpath.Dir(path); dir != "." && id(folder) != "" {
			work.Folders[dir] = id(folder)
		}
	}
	there := s.Item(step.Item).Sides[syncdecide.OneDrive]
	if there.Presence == syncdecide.Has {
		at := there.On()
		name(sidePath(s, syncdecide.OneDrive, at), at.Parent)
	}
	if step.Side != syncdecide.OneDrive || step.Kind == syncdecide.Delete {
		return
	}
	work.RemotePath = sidePath(s, syncdecide.OneDrive, step.To)
	name(work.Action.Path, step.To.Parent)
}

// stepAction is the operation that carries a step out that checkStep passed.
func stepAction(s *stepWork, step *syncdecide.Step, flow *engineFlow) syncdomain.Action {
	here, there := &s.Item(step.Item).Sides[syncdecide.Here], &s.Item(step.Item).Sides[syncdecide.OneDrive]
	herePath := sidePath(s, syncdecide.Here, here.On())
	therePath := sidePath(s, syncdecide.OneDrive, there.On())
	view := &syncdomain.PathView{}
	action := syncdomain.Action{Item: int64(step.Item), DriveID: flow.cfg.driveID, ItemID: there.Facts.ID, View: view}
	local := func() *syncdomain.LocalState { return localStateOf(step.Type, &here.Facts) }
	remote := func() *syncdomain.RemoteState {
		return &syncdomain.RemoteState{
			DriveID: flow.cfg.driveID, ItemID: there.Facts.ID, ItemType: step.Type, ETag: there.Facts.ETag,
			Hash: there.Facts.Hash, Size: there.Facts.Size, SizeKnown: !there.Facts.SizeUnknown, Mtime: there.Facts.ModTime,
		}
	}
	folder := step.Type == syncdomain.ItemTypeFolder
	switch {
	case step.Side == syncdecide.Here && step.Kind == syncdecide.Make:
		action.Path = sidePath(s, syncdecide.Here, step.To)
		action.Type, action.RequireMissingLocalTarget = syncdomain.ActionDownload, true
		if folder {
			action.Type, action.CreateSide = syncdomain.ActionFolderCreate, syncdomain.CreateLocal
		}
		view.Path, view.Remote = therePath, remote()
	case step.Side == syncdecide.Here && step.Kind == syncdecide.Write:
		action.Type, action.Path = syncdomain.ActionDownload, herePath
		view.Path, view.Remote, view.Local = therePath, remote(), local()
	case step.Side == syncdecide.Here && step.Kind == syncdecide.Delete:
		action.Type, action.Path = syncdomain.ActionLocalDelete, herePath
		view.Local, view.Baseline = local(), localBaseline(herePath, step.Type, &here.Facts)
	case step.Side == syncdecide.Here:
		action.Type, action.OldPath, action.Path = syncdomain.ActionLocalMove, herePath, sidePath(s, syncdecide.Here, step.To)
		view.Baseline = localBaseline(herePath, step.Type, &here.Facts)
	case step.Kind == syncdecide.Make && folder:
		action.Type, action.CreateSide, action.Path = syncdomain.ActionFolderCreate, syncdomain.CreateRemote, herePath
		action.ItemID, view.Local = "", local()
	case step.Kind == syncdecide.Make:
		action.Type, action.Path, action.ItemID, view.Local = syncdomain.ActionUpload, herePath, "", local()
	case step.Kind == syncdecide.Write:
		action.Type, action.Path = syncdomain.ActionUpload, herePath
		view.Path, view.Local, view.Remote = therePath, local(), remote()
	case step.Kind == syncdecide.Delete:
		action.Type, action.Path = syncdomain.ActionRemoteDelete, therePath
		if here.Presence == syncdecide.Gone {
			action.Path = herePath
		}
		view.Path, view.Remote = therePath, remote()
		s.nameSuccessor(step.Item, &action)
	default:
		action.Type, action.OldPath, action.Path = syncdomain.ActionRemoteMove, therePath, sidePath(s, syncdecide.OneDrive, step.To)
		view.Remote = remote()
	}

	return action
}

// nameSuccessor tells a delete on OneDrive which entry here took the item's
// former name: it is no sign that the deleted item came back.
func (s *stepWork) nameSuccessor(deleted syncdecide.Key, action *syncdomain.Action) {
	if x := s.Item(s.StandsHere(s.Item(deleted).Sides[syncdecide.Here].On())); x != nil && x.Key != deleted {
		action.DeletesReplacedHere = true
		action.View.Local = localStateOf(x.Type, &x.Sides[syncdecide.Here].Facts)
	}
}

func localStateOf(itemType syncdomain.ItemType, f *syncdecide.Facts) *syncdomain.LocalState {
	return &syncdomain.LocalState{
		ItemType: itemType, Size: f.Size, Hash: f.Hash, Mtime: f.ModTime, LocalCtime: f.ChangeTime,
		LocalDevice: f.Identity.Device, LocalInode: f.Identity.Inode, LocalBirthTime: f.Identity.BirthTime,
		LocalHasIdentity: f.HasIdentity,
	}
}

// localBaseline is what the entry here must still be for sync to move or
// delete it.
func localBaseline(path string, itemType syncdomain.ItemType, f *syncdecide.Facts) *syncdomain.BaselineEntry {
	return &syncdomain.BaselineEntry{
		Path: path, ItemType: itemType, LocalHash: f.Hash, LocalSize: f.Size, LocalSizeKnown: itemType == syncdomain.ItemTypeFile,
		LocalMtime: f.ModTime, LocalCtime: f.ChangeTime, LocalDevice: f.Identity.Device, LocalInode: f.Identity.Inode,
		LocalBirthTime: f.Identity.BirthTime, LocalHasIdentity: f.HasIdentity,
	}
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
	// conflictCopies are the moves here that make one: a file or folder that
	// OneDrive does not have moves only to get out of the way.
	conflictCopies int
	// leftOut are the items a tree being released does not get.
	leftOut map[syncdecide.Key]bool
}

func (f *planForecast) add(action *syncdomain.Action, listed bool) {
	f.counts[action.Type]++
	f.progress.plan(action)
	if !listed {
		f.plan.Unlisted++

		return
	}
	f.plan.Actions = append(f.plan.Actions, *action)
	f.plan.Deps = append(f.plan.Deps, nil)
}

func (flow *engineFlow) forecastPlan(
	ctx context.Context, look *itemLook, policy *syncdecide.Policy, mode syncdomain.SyncMode, opts RunOptions,
) (*planForecast, error) {
	isListed, err := flow.rememberedActions(ctx, opts)
	if err != nil {
		return nil, err
	}
	decision, err := look.decide(policy)
	if err != nil {
		return nil, err
	}
	f := &planForecast{
		plan: &syncdomain.ActionPlan{}, counts: map[syncdomain.ActionType]int{}, progress: Progress{Kind: ProgressPlanned},
	}
	if opts.ReleaseLocalTree {
		f.leftOut = newToTree(&look.known, decision)
		flow.deps.logger.Debug("plan of a tree being released leaves out items new to it", slog.Int("left_out", len(f.leftOut)))
	}
	decision.Items = nil // the work has them
	s := newStepWork(syncdecide.OpenWork(decision, mode), flow, f.leftOut)
	if mode == syncdomain.SyncUploadOnly {
		for _, clash := range s.nameClashes() {
			f.add(&clash.Action, isListed(&clash.Action))
		}
	}
	s.logRules(&look.known, decision.Notes)
	for _, held := range decision.Held {
		x := s.Item(held.Item)
		side := syncdomain.DeleteSafetySideRemote
		if held.Side == syncdecide.Here {
			side = syncdomain.DeleteSafetySideLocal
		}
		f.plan.HeldDeletes = append(f.plan.HeldDeletes, syncdomain.HeldDelete{
			Path: sidePath(s, held.Side, x.Sides[held.Side].On()), Side: side, Reason: held.Reason, ItemType: x.Type,
			ItemID: x.Sides[syncdecide.OneDrive].Facts.ID, Item: int64(x.Key),
		})
	}
	if err := s.forecast(func(step *syncdecide.Step, action *syncdomain.Action) {
		if step.Kind == syncdecide.Move && step.Side == syncdecide.Here && step.Source.Presence != syncdecide.Has {
			f.conflictCopies++
		}
		f.add(action, isListed(action))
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
	retried := make(map[syncdomain.RetryWorkID]bool, len(rows))
	for i := range rows {
		retried[rows[i].WorkKey().ID()] = true
	}

	return func(action *syncdomain.Action) bool {
		if retried[syncdomain.RetryWorkKeyForAction(action).ID()] {
			return true
		}
		if len(flow.supersedeStreaks) == 0 {
			return false
		}
		_, streak := flow.supersedeStreaks[supersedeStreakKeyOf(action)]

		return streak
	}, nil
}

// forecast carries the decision out as if every step went well, and shows the
// operation of each. An error stops the pass before any step runs.
func (s *stepWork) forecast(show func(*syncdecide.Step, *syncdomain.Action)) error {
	for steps := s.ready(); len(steps) > 0; steps = s.ready() {
		for i := range steps {
			if err := s.checkStep(&steps[i]); err != nil {
				return err
			}
			work := &syncexec.StepWork{Step: steps[i]}
			s.address(work)
			show(&work.Step, &work.Action)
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
		s.logMoveNotice(before.Item(note.Item), note)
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
	s.flow.deps.logger.Info(notice, slog.String("path", sidePath(s, syncdecide.OneDrive, before.Agreed.Place)),
		slog.String("local_path", sidePath(s, syncdecide.Here, x.Sides[syncdecide.Here].Place)),
		slog.String("remote_path", sidePath(s, syncdecide.OneDrive, x.Sides[syncdecide.OneDrive].Place)))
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

	return sidePath(s, side, x.Sides[side].On())
}

// forecastDeferred counts what a one-way run leaves: the steps a run in both
// directions takes on the side this one does not change.
func (flow *engineFlow) forecastDeferred(
	look *itemLook, policy *syncdecide.Policy, mode syncdomain.SyncMode,
) (deferred syncdomain.DeferredCounts, err error) {
	left := syncdecide.Here
	switch mode {
	case syncdomain.SyncBidirectional:
		return deferred, nil
	case syncdomain.SyncDownloadOnly:
		left = syncdecide.OneDrive
	case syncdomain.SyncUploadOnly:
	}
	decision, err := look.decide(policy)
	if err != nil {
		return deferred, err
	}
	s := newStepWork(syncdecide.OpenWork(decision, syncdomain.SyncBidirectional), flow, nil)
	counts := map[syncdomain.ActionType]int{}
	if err := s.forecast(func(step *syncdecide.Step, action *syncdomain.Action) {
		if step.Side == left {
			counts[action.Type]++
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
