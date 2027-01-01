package sync

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	slashpath "path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// This file is the release of a removed shared folder's local copy: the last
// step of the child engine's final drain (RunOptions.ReleaseLocalTree,
// R-2.4.8). The release obeys the rule of a folder deleted on OneDrive and
// nothing else: a synced file leaves only through the executor's local delete,
// which verifies its content against the synced state through the descriptor it
// removes; a synced folder leaves only once empty,
// with bundled junk disposable under the configured rule. What the rule does
// not or cannot remove stays, is counted and named in the report, and is
// recorded as a removed_folder_kept issue that `status` shows. The release
// deletes nothing on OneDrive and is not a user's delete, so the
// delete-safety hold neither judges nor counts it. The drain before it
// creates nothing new locally (newToTree), so an entry a release
// removed is never downloaded back by a later drain. The parent engine then
// removes the shared folder's folder itself, only as an empty directory
// (removeEmptiedFolder).

// releaseBatchSize is how many synced rows the release forgets before it
// checkpoints the store and removes their entries.
const releaseBatchSize = 256

// releaseLocalTree releases the tree this final drain synced, when its
// report lets it (releaseMayRun), and adds to the report what it removed and
// what it kept. The store records first that the tree is being let go of, also
// when all of it is kept: what the user then clears away here is not deleted on
// OneDrive. While the shared folder can be read, a survey comes first:
// when it finds anything the rule would not remove, or a synced folder (the
// sync folder itself included) that cannot be written to, nothing is
// removed. Otherwise entries leave deepest
// first until the local delete refuses one, which ends the release there;
// what left before it stays gone, since the next drain creates nothing new
// locally (newToTree). A shared folder that can no longer be
// read gives up what matches the synced state, and what stays is named as not
// uploaded. tell is told of each entry that left (engineFlow.tell).
func (e *Engine) releaseLocalTree(ctx context.Context, report *Report, tell func(Activity)) error {
	if report == nil || report.DryRun {
		return nil
	}
	issues, err := e.store.ListObservationIssues(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading issues before releasing the local tree: %w", err)
	}
	unreachable := sharedFolderUnreadable(issues)
	holds := report.LocalTreeHolds()
	if !releaseMayRun(holds, unreachable) {
		e.logger.Debug("not releasing the local copy of a removed shared folder yet",
			slog.Any("reasons", holds.Reasons()), slog.Bool("shared_folder_unreadable", unreachable))
		return nil
	}

	if err = e.store.StartRelease(ctx); err != nil {
		return fmt.Errorf("sync: recording the release of the local tree: %w", err)
	}
	if !unreachable {
		survey, surveyErr := e.surveyReleaseTree(ctx, e.store)
		if surveyErr != nil {
			return surveyErr
		}
		if survey.holdsAnything() {
			return e.recordReleaseKept(ctx, report, survey, issues, false)
		}
	}

	aside, err := e.putNamesBack(ctx)
	if err != nil {
		return err
	}
	released, refused, err := e.releaseSyncedRows(ctx, aside, !unreachable, tell)
	if err != nil {
		return err
	}
	e.logger.Debug("released the local copy of a removed shared folder",
		slog.Int("released", released), slog.Bool("shared_folder_unreadable", unreachable))

	survey, err := e.surveyReleaseTree(ctx, e.store)
	if err != nil {
		return err
	}
	// An entry the delete refused for a reason the survey cannot see (content
	// that changed where no stat fact shows it, an immutable file) holds the tree too. A folder the delete refused only
	// because it still holds a kept entry is accounted for by that entry, so
	// it is neither filed nor warned about.
	e.reportReleaseRefusals(survey.addRefused(refused))
	if !survey.holdsAnything() {
		if survey, err = e.emptyReleasedRoot(); err != nil {
			return err
		}
	}

	return e.recordReleaseKept(ctx, report, survey, issues, unreachable)
}

// previewRelease tells, in the dry run rt of a final drain that planned runtime, what the
// release after it would delete here, or adds to the report why it is not said: a survey
// tells it only of a tree that needs nothing uploaded first.
func (e *Engine) previewRelease(ctx context.Context, rt *engineFlow, runtime *runtimePlan) error {
	store := rt.deps.store
	conditions, err := store.ReadDriveConditions(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the issues that a release would find: %w", err)
	}
	issues, err := store.ListObservationIssues(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading issues before previewing the release of the local tree: %w", err)
	}
	unreachable := sharedFolderUnreadable(issues)
	leave := func(why string) {
		runtime.Report.NotPreviewed = append(runtime.Report.NotPreviewed, NotPreviewed{Why: "The shared folder was removed; " + why})
	}
	if !unreachable && runtime.Plan.Count() > 0 {
		leave("its local copy is deleted once its last changes have synced.")
		return nil
	}

	after := *runtime.Report // as the sync's would be
	after.DryRun = false
	after.UnsyncedIssues, after.InterruptedRemovals = conditions.UnsyncedIssueCount(), conditions.InterruptedRemovalCount()
	mayRun := releaseMayRun(after.LocalTreeHolds(), unreachable)
	if mayRun {
		survey, surveyErr := e.surveyReleaseTree(ctx, store)
		if surveyErr != nil {
			return surveyErr
		}
		if unreachable {
			after.UnsyncedIssues = 0
		}
		after.keep(&survey, unreachable)
		if unreachable || !survey.holdsAnything() {
			if err := e.tellRelease(ctx, rt, survey.names()); err != nil {
				return err
			}
		}
	}
	if holds := after.LocalTreeHolds(); holds.Any() {
		leave("its local copy stays: " + strings.Join(holds.Reasons(), "; ") + ".")
	}

	return nil
}

// tellRelease tells of each synced entry that a release would delete here: all but what
// kept accounts for.
func (e *Engine) tellRelease(ctx context.Context, rt *engineFlow, kept releaseSurveyNames) error {
	rows, err := rt.deps.store.Synced(ctx)
	if err != nil {
		return fmt.Errorf("sync: reading the synced state before previewing the release of the local tree: %w", err)
	}
	sortDeepestFirst(rows)
	for i := range rows {
		if kept.accountsFor(rows[i].Path) || !e.releaseEntryRemains(rows[i].Path) {
			continue
		}
		activity := newActivity(releaseStep(&rows[i], nil))
		activity.Planned = true
		rt.tell(activity)
	}

	return nil
}

// putNamesBack gives what has a temporary name here the one the user knows, or a conflict
// name where that is taken. Only sync knows whose such a name is, and it forgets that as
// it lets the tree go: what stays would have a name that says nothing, and be uploaded
// under it once the folder is shared again. While the shared folder can be read, the
// drain has done that. It returns what has a temporary name all the same, which could not
// be renamed: that is kept with its record, and the next drain tries again.
func (e *Engine) putNamesBack(ctx context.Context) ([]syncstore.SetAside, error) {
	aside, err := e.store.SetAsideHere(ctx)
	if err != nil {
		return nil, fmt.Errorf("sync: reading what has a temporary name before releasing the local tree: %w", err)
	}
	// What is in a folder comes before the folder, whose name is in its path.
	slices.SortFunc(aside, func(a, b syncstore.SetAside) int {
		return cmp.Or(cmp.Compare(strings.Count(b.Path, "/"), strings.Count(a.Path, "/")), cmp.Compare(a.Path, b.Path))
	})
	pool := syncexec.NewWorkerPool(syncexec.WorkerPoolInputs{
		Config: e.execCfg, Logger: e.logger, Records: &stepRecords{SyncStore: e.store, roots: e.protectedRoots, tree: e.syncTree},
	})
	for i := range aside {
		if err = ctx.Err(); err != nil {
			return nil, fmt.Errorf("sync: giving entries their names back: %w", err)
		}
		if err = e.putNameBack(ctx, pool, &aside[i]); err != nil {
			e.logger.Warn("Could not give "+aside[i].Path+" its name "+aside[i].Name+" back",
				slog.String("path", aside[i].Path), slog.String("name", aside[i].Name), slog.Any("error", err))
		}
	}
	if aside, err = e.store.SetAsideHere(ctx); err != nil {
		return nil, fmt.Errorf("sync: reading what still has a temporary name before releasing the local tree: %w", err)
	}

	return aside, nil
}

func (e *Engine) putNameBack(ctx context.Context, pool *syncexec.WorkerPool, aside *syncstore.SetAside) error {
	name, now := aside.Name, e.nowFunc()
	stem, ext := name, ""
	if aside.Type == syncdomain.ItemTypeFile {
		stem, ext = syncdomain.ConflictStemExt(name)
	}
	for n := 1; ; n++ {
		path := slashpath.Join(slashpath.Dir(aside.Path), name)
		_, err := e.syncTree.Lstat(e.syncTree.Spelling(path))
		if errors.Is(err, os.ErrNotExist) {
			return pool.RunStep(ctx, &syncexec.StepWork{
				Step: syncdecide.Step{
					Kind: syncdecide.Move, Side: syncdecide.Here, Item: aside.Key, Type: aside.Type, Before: aside.Held,
					To: syncdecide.Place{Parent: aside.Held.Place.Parent, Name: name}, Version: aside.Held.Version,
				},
				Path: path, OldPath: aside.Path,
			})
		}
		if err != nil {
			return fmt.Errorf("looking whether %s is free: %w", path, err)
		}
		name = syncdomain.ConflictName(stem, ext, now, n)
	}
}

// forgetSharedFolderReadFailure ends the report of a removed shared folder
// that can no longer be read, once its release ran: the shortcut that report
// would have the user remove is gone, and what could not leave is named by
// the entries the release kept, each with its own issue. The read failure
// leaves the store as a root read that succeeds clears it
// (newRemoteObservationFindingsBatch), and the issues the run left are read
// again without it, so it is not work the run left. The next run observes the
// root again before it plans anything.
func (e *Engine) forgetSharedFolderReadFailure(ctx context.Context, report *Report) error {
	batch := newRemoteObservationFindingsBatch()
	if err := e.store.ReconcileObservationFindings(ctx, &batch); err != nil {
		return fmt.Errorf("sync: clearing the read failure of a released shared folder: %w", err)
	}

	return e.readIssuesTheRunLeft(ctx, report)
}

// releaseMayRun reports whether the release runs after a final drain whose
// report holds the tree as holds says. It runs when nothing holds the tree.
// When the shared folder can no longer be read, no drain can sync what is
// left, so the release also runs over that work (the folder's own read
// failure among it), but still not over a dry run, a held delete of a local
// file or a file an interrupted removal set aside.
func releaseMayRun(holds *LocalTreeHolds, sharedFolderUnreachable bool) bool {
	if !holds.Any() {
		return true
	}

	return sharedFolderUnreachable && !holds.NoReport && !holds.DryRun &&
		holds.HeldLocalDeletes == 0 && holds.SetAsideFiles == 0
}

// sharedFolderUnreadable reports whether the store holds the read failure of
// the whole tree: OneDrive answered "not found" or "forbidden" for the folder
// this engine syncs (IssueTypeIsRootReadFailure), recorded at the root read
// scope, so nothing in it can be uploaded or read.
func sharedFolderUnreadable(issues []syncdomain.ObservationIssueRow) bool {
	root := syncdomain.SKPermRemoteRead("")
	for i := range issues {
		if syncdomain.IssueTypeIsRootReadFailure(issues[i].IssueType) && issues[i].ScopeKey == root {
			return true
		}
	}

	return false
}

// releaseSurvey is what stands in the tree that the local delete rule would
// not or could not remove, by store path, the top-most entry of each:
// notOnOneDrive is content sync does not sync (a symbolic link, a special
// file, an entry the content filter hides or a name sync reserves), unsynced
// is a new or changed file or folder the drain did not see, notWritable is a
// synced folder, or the sync folder itself (""), that cannot be written to,
// so nothing in it can leave, and notRemoved is a synced entry the local
// delete refused for a reason no drain cures by itself (the file is
// immutable), or one that kept a temporary name (putNamesBack).
type releaseSurvey struct {
	notOnOneDrive []string
	unsynced      []string
	notWritable   []string
	notRemoved    []string
}

func (s *releaseSurvey) holdsAnything() bool {
	return len(s.notOnOneDrive)+len(s.unsynced)+len(s.notWritable)+len(s.notRemoved) > 0
}

// addRefused files the synced entries the release's delete refused that the
// survey does not account for: a file whose content the refusal proved
// changed is work for the next drain (unsynced), which uploads it; any other
// refusal (an immutable file, a folder that would
// not go for a reason the survey cannot see) is an entry the release could
// not remove (notRemoved). It returns the refusals it filed as notRemoved.
func (s *releaseSurvey) addRefused(refused []releaseRefusal) []releaseRefusal {
	var notRemoved []releaseRefusal
	names := s.names()
	for i := range refused {
		refusal := &refused[i]
		if names.accountsFor(refusal.path) {
			continue
		}
		if refusal.contentChanged {
			s.unsynced = append(s.unsynced, refusal.path)
		} else {
			s.notRemoved = append(s.notRemoved, refusal.path)
			notRemoved = append(notRemoved, *refusal)
		}
		names.add(refusal.path)
	}
	slices.Sort(s.unsynced)
	slices.Sort(s.notRemoved)

	return notRemoved
}

// releaseSurveyNames tells, for many paths at a time, whether a survey
// accounts for a path: named holds every path the survey lists and every
// folder above one, unwritable every folder it lists as not writable.
type releaseSurveyNames struct {
	named      map[string]bool
	unwritable map[string]bool
}

// names builds the survey's lookup once.
func (s *releaseSurvey) names() releaseSurveyNames {
	names := releaseSurveyNames{named: map[string]bool{}, unwritable: map[string]bool{}}
	for _, kind := range [][]string{s.notOnOneDrive, s.unsynced, s.notWritable, s.notRemoved} {
		for _, listed := range kind {
			names.add(listed)
		}
	}
	for _, folder := range s.notWritable {
		names.unwritable[folder] = true
	}

	return names
}

// add names storedPath and every folder above it.
func (n releaseSurveyNames) add(storedPath string) {
	for p := storedPath; p != "" && p != "." && !n.named[p]; p = slashpath.Dir(p) {
		n.named[p] = true
	}
}

// accountsFor reports whether the survey names storedPath or an entry below
// it, or names a folder above it that cannot be written to.
func (n releaseSurveyNames) accountsFor(storedPath string) bool {
	if n.named[storedPath] || n.unwritable[""] {
		return true
	}
	for dir := slashpath.Dir(storedPath); dir != "." && dir != ""; dir = slashpath.Dir(dir) {
		if n.unwritable[dir] {
			return true
		}
	}

	return false
}

// addUnmatched files an entry the synced state does not hold as it is: a visible
// one is work for the next drain, a hidden one is content sync does not sync.
func (s *releaseSurvey) addUnmatched(filter syncdomain.ContentFilter, storedPath string, itemType syncdomain.ItemType) {
	if filter.Visible(storedPath, itemType) {
		s.unsynced = append(s.unsynced, storedPath)
		return
	}
	s.notOnOneDrive = append(s.notOnOneDrive, storedPath)
}

// surveyReleaseTree walks the tree without following links and files every
// entry the local delete rule would not remove, and every folder it walks,
// the sync folder and each synced folder, that cannot be written to. A synced
// file counts as removable while its stat facts match the synced state
// (releaseFileLooksUnchanged); its content is verified by the delete itself. store has the
// synced state: the engine's own, or a preview's copy.
func (e *Engine) surveyReleaseTree(ctx context.Context, store *syncstore.SyncStore) (releaseSurvey, error) {
	walk := releaseSurveyWalk{
		engine: e,
		store:  store,
		exec:   syncexec.NewExecution(e.execCfg),
		filter: syncdomain.NewContentFilter(e.contentFilter),
		aside:  map[string]bool{},
	}
	aside, err := store.SetAsideHere(ctx)
	if err != nil {
		return releaseSurvey{}, fmt.Errorf("sync: reading what has a temporary name before releasing the local tree: %w", err)
	}
	for i := range aside {
		walk.aside[aside[i].Path] = true
	}
	if err := walk.dir(ctx, "", ""); err != nil {
		return releaseSurvey{}, err
	}

	return walk.survey, nil
}

type releaseSurveyWalk struct {
	engine *Engine
	store  *syncstore.SyncStore
	exec   *syncexec.Executor
	filter syncdomain.ContentFilter
	survey releaseSurvey
	aside  map[string]bool // where what has a temporary name stands
}

// dir files the entries of the folder stored at stored, spelled onDisk. A
// folder that cannot be written to is filed itself, and nothing below it:
// none of its entries could leave, so the folder stays whatever they are.
func (w *releaseSurveyWalk) dir(ctx context.Context, stored, onDisk string) error {
	entries, err := w.engine.syncTree.ReadDir(onDisk)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("sync: reading %s before releasing the local tree: %w", displayReleasePath(stored), err)
	}
	if !w.writable(onDisk) {
		w.survey.notWritable = append(w.survey.notWritable, stored)
		return nil
	}
	inFolder, err := w.store.SyncedIn(ctx, stored)
	if err != nil {
		return fmt.Errorf("sync: reading what is synced in %s before releasing the local tree: %w", displayReleasePath(stored), err)
	}
	synced := make(map[string]*syncdomain.SyncedEntry, len(inFolder))
	for i := range inFolder {
		synced[inFolder[i].Path] = &inFolder[i]
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int { return cmp.Compare(a.Name(), b.Name()) })
	for _, entry := range entries {
		storedPath := slashpath.Join(stored, namekey.Stored(entry.Name()))
		if err := w.entry(ctx, storedPath, filepath.Join(onDisk, entry.Name()), synced[storedPath]); err != nil {
			return err
		}
	}

	return nil
}

// entry files the entry at diskPath, whose stored path has the synced item row, nil when
// it has none.
func (w *releaseSurveyWalk) entry(ctx context.Context, storedPath, diskPath string, row *syncdomain.SyncedEntry) error {
	info, err := w.engine.syncTree.Lstat(diskPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("sync: reading %s before releasing the local tree: %w", storedPath, err)
	}
	switch {
	case w.aside[storedPath]:
		w.survey.notRemoved = append(w.survey.notRemoved, storedPath)
	case info.Mode()&os.ModeSymlink != 0:
		// Never removed, followed or not: the release would remove only the
		// link, and a link to a folder holds rows it could not verify.
		w.survey.notOnOneDrive = append(w.survey.notOnOneDrive, storedPath)
	case info.IsDir():
		if row != nil && row.ItemType == syncdomain.ItemTypeFolder {
			return w.dir(ctx, storedPath, diskPath)
		}
		if w.exec.IsDisposable(diskPath, true) && w.exec.FindNonDisposable(diskPath) == "" {
			return nil
		}
		w.survey.addUnmatched(w.filter, storedPath, syncdomain.ItemTypeFolder)
	case info.Mode().IsRegular():
		if row != nil && row.ItemType == syncdomain.ItemTypeFile {
			if !releaseFileLooksUnchanged(row, info) {
				w.survey.unsynced = append(w.survey.unsynced, storedPath)
			}
			return nil
		}
		if w.exec.IsDisposable(diskPath, false) {
			return nil
		}
		w.survey.addUnmatched(w.filter, storedPath, syncdomain.ItemTypeFile)
	default:
		w.survey.notOnOneDrive = append(w.survey.notOnOneDrive, storedPath)
	}

	return nil
}

// writable reports whether the release may remove entries from the folder
// spelled onDisk: the process may write to it and it is not on a read-only
// filesystem. A folder whose path cannot be resolved counts as not writable.
func (w *releaseSurveyWalk) writable(onDisk string) bool {
	abs, err := w.engine.syncTree.Abs(onDisk)
	if err != nil {
		return false
	}

	return isDirWritable(abs) && !isOnReadOnlyFilesystem(abs)
}

// releaseFileLooksUnchanged is the survey's stat test of a synced file. It
// compares the facts CanReuseSyncedHash compares, size, modification time,
// change time and file identity, so an edit that put the modification time
// back, or another file renamed over this one, is found before anything is
// removed. A modification or change time the row lacks reads as changed: the
// next drain's scan records it (metadata drift). A size the row does not know
// is not compared: drift reads it as zero, so an empty file would never get
// one and the tree would stay held for good. Nor is an identity either side
// lacks: it proves nothing about the content, a filesystem that gives none
// would hold the tree for good, and a full scan backfills a row's missing
// identity anyway. The local delete still verifies the content. Nor is the
// racily-clean window applied: it guards trusting a stored hash, and the
// survey trusts none.
func releaseFileLooksUnchanged(row *syncdomain.SyncedEntry, info os.FileInfo) bool {
	if row.LocalSizeKnown && info.Size() != row.LocalSize {
		return false
	}
	if info.ModTime().UnixNano() != row.LocalMtime {
		return false
	}
	if ctime, hasCtime := synctree.ChangeTimeFromFileInfo(info); hasCtime && ctime != row.LocalCtime {
		return false
	}
	identity, hasIdentity := synctree.IdentityFromFileInfo(info)
	baseIdentity, baseHasIdentity := row.FileIdentity()

	return !hasIdentity || !baseHasIdentity || synctree.SameIdentity(identity, baseIdentity)
}

func displayReleasePath(stored string) string {
	if stored == "" {
		return "the sync folder"
	}

	return stored
}

// releaseSyncedRows takes the synced entries out of the tree, deepest
// first, by the local delete rule, and returns how many left and which
// synced entries the delete refused and kept. Each batch of rows leaves the
// synced state first, in the commit any local delete makes, and the store is
// checkpointed before an entry is touched: a crash or a lost write-ahead log
// can then leave an entry without its row, which the next run adopts or keeps
// as a conflict copy, but never a row without its entry. Such a row plans no
// delete in the shared folder (StartRelease), but a file the user puts at its
// name would read as an edit of the shared one and replace it. An entry the delete
// refused gets its row back, without its change time when the delete proved
// its content changed (LocalContentChangedError), so the next scan reads it.
// With stopAtFirstRefusal (the shared folder can be read), the first refusal
// ends the release: the rest of its batch gets its rows back, in the same
// restore as the refused row, and no later batch starts. What left before it
// stays gone: the next drain creates nothing new locally.
func (e *Engine) releaseSyncedRows(
	ctx context.Context,
	aside []syncstore.SetAside,
	stopAtFirstRefusal bool,
	tell func(Activity),
) (int, []releaseRefusal, error) {
	rows, err := e.store.Synced(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("sync: reading the synced state before releasing the local tree: %w", err)
	}
	rows = withoutSetAside(rows, aside)
	sortDeepestFirst(rows)
	if len(rows) == 0 {
		return 0, nil, nil
	}
	localRows, err := e.store.ListLocalState(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("sync: reading local_state before releasing the local tree: %w", err)
	}
	localByPath := make(map[string]*syncdecide.Facts, len(localRows))
	for i := range localRows {
		localByPath[localRows[i].Path] = releaseLocalState(&localRows[i])
	}

	run := releaseRun{
		engine:             e,
		exec:               syncexec.NewExecution(e.execCfg),
		localByPath:        localByPath,
		stopAtFirstRefusal: stopAtFirstRefusal,
		tell:               tell,
		items:              make(map[string]syncdecide.Item),
	}
	for start := 0; start < len(rows) && !run.stopped; start += releaseBatchSize {
		if err := run.batch(ctx, rows[start:min(start+releaseBatchSize, len(rows))]); err != nil {
			return run.released, run.refused, err
		}
	}

	return run.released, run.refused, nil
}

// withoutSetAside is rows, each after the folder it is in, but for what has a temporary name
// here and what is in it: at the path of such a row nothing of it can be found.
func withoutSetAside(rows []syncdomain.SyncedEntry, aside []syncstore.SetAside) []syncdomain.SyncedEntry {
	ids, below := map[string]bool{}, map[string]bool{}
	for i := range aside {
		ids[aside[i].ID] = true
	}

	return slices.DeleteFunc(rows, func(row syncdomain.SyncedEntry) bool {
		if !ids[row.ItemID] && !below[slashpath.Dir(row.Path)] {
			return false
		}
		below[row.Path] = true

		return true
	})
}

// releaseRun is one release's removal phase: what it removed, which synced
// entries it kept and why, and whether a refusal ended it.
type releaseRun struct {
	engine             *Engine
	exec               *syncexec.Executor
	localByPath        map[string]*syncdecide.Facts
	stopAtFirstRefusal bool
	tell               func(Activity)
	items              map[string]syncdecide.Item // what forget took, by OneDrive's ID
	released           int
	refused            []releaseRefusal
	stopped            bool
}

// errReleaseKeptWithoutCause stands in for the cause of an entry the local
// delete kept without an error and the survey does not account for.
var errReleaseKeptWithoutCause = errors.New("the local delete kept it and gave no reason")

// releaseRefusal is a synced entry the release's local delete kept: its path,
// the delete's error (nil for a folder kept for the ignored content in it),
// and whether that error proves the content changed
// (LocalContentChangedError), which the next drain uploads.
type releaseRefusal struct {
	path           string
	err            error
	contentChanged bool
}

// sortDeepestFirst puts what is in a folder before the folder.
func sortDeepestFirst(rows []syncdomain.SyncedEntry) {
	slices.SortFunc(rows, func(a, b syncdomain.SyncedEntry) int {
		if depth := cmp.Compare(strings.Count(b.Path, "/"), strings.Count(a.Path, "/")); depth != 0 {
			return depth
		}
		return cmp.Compare(a.Path, b.Path)
	})
}

// batch forgets a batch of rows, checkpoints the store, then removes their
// entries (releaseSyncedRows).
func (r *releaseRun) batch(ctx context.Context, batch []syncdomain.SyncedEntry) error {
	e := r.engine
	forgotten := make([]*syncdomain.SyncedEntry, 0, len(batch))
	for i := range batch {
		row := &batch[i]
		if releaseRowCrossesSymlink(r.exec, row) {
			// The survey keeps the link and names it; its rows stay.
			continue
		}
		if err := r.forget(ctx, row); err != nil {
			return r.restoreForgottenRows(ctx, forgotten, fmt.Errorf("sync: forgetting %s before its release: %w", row.Path, err))
		}
		forgotten = append(forgotten, row)
	}
	if err := e.store.Checkpoint(ctx); err != nil {
		return r.restoreForgottenRows(ctx, forgotten, fmt.Errorf("sync: releasing the local tree: %w", err))
	}

	for i, row := range forgotten {
		if err := ctx.Err(); err != nil {
			return r.restoreForgottenRows(ctx, forgotten[i:], fmt.Errorf("sync: releasing the local tree: %w", err))
		}
		work := releaseStep(row, r.localByPath[row.Path])
		outcome := r.exec.ExecuteLocalDelete(ctx, work)
		if outcome.Err == nil && !work.Kept {
			r.released++
			gone := newActivity(work)
			gone.Success = true
			r.tell(gone)
			e.logger.Debug("released a synced entry", slog.String("path", row.Path))
			continue
		}
		if !e.releaseEntryRemains(row.Path) {
			// Already gone: nothing to remove, and the row stays forgotten.
			continue
		}
		// Refused (the content changed, the file is immutable, the
		// folder is not empty) or kept as a folder of ignored content: the
		// entry stays, and so does its row.
		e.logger.Debug("release kept a synced entry", slog.String("path", row.Path), slog.Any("error", outcome.Err))
		var changed *syncexec.LocalContentChangedError
		refusal := releaseRefusal{path: row.Path, err: outcome.Err, contentChanged: errors.As(outcome.Err, &changed)}
		r.refused = append(r.refused, refusal)
		restore := []*syncdomain.SyncedEntry{releaseRowToRestore(row, refusal.contentChanged)}
		if r.stopAtFirstRefusal {
			// The rest of the batch comes back in the same restore, so one
			// row that fails to come back does not keep the others out.
			r.stopped = true
			restore = append(restore, forgotten[i+1:]...)
		}
		if err := r.restoreForgottenRows(ctx, restore, nil); err != nil {
			return err
		}
		if r.stopped {
			return nil
		}
	}

	return nil
}

// forget takes the record of a synced entry out of the store.
func (r *releaseRun) forget(ctx context.Context, row *syncdomain.SyncedEntry) error {
	item, err := r.engine.store.TakeItem(ctx, row.ItemID)
	if err == nil {
		r.items[row.ItemID] = item
	}

	return err
}

// restore puts the record of a synced entry back.
func (r *releaseRun) restore(ctx context.Context, row *syncdomain.SyncedEntry) error {
	item := r.items[row.ItemID]
	item.Sides[syncdecide.Here].Facts.ChangeTime = row.LocalCtime

	return r.engine.store.PutItem(ctx, &item)
}

// releaseRowToRestore is the row a refused entry gets back: as it was, or
// without its change time when the delete proved the file's content changed,
// so the next scan reads the file instead of trusting the row.
func releaseRowToRestore(row *syncdomain.SyncedEntry, contentChanged bool) *syncdomain.SyncedEntry {
	if !contentChanged {
		return row
	}
	restored := *row
	restored.LocalCtime = 0

	return &restored
}

// reportReleaseRefusals says why the release could not remove the synced
// entries the survey filed as notRemoved (addRefused): the file is immutable, a folder would not go. Every later drain
// meets the same refusal, so it is one Warn per streak with the first cause
// and how many entries, repeats at Debug, and Info once a release removes
// what it meets again (R-6.6.30); the report and status name every entry.
func (e *Engine) reportReleaseRefusals(notRemoved []releaseRefusal) {
	var cause error
	var attrs []any
	if len(notRemoved) > 0 {
		first := notRemoved[0]
		cause = fmt.Errorf("%s: %w", first.path, cmp.Or(first.err, errReleaseKeptWithoutCause))
		attrs = append(attrs, slog.Int("entries", len(notRemoved)))
	}
	reportStreakOutcome(e.logger, streakReport{
		failing: &e.releaseRefusalFailing,
		warn: "Could not delete a synced entry of a removed shared folder; " +
			"the folder stays until it can be removed",
		repeat:    "synced entries of a removed shared folder still cannot be removed",
		recovered: "synced entries of a removed shared folder can be removed again",
	}, cause, attrs...)
}

// releaseEntryRemains reports whether the entry stored at storedPath is on
// disk, read without following a final link. An entry that cannot be read
// counts as gone.
func (e *Engine) releaseEntryRemains(storedPath string) bool {
	_, err := e.syncTree.Lstat(e.syncTree.Spelling(storedPath))

	return err == nil
}

// releaseRowCrossesSymlink reports whether a row's path is, or lies below, a
// symbolic link. The release never acts on one (surveyReleaseTree). An
// unreadable path counts as crossing one: its row stays.
func releaseRowCrossesSymlink(exec *syncexec.Executor, row *syncdomain.SyncedEntry) bool {
	_, crosses, err := exec.SymlinkBoundaryForPath(exec.SyncTree().Spelling(row.Path))

	return crosses || err != nil
}

// releaseStep is the local delete of one synced entry: a file must still
// hold the content its row records, a folder be the one the drain's last scan
// saw, or the row's when that scan has none.
func releaseStep(row *syncdomain.SyncedEntry, scanned *syncdecide.Facts) *syncexec.StepWork {
	facts := scanned
	if facts == nil || row.ItemType != syncdomain.ItemTypeFolder {
		facts = &syncdecide.Facts{
			Hash: cmp.Or(row.LocalHash, row.RemoteHash), Size: row.LocalSize, ModTime: row.LocalMtime, ChangeTime: row.LocalCtime,
			Identity:    synctree.FileIdentity{Device: row.LocalDevice, Inode: row.LocalInode, BirthTime: row.LocalBirthTime},
			HasIdentity: row.LocalHasIdentity,
		}
	}

	return &syncexec.StepWork{
		Step: syncdecide.Step{
			Kind: syncdecide.Delete, Side: syncdecide.Here, Type: row.ItemType,
			Before: syncdecide.Held{Presence: syncdecide.Has, Facts: *facts},
		},
		Path: row.Path,
	}
}

// restoreForgottenRows puts back the rows whose entries are still on disk and
// returns cause joined with any restore that failed. The restores run on a
// context without the caller's cancellation, bounded like an outcome commit,
// all of them under one bound (RunDetachedStoreAccess):
// a row whose entry stays must not be lost to a shutdown. A row whose entry
// is gone, or cannot be checked, stays forgotten: an entry without its row is
// adopted by the next run, a row without its entry is not safe.
func (r *releaseRun) restoreForgottenRows(ctx context.Context, rows []*syncdomain.SyncedEntry, cause error) error {
	errs := []error{cause}
	accessErr := syncexec.RunDetachedStoreAccess(ctx, syncdomain.OutcomeCommitTimeout, func(restoreCtx context.Context) error {
		for _, row := range rows {
			if !r.engine.releaseEntryRemains(row.Path) {
				continue
			}
			if err := r.restore(restoreCtx, row); err != nil {
				errs = append(errs, fmt.Errorf("sync: restoring the synced row of %s: %w", row.Path, err))
			}
		}

		return nil
	})
	errs = append(errs, accessErr)

	return errors.Join(errs...)
}

// emptyReleasedRoot removes the bundled junk left directly in the sync folder
// after a release, under the rule a folder delete applies to junk, and
// returns what still stands that no survey names: an entry the release could
// not remove, which keeps the folder like any other.
func (e *Engine) emptyReleasedRoot() (releaseSurvey, error) {
	entries, err := e.syncTree.ReadDir("")
	if err != nil {
		return releaseSurvey{}, fmt.Errorf("sync: reading the sync folder after releasing it: %w", err)
	}
	exec := syncexec.NewExecution(e.execCfg)
	var junk []os.DirEntry
	var survey releaseSurvey
	for _, entry := range entries {
		name := entry.Name()
		if exec.IsDisposable(name, entry.IsDir()) && (!entry.IsDir() || exec.FindNonDisposable(name) == "") {
			junk = append(junk, entry)
			continue
		}
		survey.notOnOneDrive = append(survey.notOnOneDrive, namekey.Stored(name))
	}
	err = exec.RemoveDisposableChildren("", junk)
	// Every drain of a folder whose junk stays fails the same way: one Warn
	// per streak, repeats at Debug (R-6.6.30); status names the junk.
	reportStreakOutcome(e.logger, streakReport{
		failing: &e.releasedRootJunkFailing,
		warn: "Could not remove junk from the local folder of a removed shared folder; " +
			"the folder stays until it can be removed",
		repeat:    "junk in the local folder of a removed shared folder still cannot be removed",
		recovered: "junk no longer keeps the local folder of a removed shared folder",
	}, err)
	if err != nil {
		for _, entry := range junk {
			survey.notOnOneDrive = append(survey.notOnOneDrive, namekey.Stored(entry.Name()))
		}
	}

	return survey, nil
}

// recordReleaseKept adds what the release kept to the report and records it
// as removed_folder_kept issues, replacing what an earlier release recorded.
// Content sync does not sync, a folder that cannot be written to and an entry
// the local delete could not remove are kept either way. A new or changed
// file is work for the next drain while the shared folder can be read, and
// kept, as not uploaded, when it cannot. A path that already holds an issue
// of another type keeps that issue, which already names it, and the sync
// folder itself holds none: the report names it. When the shared folder
// cannot be read, its own read failure then leaves the store
// (forgetSharedFolderReadFailure).
func (e *Engine) recordReleaseKept(
	ctx context.Context,
	report *Report,
	survey releaseSurvey,
	issues []syncdomain.ObservationIssueRow,
	sharedFolderUnreachable bool,
) error {
	e.logger.Debug("what keeps the local copy of a removed shared folder",
		slog.Int("not_on_onedrive", len(survey.notOnOneDrive)),
		slog.Int("not_synced", len(survey.unsynced)),
		slog.Int("not_writable", len(survey.notWritable)),
		slog.Int("not_removed", len(survey.notRemoved)),
		slog.Bool("shared_folder_unreadable", sharedFolderUnreachable),
	)
	kept := slices.Concat(survey.notOnOneDrive, survey.notWritable, survey.notRemoved)
	report.keep(&survey, sharedFolderUnreachable)
	if sharedFolderUnreachable {
		kept = append(kept, survey.unsynced...)
	}

	otherIssue := make(map[string]bool, len(issues))
	for i := range issues {
		if issues[i].IssueType != syncdomain.IssueRemovedFolderKept {
			otherIssue[issues[i].Path] = true
		}
	}
	batch := syncdomain.ObservationFindingsBatch{ManagedIssueTypes: []syncdomain.IssueType{syncdomain.IssueRemovedFolderKept}}
	for _, keptPath := range kept {
		if keptPath == "" || otherIssue[keptPath] {
			continue
		}
		batch.Issues = append(batch.Issues, syncdomain.ObservationIssue{
			Path:      keptPath,
			DriveID:   e.driveID,
			IssueType: syncdomain.IssueRemovedFolderKept,
		})
	}
	if err := e.store.ReconcileObservationFindings(ctx, &batch); err != nil {
		return fmt.Errorf("sync: recording what the release of the local tree kept: %w", err)
	}
	if !sharedFolderUnreachable {
		return nil
	}

	return e.forgetSharedFolderReadFailure(ctx, report)
}

// keep adds to the report what a release keeps of the tree.
func (r *Report) keep(survey *releaseSurvey, sharedFolderUnreachable bool) {
	r.KeptNotOnOneDrive = newKeptEntries(survey.notOnOneDrive)
	r.KeptNotWritable = newKeptEntries(survey.notWritable)
	r.KeptNotRemoved = newKeptEntries(survey.notRemoved)
	if sharedFolderUnreachable {
		r.KeptNotUploaded = newKeptEntries(survey.unsynced)
	} else {
		r.LeftForNextSync += len(survey.unsynced)
	}
}

// releaseLocalState is what the scan saw of an entry, as a local delete checks
// it.
func releaseLocalState(row *syncdomain.LocalStateRow) *syncdecide.Facts {
	return &syncdecide.Facts{
		Size: row.Size, Hash: row.Hash, ModTime: row.Mtime, ChangeTime: row.Ctime,
		Identity:    synctree.FileIdentity{Device: row.LocalDevice, Inode: row.LocalInode, BirthTime: row.LocalBirthTime},
		HasIdentity: row.LocalHasIdentity,
	}
}
