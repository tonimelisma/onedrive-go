package sync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"path/filepath"
	"slices"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncobserve"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// placement is one pass over the shared folders that brings each one's folder
// here and its shortcut on OneDrive to the same place
// (syncshortcut.NextPlaceStep). It goes over them until nothing moves any more:
// what one leaves, another may have been waiting for. When what is at a shared
// folder's place is itself leaving it, and somebody waits for the place the shared
// folder has now, it steps aside under a temporary name: so a ring of any length,
// through the drive's own items too, comes apart.
type placement struct {
	*shortcutRoots
	records []syncshortcut.ShortcutRootRecord
	scan    placementScan
	// tried is the shared folders for which something failed: not again in this
	// pass, by index.
	tried []bool
	// own is what decided found, nil before it was asked.
	own   *ownDecision
	moved bool
	placed
}

// placed is what a placement came to: whether a record changed, whether a shared
// folder stayed as it is only because nothing was decided about what is at its place,
// and what it did that the user is told.
type placed struct {
	changed, undecided bool
	did                []Activity
}

// didMake takes note that a folder was made here.
func (p *placed) didMake(at string) {
	p.did = append(p.did, Activity{Kind: ActivityFolderCreate, Path: at, Folder: true, Success: true})
}

// didMove takes note that a folder here moved, from where the user knew it: one that has
// its name back did not move, and one that had none they knew is new to them.
func (p *placed) didMove(from, to string) {
	switch from {
	case to:
	case "":
		p.didMake(to)
	default:
		p.did = append(p.did, Activity{Kind: ActivityLocalMove, Path: to, OldPath: from, Folder: true, Success: true})
	}
}

// placementPreview is what the placement of a dry run would do here, by record ID. The disk
// stays as it is, and the records with it, though they are a copy: what only the rest of the
// sync could tell once a folder is somewhere else is not known. A shortcut that is moved or
// removed is that in the copy of the records, since nothing looks at OneDrive again.
type placementPreview struct {
	// toMake is the shared folders that would get a folder, and said all of whose
	// folder something would be done.
	toMake, said map[string]bool
}

func newPlacementPreview() *placementPreview {
	return &placementPreview{toMake: make(map[string]bool), said: make(map[string]bool)}
}

// planned reports whether this is a dry run that has said what becomes of the i-th shared
// folder's folder.
func (p *placement) planned(i int) bool {
	return p.preview != nil && p.preview.said[p.records[i].ID()]
}

// asksForPlan reports whether there is something for a plan to do: to take in what
// changed, or to decide.
func (p placed) asksForPlan() bool { return p.changed || p.undecided }

// placementScan is what the caller of a placement knows from the scan before it.
type placementScan struct {
	// made is whether the placement follows a scan of the whole sync folder.
	made bool
	// gone is the shared folders whose folder it did not find anywhere, by record ID.
	gone map[string]bool
	// deletes is the verdict of the delete-safety hold on the shortcuts of those,
	// by item ID: whether they may be removed. One without a verdict stays.
	deletes map[string]bool
	// decide decides about the drive's own items (placement.decided), nil when no
	// scan was just made.
	decide func(ctx context.Context) (*ownDecision, error)
	// planned is whether the placement follows a plan, so what that holds is what the
	// store has.
	planned bool
	// transfers is whether transfers of the drive's own run: one can need a name at
	// which nothing stands yet.
	transfers bool
}

// ownDecision is the decision about the drive's own items, to be asked and not carried
// out.
type ownDecision struct {
	*syncdecide.Foresight

	// vanishedHere is whether nothing is here and the deletes on OneDrive wait for that.
	vanishedHere bool
}

// place runs one placement and reports what it came to. Every step is
// safe to repeat: a stop between an effect and its record leaves places the next
// scan and the next change list tell again.
func (s *shortcutRoots) place(ctx context.Context, scan placementScan) (placed, error) {
	p, err := s.newPlacement(ctx, scan)
	if err != nil || len(p.records) == 0 {
		return placed{}, err
	}
	for i := range p.records {
		if err := p.recognize(ctx, i); err != nil {
			return p.placed, err
		}
	}
	if err := p.settleAll(ctx); err != nil || !p.changed {
		return p.placed, err
	}
	if err := s.roots.refresh(ctx); err != nil {
		return p.placed, fmt.Errorf("sync: refresh shortcut protected roots: %w", err)
	}

	return p.placed, nil
}

// settleAll settles every shared folder until none moves any more.
func (p *placement) settleAll(ctx context.Context) error {
	// Each round but the last moves something, and nothing moves more than
	// aside and home.
	for range 2*len(p.records) + 1 {
		p.moved, p.undecided = false, false
		// The removed ones first: they leave places free.
		for _, removed := range []bool{true, false} {
			for i := range p.records {
				if p.records[i].Removed() != removed || p.tried[i] {
					continue
				}
				err := p.settle(ctx, i)
				if errors.Is(err, errNotDecided) { // it stays as it is: the next look decides
					p.undecided = true
				} else if err != nil {
					return err
				}
			}
		}
		if !p.moved {
			break
		}
	}

	return nil
}

func (s *shortcutRoots) newPlacement(ctx context.Context, scan placementScan) (*placement, error) {
	records, err := s.store.ListShortcutRoots(ctx)
	if err != nil {
		return nil, fmt.Errorf("sync: read shared folders to place: %w", err)
	}

	return &placement{shortcutRoots: s, records: records, scan: scan, tried: make([]bool, len(records))}, nil
}

// scanned is a placement after the scan that saw seen.
func scanned(seen *syncshortcut.SightingOutcome) placementScan {
	return placementScan{made: true, gone: seen.Gone}
}

// judge takes over what the delete-safety hold said of deleted: held is what it holds.
func (s *placementScan) judge(deleted, held []syncdomain.HeldDelete) {
	s.deletes = make(map[string]bool, len(deleted))
	for i := range deleted {
		s.deletes[deleted[i].ItemID] = !slices.ContainsFunc(held, func(kept syncdomain.HeldDelete) bool {
			return kept.ItemID == deleted[i].ItemID
		})
	}
}

// deletedHere is the shared folders whose folder the user deleted, as deletes on
// OneDrive of their shortcuts, which the delete-safety hold is to judge whatever the sync's direction, and how
// many shared folders had a folder here.
func (s *shortcutRoots) deletedHere(
	ctx context.Context, scan placementScan,
) (deleted []syncdomain.HeldDelete, folders int, err error) {
	p, err := s.newPlacement(ctx, scan)
	if err != nil {
		return nil, 0, err
	}
	for i := range p.records {
		record := &p.records[i]
		if p.preview != nil && p.preview.toMake[record.ID()] {
			folders++ // a sync has made it by now
		}
		if record.Removed() || record.LocalRootIdentity == nil {
			continue
		}
		folders++
		if p.folderHere(i) != syncshortcut.FolderGone || p.excluded(record.LocalPath) {
			continue
		}
		if step, _ := record.NextPlaceStep(syncshortcut.FolderGone, nil); step == syncshortcut.PlaceStepRemoveShortcut {
			deleted = append(deleted, syncdomain.HeldDelete{
				Path: record.LocalPath, Side: syncdomain.DeleteSafetySideRemote,
				ItemType: syncdomain.ItemTypeFolder, ItemID: record.BindingItemID,
			})
		}
	}

	return deleted, folders, nil
}

// become records what the i-th shared folder became.
func (p *placement) become(ctx context.Context, i int, next *syncshortcut.ShortcutRootRecord) error {
	if syncshortcut.ShortcutRootRecordsEqual(&p.records[i], next) {
		return nil
	}
	stored, err := p.recordRootChange(ctx, &p.records[i], next)
	if err != nil || !stored {
		return err
	}
	before := p.records[i]
	p.records[i] = *next
	p.changed = true
	p.moved = p.moved || before.LocalPath != next.LocalPath || before.Online != next.Online || before.Removed() != next.Removed()

	return nil
}

// failed records why what was to be done for the i-th shared folder could not be.
func (p *placement) failed(ctx context.Context, i int, why string) error {
	p.tried[i] = true

	return p.held(ctx, i, why)
}

// held records why the i-th shared folder's folder and shortcut are not at one
// place. While its folder is there, it goes on syncing.
func (p *placement) held(ctx context.Context, i int, why string) error {
	return p.become(ctx, i, p.heldBack(i, why))
}

func (p *placement) heldBack(i int, why string) *syncshortcut.ShortcutRootRecord {
	if p.folderHere(i) == syncshortcut.FolderThere {
		return p.records[i].HeldBack(why)
	}

	return p.records[i].Waiting(why)
}

// settle does what there is to do for the i-th shared folder now.
func (p *placement) settle(ctx context.Context, i int) error {
	if p.planned(i) {
		return nil
	}
	record := &p.records[i]
	folder := p.folderHere(i)
	if record.Removed() {
		return p.settleRemoved(ctx, i, folder)
	}
	if by := syncshortcut.SyncedBy(p.records, i); by != nil && folder != syncshortcut.FolderGone {
		return p.become(ctx, i, record.Waiting(syncshortcut.WaitsForDuplicate(by.DisplayPath())).AsAsked())
	}
	// The scan said why.
	if folder == syncshortcut.FolderUnknown || folder == syncshortcut.FolderNotMade && !p.mayGetFolder(i) {
		return nil
	}
	online, _, err := p.roots.onlinePath(ctx, record.Online)
	if err != nil {
		return err
	}
	// A place the user's filters exclude is not touched: no folder is made or
	// moved there, and no shortcut changes for what is or is not there. A shared folder
	// whose folder is there does not sync; one that has only its shortcut there does.
	switch {
	case record.SetAside():
	case p.excluded(record.LocalPath):
		return p.become(ctx, i, record.Waiting(syncshortcut.WaitsForExcluded(record.LocalPath)).AsAsked())
	case p.excluded(online):
		return p.become(ctx, i, p.heldBack(i, syncshortcut.WaitsForExcluded(online)).AsAsked())
	}

	return p.takeStep(ctx, i, folder)
}

// mayGetFolder reports whether the i-th shared folder, which has no folder here, is to
// get one.
func (p *placement) mayGetFolder(i int) bool {
	state := p.records[i].State

	return (state == syncshortcut.ShortcutRootStateActive || state == syncshortcut.ShortcutRootStateWaiting) &&
		syncshortcut.SyncedBy(p.records, i) == nil
}

// settleRemoved is settle for one that is on its way out: only its folder counts,
// not where its shortcut was.
func (p *placement) settleRemoved(ctx context.Context, i int, folder syncshortcut.FolderHere) error {
	record := &p.records[i]
	switch folder {
	case syncshortcut.FolderNotMade, syncshortcut.FolderGone:
		return p.become(ctx, i, record.Gone())
	case syncshortcut.FolderUnknown:
		return nil
	case syncshortcut.FolderThere:
	}
	switch {
	case p.excluded(record.LocalPath) && !record.SetAside():
		return p.become(ctx, i, record.LeftHere())
	case record.State == syncshortcut.ShortcutRootStateRemovedReleasePending && p.mode != syncdomain.SyncUploadOnly:
		return p.release(ctx, i)
	case record.State == syncshortcut.ShortcutRootStateRemovedFinalDrain:
		return p.become(ctx, i, record.Draining(p.mode, p.sharedFolderIn(record.LocalPath)))
	}

	return nil
}

// folderHere is what is known now of the i-th shared folder's folder: it is where it was
// last known to be, which this client may have changed since the scan, or else it is what
// the scan said.
func (p *placement) folderHere(i int) syncshortcut.FolderHere {
	record := &p.records[i]
	switch {
	case record.LocalRootIdentity == nil:
		return syncshortcut.FolderNotMade
	case record.Doubt == syncshortcut.FolderDiffers:
		return syncshortcut.FolderUnknown
	}
	if at, there := p.syncTree.FolderAt(record.LocalPath); there && synctree.SameFolder(*record.LocalRootIdentity, at) {
		return syncshortcut.FolderThere
	}
	if p.scan.gone[record.ID()] {
		return syncshortcut.FolderGone
	}

	return syncshortcut.FolderUnknown
}

func (p *placement) excluded(localPath string) bool {
	return localPath != "" && syncshortcut.ShortcutRootExcludedByContentFilter(p.contentFilter, localPath)
}

// nextStep is what the i-th shared folder does next.
func (p *placement) nextStep(
	ctx context.Context, i int, folder syncshortcut.FolderHere,
) (step syncshortcut.PlaceStep, target syncshortcut.Place, err error) {
	var at *syncshortcut.Place
	if folder == syncshortcut.FolderThere {
		if at, err = p.placeHere(ctx, p.records[i].LocalPath); err != nil {
			return syncshortcut.PlaceStepNone, target, err
		}
	}
	step, target = p.records[i].NextPlaceStep(folder, at)

	return step, target, nil
}

func (p *placement) takeStep(ctx context.Context, i int, folder syncshortcut.FolderHere) error {
	record := &p.records[i]
	step, target, err := p.nextStep(ctx, i, folder)
	if err != nil {
		return err
	}
	switch step {
	case syncshortcut.PlaceStepAgree:
		return p.become(ctx, i, record.Placed(record.LocalPath, *record.LocalRootIdentity, target))
	case syncshortcut.PlaceStepMakeFolder:
		return p.makeFolder(ctx, i, target)
	case syncshortcut.PlaceStepRemoveShortcut:
		return p.removeShortcut(ctx, i)
	case syncshortcut.PlaceStepMoveShortcut:
		return p.moveShortcut(ctx, i, target)
	case syncshortcut.PlaceStepMoveFolder:
		return p.moveFolder(ctx, i, target)
	case syncshortcut.PlaceStepNone:
	}
	if folder == syncshortcut.FolderThere {
		if p.isInAnother(record.LocalPath) {
			return p.held(ctx, i, syncshortcut.WaitsInAnother(record.LocalPath))
		}

		return p.held(ctx, i, syncshortcut.WaitsForFolderOnline)
	}

	return p.held(ctx, i, syncshortcut.WaitsForNameOfShortcut)
}

// modeHolds reports whether the sync's mode is all that keeps the i-th shared folder
// from step, and records that. why is what is in the way, empty when nothing is, and
// leaves whether that goes by itself: only what stays in any mode is the user's to
// move, so it is said in every one. A folder that is there syncs where it is until a
// sync may move the other side.
func (p *placement) modeHolds(
	ctx context.Context, i int, step syncshortcut.PlaceStep, why string, leaves bool,
) (bool, error) {
	if step.AllowedIn(p.mode) || why != "" && !leaves {
		return false, nil
	}
	record := &p.records[i]
	next := record.GoingOn()
	switch step {
	case syncshortcut.PlaceStepRemoveShortcut:
		next = record.Waiting(syncshortcut.WaitsForUploads).AsAsked()
	case syncshortcut.PlaceStepMakeFolder:
		next = record.Waiting(syncshortcut.WaitsForDownloads).AsAsked()
	case syncshortcut.PlaceStepNone, syncshortcut.PlaceStepAgree,
		syncshortcut.PlaceStepMoveShortcut, syncshortcut.PlaceStepMoveFolder:
	}

	return true, p.become(ctx, i, next)
}

// isSyncedFolder reports whether found is the folder entry was synced as.
func isSyncedFolder(entry *syncdomain.SyncedEntry, found synctree.RootIdentity) bool {
	own, known := entry.FileIdentity()

	return known && entry.ItemType == syncdomain.ItemTypeFolder && synctree.SameFolder(
		synctree.RootIdentity{Device: own.Device, Inode: own.Inode, BirthTime: own.BirthTime}, found)
}

// syncedFolderAt is the ID on OneDrive of the drive's own synced folder that is at the
// stored path dir now, empty when that is none. The drive's own sync may not have
// recorded its new path yet, and a followed link has the identity of the folder it leads
// to. So when it is not where it was synced, the decision says which item it is, as it
// does for the plan.
func (p *placement) syncedFolderAt(ctx context.Context, dir string) (itemID string, err error) {
	found, ok := p.syncTree.FolderAt(dir)
	if !ok {
		return "", nil
	}
	entry, err := p.store.StandsAt(ctx, dir)
	if err != nil {
		return "", fmt.Errorf("sync: read the synced folder at %s: %w", dir, err)
	}
	if entry != nil && isSyncedFolder(entry, found) {
		return entry.ItemID, nil
	}
	entries, err := p.store.SyncedWithInode(ctx, found.Inode)
	if err != nil {
		return "", fmt.Errorf("sync: find the synced folder that is at %s now: %w", dir, err)
	}
	if !slices.ContainsFunc(entries, func(entry syncdomain.SyncedEntry) bool { return isSyncedFolder(&entry, found) }) {
		return "", nil // it never synced
	}
	decided, err := p.decided(ctx)
	if err != nil {
		return "", err
	}

	return decided.FolderIDAt(dir), nil
}

// placeHere is the place of the folder at localPath, nil while OneDrive does
// not have the folder that holds it, or that is in another shared folder's: no
// shortcut goes there.
func (p *placement) placeHere(ctx context.Context, localPath string) (*syncshortcut.Place, error) {
	if p.isInAnother(localPath) {
		return nil, nil //nolint:nilnil // no place is an answer
	}
	place := &syncshortcut.Place{Name: path.Base(localPath)}
	if dir := path.Dir(localPath); dir != "." {
		above, err := p.syncedFolderAt(ctx, dir)
		if err != nil || above == "" {
			return nil, err
		}
		place.ParentItemID = above
	}

	return place, nil
}

// isInAnother reports whether localPath is in the folder of a shared folder.
func (p *placement) isInAnother(localPath string) bool {
	for j := range p.records {
		if syncdomain.IsAncestorPath(p.records[j].LocalPath, localPath) && p.folderHere(j) == syncshortcut.FolderThere {
			return true
		}
	}

	return false
}

// sharedFolderIn is where a shared folder's folder is in the folder at localPath, empty
// when none is.
func (p *placement) sharedFolderIn(localPath string) string {
	for j := range p.records {
		if syncdomain.IsAncestorPath(localPath, p.records[j].LocalPath) && p.folderHere(j) == syncshortcut.FolderThere {
			return p.records[j].LocalPath
		}
	}

	return ""
}

// folderPathFor is the path here of the shortcut's place, and whether the
// folder that holds it is there: it is not while the drive's own sync has yet
// to make it or to follow it.
func (p *placement) folderPathFor(ctx context.Context, place syncshortcut.Place) (string, bool, error) {
	localPath, synced, err := p.roots.onlinePath(ctx, place)
	if err != nil || !synced || place.ParentItemID == "" {
		return localPath, synced, err
	}
	above, err := p.syncedFolderAt(ctx, path.Dir(localPath))

	return localPath, above == place.ParentItemID, err
}

// otherFolderAt is another shared folder whose folder is at localPath, or -1.
func (p *placement) otherFolderAt(i int, localPath string) int {
	for j := range p.records {
		if j != i && p.records[j].LocalPath == localPath && p.records[j].LocalRootIdentity != nil &&
			p.folderHere(j) != syncshortcut.FolderGone {
			return j
		}
	}

	return -1
}

// otherShortcutAt is another shared folder whose shortcut is at place, or -1.
func (p *placement) otherShortcutAt(i int, place syncshortcut.Place) int {
	for j := range p.records {
		if j != i && !p.records[j].Removed() && p.records[j].Online.IsSameOnOneDrive(place) {
			return j
		}
	}

	return -1
}

// setFolderAside gives the i-th shared folder's folder a temporary name, unless it
// has one: only when what it waits for is leaving and somebody waits for the place
// it has. The name it is to have is the shortcut's.
func (p *placement) setFolderAside(ctx context.Context, i int) error {
	if p.records[i].SetAside() || p.preview != nil {
		return nil
	}
	from := p.records[i].LocalPath
	for attempt := range syncshortcut.ShortcutRootTemporaryNameAttempts {
		to := path.Join(path.Dir(from), p.records[i].TemporaryPlace(attempt).Name)
		_, err := p.syncTree.RenameNoReplace(p.shortcutRootOnDisk(from), filepath.FromSlash(to))
		if errors.Is(err, synctree.ErrTargetExists) {
			continue
		}
		if err != nil {
			p.logger.Debug("could not set a shared folder's folder aside",
				slog.String("old_path", from), slog.String("path", to), slog.Any("error", err))

			return nil
		}
		next := p.records[i]
		next.LocalPath = to

		return p.become(ctx, i, &next)
	}

	return nil
}

// folderPathIsWanted reports whether OneDrive has something else at the place the
// i-th shared folder's folder has here.
func (p *placement) folderPathIsWanted(ctx context.Context, i int) (bool, error) {
	at := p.records[i].LocalPath
	if known, err := p.knowsOnline(ctx, at); err != nil || known {
		return known, err
	}
	for j := range p.records {
		if j == i || p.records[j].Removed() {
			continue
		}
		online, _, err := p.roots.onlinePath(ctx, p.records[j].Online)
		if err != nil || namekey.OfPath(online) == namekey.OfPath(at) {
			return err == nil, err
		}
	}

	return false, nil
}

func (p *placement) makeFolder(ctx context.Context, i int, place syncshortcut.Place) error {
	target, ready, err := p.folderPathFor(ctx, place)
	if err != nil {
		return err
	}
	why, leaves := syncshortcut.WaitsForFolderHere, true
	if ready {
		if why, leaves, err = p.inTheWay(ctx, i, target); err != nil {
			return err
		}
	}
	held, err := p.modeHolds(ctx, i, syncshortcut.PlaceStepMakeFolder, why, leaves)
	if held || err != nil {
		return err
	}
	if why == "" {
		if why, err = p.waitsForSyncFolder(ctx); err != nil {
			return err
		}
	}
	if why != "" {
		return p.become(ctx, i, p.records[i].Waiting(why))
	}
	if p.preview != nil {
		return p.sayMade(ctx, i, target)
	}
	// Existing parents are addressed as spelled on disk; the folder itself,
	// new, gets the stored name, and adopts no entry it did not make
	// (R-2.12.10): another at the name fails it (synctree.ErrTargetExists).
	onDisk, err := p.syncTree.MkdirExact(p.shortcutRootOnDisk(target))
	if err != nil {
		p.logger.Debug("could not make a shared folder's local folder",
			slog.String("path", target), slog.Any("error", err))

		return p.become(ctx, i, p.records[i].Waiting(syncshortcut.WaitsForMakeFolder))
	}
	p.didMake(target)
	identity, err := p.syncTree.FolderIdentity(onDisk)
	if err != nil {
		return p.become(ctx, i, p.records[i].Waiting(syncshortcut.WaitsForMakeFolder))
	}

	return p.become(ctx, i, p.records[i].Placed(target, identity, place))
}

// sayMade is makeFolder in a dry run.
func (p *placement) sayMade(ctx context.Context, i int, target string) error {
	p.didMake(target)
	id := p.records[i].ID()
	p.preview.said[id], p.preview.toMake[id] = true, true
	next := p.records[i].Nowhere().GoingOn()
	next.LocalPath = target

	return p.become(ctx, i, next)
}

// waitsForSyncFolder is what a folder waits for that is to be made in the sync folder,
// empty when nothing. Nothing is made in one that shows nothing while its deletes wait
// for the user, by this client's own sync neither (syncdecide.Vanished): with something in
// it, the next look would take it for one that is there, and the deletes would go. The disk is
// asked too, for what went since the look.
func (p *placement) waitsForSyncFolder(ctx context.Context) (why string, err error) {
	var vanished bool
	if p.scan.planned {
		held, readErr := p.store.ListHeldDeletes(ctx)
		if readErr != nil {
			return "", fmt.Errorf("sync: read the held deletes before a shared folder's folder is made: %w", readErr)
		}
		vanished = slices.ContainsFunc(held, func(d syncdomain.HeldDelete) bool {
			return d.Side == syncdomain.DeleteSafetySideRemote && d.Reason == syncdomain.DeleteSafetyReasonSideVanished
		})
	} else {
		own, decideErr := p.decided(ctx)
		if decideErr != nil {
			return "", decideErr
		}
		vanished = own.vanishedHere
	}
	if !vanished {
		if vanished, err = p.roots.isEmptied(ctx, p.syncTree, p.scan.gone); err != nil {
			return "", err
		}
	}
	if !vanished {
		return "", nil
	}

	return syncshortcut.WaitsForSyncFolder, nil
}

// inTheWay says what keeps the i-th shared folder's folder from the path target,
// empty when nothing does, and whether that is on its way out.
func (p *placement) inTheWay(ctx context.Context, i int, target string) (why string, leaves bool, err error) {
	if j := p.otherFolderAt(i, target); j >= 0 {
		step, _, stepErr := p.nextStep(ctx, j, p.folderHere(j))

		return syncshortcut.WaitsForOtherSharedFolder,
			p.records[j].Removed() || step == syncshortcut.PlaceStepMoveFolder, stepErr
	}
	occupied, why := p.occupied(target)
	if !occupied && !p.scan.transfers {
		return "", false, nil
	}
	decided, err := p.decided(ctx)
	if err != nil {
		return "", false, err
	}
	keeps := decided.KeepsHere(target)
	if !occupied && keeps != syncdecide.Running {
		return "", false, nil
	}
	own, leaves := waitsForOwn(keeps)

	return cmp.Or(own, why), leaves, nil
}

// occupied reports whether anything is at the stored path localPath, or it
// cannot be told, and what to say then.
func (s *shortcutRoots) occupied(localPath string) (occupied bool, why string) {
	onDisk := s.shortcutRootOnDisk(localPath)
	if s.syncTree.ValidateNoSymlinkAncestors(onDisk) != nil {
		return true, syncshortcut.WaitsForUnreadablePath
	}
	state, err := s.syncTree.PathStateNoFollow(onDisk)
	if err != nil {
		return true, syncshortcut.WaitsForUnreadablePath
	}
	if !state.Exists {
		return false, ""
	}
	// On a volume that folds case the lstat finds a case variant of the
	// name, which is another entry (R-2.12.10).
	holds, err := s.syncTree.HoldsName(onDisk)
	if err != nil {
		return true, syncshortcut.WaitsForUnreadablePath
	}

	return holds, syncshortcut.WaitsForOccupant(localPath)
}

// errNotDecided says that only a decision about the drive's own items can tell whether
// what is in the way of a shared folder leaves, and that the placement has none.
var errNotDecided = errors.New("sync: nothing is decided about what is at a shared folder's place")

// decided is the decision about the drive's own items, as the store and the scan have
// them, to be asked and not carried out: the plan is made once the shared folders are
// placed. It alone says whether an own item gives up its name.
func (p *placement) decided(ctx context.Context) (*ownDecision, error) {
	if p.own != nil {
		return p.own, nil
	}
	if p.scan.decide == nil {
		return nil, errNotDecided
	}
	own, err := p.scan.decide(ctx)
	p.own = own

	return own, err
}

// waitsForOwn is what a shared folder waits for at a place that an own item has, empty
// when the item stays, and whether that goes by itself. Two own items that swap their
// names leave them only once no transfer runs, whichever file it brings.
func waitsForOwn(keeps syncdecide.Reason) (why string, leaves bool) {
	switch keeps { //nolint:exhaustive // the rest is that the item stays
	case "":
		return syncshortcut.WaitsForOwnItem, true
	case syncdecide.Running: // nothing gets a temporary name for that long
		return syncshortcut.WaitsForTransfer, false
	case syncdecide.HeldBack, syncdecide.Vanished:
		return syncshortcut.WaitsForHeldDelete, false
	case syncdecide.NotSeen, syncdecide.Missing, syncdecide.Unplaced:
		return syncshortcut.WaitsForUnseenItem, false
	}

	return "", false
}

func (p *placement) moveFolder(ctx context.Context, i int, place syncshortcut.Place) error {
	target, ready, err := p.folderPathFor(ctx, place)
	if err != nil {
		return err
	}
	from := p.records[i].LocalPath
	if target == from {
		return p.become(ctx, i, p.records[i].Placed(target, *p.records[i].LocalRootIdentity, place))
	}
	// The folder its shortcut is in now may be one that is to come to the very
	// path it has here.
	why, leaves := syncshortcut.WaitsForFolderHere, true
	if ready && !p.isItself(from, target) {
		if why, leaves, err = p.inTheWay(ctx, i, target); err != nil {
			return err
		}
	} else if ready {
		why = ""
	}
	held, err := p.modeHolds(ctx, i, syncshortcut.PlaceStepMoveFolder, why, leaves)
	if held || err != nil {
		return err
	}
	if why != "" {
		return p.waitToMoveFolder(ctx, i, why, leaves)
	}
	if p.preview != nil {
		p.didMove(p.records[i].NamedPath(), target)
		p.preview.said[p.records[i].ID()] = true

		return p.become(ctx, i, p.records[i].GoingOn())
	}
	if err := p.renameFolder(from, target, p.records[i].TemporaryName()); err != nil {
		p.logger.Debug("could not move a shared folder's local folder after its shortcut",
			slog.String("old_path", from), slog.String("path", target), slog.Any("error", err))

		return p.failed(ctx, i, syncshortcut.WaitsForMoveFolder)
	}
	p.logger.Debug("moved a shared folder's local folder after its shortcut",
		slog.String("old_path", from), slog.String("path", target))
	p.didMove(p.records[i].NamedPath(), target)

	return p.become(ctx, i, p.records[i].Placed(target, *p.records[i].LocalRootIdentity, place))
}

// waitToMoveFolder has the i-th shared folder's folder wait for why, out of the way of who
// waits for the place it has when what it waits for is leaving.
func (p *placement) waitToMoveFolder(ctx context.Context, i int, why string, leaves bool) error {
	wanted, err := p.folderPathIsWanted(ctx, i)
	if err != nil {
		return err
	}
	if wanted && leaves {
		if err := p.setFolderAside(ctx, i); err != nil {
			return err
		}
	}

	return p.held(ctx, i, why)
}

// isItself reports whether the folder at from answers to the name to: on a volume
// that folds case, or spellings, a folder answers to more than the name it has.
func (p *placement) isItself(from, to string) bool {
	same, err := p.syncTree.SameFile(p.shortcutRootOnDisk(from), p.shortcutRootOnDisk(to))

	return err == nil && same
}

// renameFolder uses temporaryName where only the spelling changes.
func (p *placement) renameFolder(from, to, temporaryName string) error {
	var err error
	if p.isItself(from, to) {
		err = p.syncTree.RenameWithTemporarySibling(p.shortcutRootOnDisk(from), filepath.FromSlash(to),
			temporaryName, syncshortcut.ShortcutRootTemporaryNameAttempts)
	} else {
		_, err = p.syncTree.RenameNoReplace(p.shortcutRootOnDisk(from), p.shortcutRootOnDisk(to))
	}
	if err != nil {
		return fmt.Errorf("sync: move a shared folder's folder: %w", err)
	}

	return nil
}

func (p *placement) moveShortcut(ctx context.Context, i int, here syncshortcut.Place) error {
	record := &p.records[i]
	if refusal := syncobserve.NameRefusal(here.Name, record.LocalPath, p.nameRules); refusal != "" {
		return p.held(ctx, i, syncshortcut.WaitsForName(record.LocalPath, refusal))
	}
	why, leaves, err := p.inTheWayOnline(ctx, i, here)
	if err != nil {
		return err
	}
	held, err := p.modeHolds(ctx, i, syncshortcut.PlaceStepMoveShortcut, why, leaves)
	if held || err != nil {
		return err
	}
	if why == "" {
		err := p.moveShortcutTo(ctx, record, here)
		if err == nil {
			next := *record
			next.Online = here

			return p.become(ctx, i, next.Placed(next.LocalPath, *next.LocalRootIdentity, here))
		}
		if !errors.Is(err, graph.ErrConflict) {
			return p.failed(ctx, i, syncshortcut.WaitsForMoveShortcut)
		}
		// OneDrive has just given the place to something nobody told of yet.
		why = syncshortcut.WaitsForNameOnOneDrive
	}
	if leaves {
		if err := p.setShortcutAside(ctx, i); err != nil {
			return err
		}

		return p.held(ctx, i, why)
	}
	// What stays on OneDrive comes to this place here: its side wins, and the
	// folder goes back.
	step, back := record.NextPlaceStep(syncshortcut.FolderNotMade, nil)
	if why == syncshortcut.WaitsForNameOnOneDrive && back != here && back.Name != "" && step.AllowedIn(p.mode) {
		return p.moveFolder(ctx, i, back)
	}

	return p.held(ctx, i, why)
}

// inTheWayOnline says what on OneDrive keeps the i-th shared folder's shortcut from
// place, empty when nothing known does, and whether that is on its way out. The
// shared folder's folder is at that place here, so an item of the drive's own that
// was synced is not here any more, and its place there goes with the next plan.
func (p *placement) inTheWayOnline(ctx context.Context, i int, place syncshortcut.Place) (why string, leaves bool, err error) {
	if j := p.otherShortcutAt(i, place); j >= 0 {
		folder := p.folderHere(j)
		step, _, stepErr := p.nextStep(ctx, j, folder)
		if stepErr != nil {
			return "", false, stepErr
		}
		switch step {
		case syncshortcut.PlaceStepMoveShortcut, syncshortcut.PlaceStepRemoveShortcut:
			return syncshortcut.WaitsForOtherSharedFolder, true, nil
		case syncshortcut.PlaceStepNone:
			// Its folder is where OneDrive has no folder yet: it is to follow.
			return syncshortcut.WaitsForOtherSharedFolder, folder == syncshortcut.FolderThere, nil
		case syncshortcut.PlaceStepAgree, syncshortcut.PlaceStepMakeFolder, syncshortcut.PlaceStepMoveFolder:
		}

		return syncshortcut.WaitsForNameOnOneDrive, false, nil
	}
	at, _, err := p.roots.onlinePath(ctx, place)
	if err != nil {
		return "", false, err
	}
	known, err := p.knowsOnline(ctx, at)
	if err != nil || !known && !p.scan.transfers {
		return "", false, err
	}
	decided, err := p.decided(ctx)
	if err != nil {
		return "", false, err
	}
	why, leaves = waitsForOwn(decided.KeepsOneDrive(place.ParentItemID, place.Name))
	if known {
		why = cmp.Or(why, syncshortcut.WaitsForNameOnOneDrive)
	}

	return why, leaves, nil
}

// setShortcutAside is setFolderAside for the shortcut. The name it is to have is
// that of its folder here, and it is only moved after both sides agreed on one.
func (p *placement) setShortcutAside(ctx context.Context, i int) error {
	if p.records[i].SetAside() {
		return nil
	}
	for attempt := range syncshortcut.ShortcutRootTemporaryNameAttempts {
		next := p.records[i]
		next.Online = p.records[i].TemporaryPlace(attempt)
		err := p.moveShortcutTo(ctx, &p.records[i], next.Online)
		if err == nil {
			return p.become(ctx, i, &next)
		}
		if !errors.Is(err, graph.ErrConflict) {
			return nil
		}
	}

	return nil
}

// errMoveNotMade is the move of a shortcut that OneDrive answers with an item that is
// not where it was asked to go.
var errMoveNotMade = errors.New("sync: OneDrive answered the move with an item at another place")

// errChangedPlace is a shortcut that is not where its record has it.
var errChangedPlace = errors.New("sync: the shortcut was renamed or moved on OneDrive")

// errLeadsElsewhere is a shortcut that leads to another shared folder than its record says.
var errLeadsElsewhere = errors.New("sync: the shortcut leads to another shared folder now")

// moveShortcutTo puts record's shortcut at place on OneDrive. No time is kept:
// a shortcut's own modification time is never compared or synced.
func (p *placement) moveShortcutTo(
	ctx context.Context, record *syncshortcut.ShortcutRootRecord, place syncshortcut.Place,
) error {
	if p.items == nil {
		return errors.New("sync: moving a shortcut requires the parent drive's item client")
	}
	if p.preview != nil {
		return nil
	}
	parent := "" // for the folder it is in
	if place.ParentItemID != record.Online.ParentItemID {
		parent = cmp.Or(place.ParentItemID, syncexec.GraphRootID)
	}
	moved, err := p.items.MoveItem(ctx, p.driveID, record.BindingItemID, parent, place.Name, time.Time{})
	if err == nil {
		err = p.checkMoved(ctx, moved, record.BindingItemID, place)
	}
	p.logger.Debug("moved a shared-folder shortcut on OneDrive after its local folder",
		slog.String("binding_id", record.BindingItemID), slog.String("path", record.LocalPath),
		slog.String("name", place.Name), slog.Any("error", err))
	if err != nil {
		return fmt.Errorf("sync: move shortcut: %w", err)
	}

	return nil
}

// checkMoved is errMoveNotMade unless moved, which OneDrive answered the move of the
// shortcut bindingID to place with, is that shortcut at that place.
func (p *placement) checkMoved(ctx context.Context, moved *graph.Item, bindingID string, place syncshortcut.Place) error {
	if moved == nil || moved.ID != bindingID || moved.ParentID == "" || namekey.Stored(moved.Name) != namekey.Stored(place.Name) {
		return errMoveNotMade
	}
	at, err := p.placeOf(ctx, moved, place)
	if err != nil {
		return err
	}
	if at.ParentItemID != place.ParentItemID {
		return errMoveNotMade
	}

	return nil
}

// removeShortcut removes the shortcut of a shared folder whose folder the user
// deleted, once the delete-safety hold let it.
func (p *placement) removeShortcut(ctx context.Context, i int) error {
	if held, err := p.modeHolds(ctx, i, syncshortcut.PlaceStepRemoveShortcut, "", false); held || err != nil {
		return err
	}
	record := &p.records[i]
	allowed, judged := p.scan.deletes[record.BindingItemID]
	switch {
	case !judged:
		return p.become(ctx, i, record.Waiting(syncshortcut.WaitsForDeletes))
	case !allowed:
		return p.become(ctx, i, record.Waiting(syncshortcut.WaitsForConfirmation).AsAsked())
	case p.items == nil:
		return errors.New("sync: removing a shortcut requires the parent drive's item client")
	}
	if record.BindingItemID == record.RemoteItemID {
		// What bears the shared folder's own ID is that folder, whatever OneDrive called it.
		return p.failed(ctx, i, syncshortcut.WaitsForRemoveShortcut)
	}
	if err := p.deleteShortcut(ctx, record); err != nil {
		p.logger.Debug("could not remove a shared-folder shortcut after its local folder",
			slog.String("binding_id", record.BindingItemID), slog.Any("error", err))

		return p.failed(ctx, i, syncshortcut.WaitsForRemoveShortcut)
	}
	p.did = append(p.did, Activity{Kind: ActivityRemoteDelete, Path: record.LocalPath, Folder: true, Success: true})

	return p.become(ctx, i, record.Gone())
}

// deleteShortcut deletes record's shortcut on OneDrive. It is read first: one that leads to
// another shared folder by now is that one's, which nobody deleted, one that has another
// place outlives the delete (NextPlaceStep), and one that changes after that has another
// eTag. The next look decides about each.
func (p *placement) deleteShortcut(ctx context.Context, record *syncshortcut.ShortcutRootRecord) error {
	known := shortcutAsKnown(record)
	live, err := p.lookUpShortcut(ctx, &known, map[string]folderListing{})
	if err != nil || live == nil {
		return err
	}
	if live.at != record.Online {
		return errChangedPlace
	}
	drive, folder := cmp.Or(live.item.RemoteDriveID, known.RemoteDriveID), cmp.Or(live.item.RemoteItemID, known.RemoteItemID)
	if !record.LeadsTo(driveid.New(drive), folder) {
		return errLeadsElsewhere
	}
	if p.preview != nil {
		return nil
	}
	err = p.items.DeleteItemIfMatch(ctx, p.driveID, record.BindingItemID, live.item.ETag)
	if err != nil && !errors.Is(err, graph.ErrNotFound) {
		return fmt.Errorf("sync: delete shortcut: %w", err)
	}
	p.logger.Debug("removed a shared-folder shortcut on OneDrive after its local folder",
		slog.String("binding_id", record.BindingItemID), slog.String("name", record.Online.Name))

	return nil
}

// release removes a removed shared folder's folder here once its last changes
// have synced. What cannot be removed is durable state: `status` shows it, and
// every pass tries again. It is never returned as an error, which would fail
// every one-shot run and end the watch over a condition only the user can
// clear, and it is reported once.
func (p *placement) release(ctx context.Context, i int) error {
	record := &p.records[i]
	localPath, wasSaid := record.LocalPath, record.StateDetail == syncshortcut.WaitsForRemoveFolder
	p.tried[i] = true
	result := p.removeEmptiedFolder(localPath)
	if known := record.NamedPath(); result.Removed && known != "" {
		p.did = append(p.did, Activity{Kind: ActivityLocalDelete, Path: known, Folder: true, Success: true})
	}
	if result.Removed && p.preview != nil {
		p.preview.said[record.ID()] = true

		return nil
	}
	if result.NotEmpty {
		// The child released its tree before acknowledging, so something
		// arrived since; the child, which owns that content, runs again.
		p.logger.Debug("removed shared folder's local folder is not empty; its final sync runs again",
			slog.String("path", localPath))
	}
	if err := p.become(ctx, i, record.Released(result, p.mode, p.sharedFolderIn(localPath))); err != nil {
		return err
	}
	if result.Err != nil && !wasSaid {
		p.logger.Warn("Could not remove the local copy of removed shared folder "+localPath+
			"; move or delete what is in the way and the next sync finishes the cleanup",
			slog.Any("error", result.Err))
	}

	return nil
}

// knowsOnline reports whether OneDrive has an item of the drive's own at the path at,
// as far as the store knows.
func (p *placement) knowsOnline(ctx context.Context, at string) (bool, error) {
	_, known, err := p.store.GetRemoteStateByPath(ctx, at)
	if err != nil {
		return false, fmt.Errorf("sync: read what is at a shared folder's place on OneDrive: %w", err)
	}

	return known, nil
}
