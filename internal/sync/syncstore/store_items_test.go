package syncstore

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

const itemTestDrive = "0123456789abcdef"

// itemDrive is a store whose rows of the two sides are the sides:
// a user changes them, and a step's commit is all that carries it out.
type itemDrive struct {
	*SyncStore

	t     *testing.T
	rng   *rand.Rand
	now   int64
	made  int
	parts int
	// keeps says that a folder deleted here stays.
	keeps bool
	// unlisted are what direct reads tell of folders no window reported, nil for one that is gone.
	unlisted map[string]*syncdecide.Entry
}

// itemTestStart is when the stores of these tests begin: before every tick.
func itemTestStart() time.Time { return time.Unix(0, 1) }

func openStoreAt(t *testing.T, path string) *SyncStore {
	t.Helper()
	registerFaultDriver(t)
	store, err := OpenSyncStoreForTest(t.Context(), path, slog.New(slog.DiscardHandler), true, itemTestStart, Hooks{
		SkipFsync: true, Driver: syncfixture.FaultDriverName,
	})
	require.NoError(t, err)
	t.Cleanup(func() {
		requireNoIndexIsMissing(t, path)
		assert.NoError(t, store.Close(context.WithoutCancel(t.Context())))
	})

	return store
}

func newItemDrive(t *testing.T, seed uint64) *itemDrive {
	t.Helper()

	return &itemDrive{
		SyncStore: openStoreAt(t, filepath.Join(t.TempDir(), "items.db")), t: t,
		rng: rand.New(rand.NewPCG(seed, 35)), now: 1000, //nolint:gosec // a seeded test
	}
}

func (d *itemDrive) tick() int64 { d.now++; return d.now }

func (d *itemDrive) inTx(do func(tx sqlTxRunner) error) {
	d.t.Helper()
	tx, err := beginPerfTx(d.t.Context(), d.db, d.logger)
	require.NoError(d.t, err)
	require.NoError(d.t, do(tx))
	require.NoError(d.t, tx.Commit())
}

// look reads the changed part, and in the same way all there is.
func (d *itemDrive) look(o *LookOptions) (part, whole syncdecide.Known, partLook, wholeLook *syncdecide.Look) {
	d.t.Helper()
	ctx := d.t.Context()
	part, partLook, err := d.ReadLook(ctx, o)
	require.NoError(d.t, err)
	tx, err := beginPerfTx(ctx, d.db, d.logger)
	require.NoError(d.t, err)
	issues, err := queryObservationIssueRowsWithRunner(ctx, tx)
	require.NoError(d.t, err)
	l := &lookReader{
		tx: tx, options: o, issues: issues, truth: syncdomain.NewTruthAvailabilityIndex(issues).StatusForPath,
		byKey: map[syncdecide.Key]*syncdecide.Item{}, paths: [2]map[syncdecide.Key]string{{}, {}},
	}
	_, err = tx.ExecContext(ctx, sqlMakeLookTables+`INSERT INTO settled VALUES (0, -1, '', '', 'folder');`)
	require.NoError(d.t, err)
	l.known.Items, err = everyItemTx(ctx, tx)
	require.NoError(d.t, err)
	for i := range l.known.Items {
		l.byKey[l.known.Items[i].Key] = &l.known.Items[i]
	}
	require.NoError(d.t, l.readEntries(ctx, `<> ''`, `<> ''`))
	require.NoError(d.t, l.dateHere(ctx))
	l.leaveAlone()
	require.NoError(d.t, l.keepFolders(ctx))
	require.NoError(d.t, l.count(ctx))
	require.NoError(d.t, tx.Rollback())

	return part, l.known, partLook, &l.look
}

// besidesFolderTimes are the items changed without the folders whose time or
// tag alone did: a part leaves such a folder out, because it says only that
// something in the folder changed.
func besidesFolderTimes(changed []*syncdecide.Item, whole, part *syncdecide.Known) []*syncdecide.Item {
	was := map[syncdecide.Key]*syncdecide.Item{}
	for i := range whole.Items {
		was[whole.Items[i].Key] = &whole.Items[i]
	}
	inPart := map[syncdecide.Key]bool{}
	for i := range part.Items {
		inPart[part.Items[i].Key] = true
	}
	kept := slices.DeleteFunc(slices.Clone(changed), func(changed *syncdecide.Item) bool {
		x := *changed
		before := was[x.Key]
		if before == nil || inPart[x.Key] || x.Type != syncdomain.ItemTypeFolder {
			return false
		}
		for side := range x.Sides {
			facts, old := &x.Sides[side].Facts, &before.Sides[side].Facts
			facts.ETag, facts.Size, facts.SizeUnknown = old.ETag, old.Size, old.SizeUnknown
			facts.ModTime, facts.ChangeTime = old.ModTime, old.ChangeTime
			x.Sides[side].Unproven = before.Sides[side].Unproven // SaveDecision judges what a part left out (Decision.UnprovenSince)
		}

		return reflect.DeepEqual(&x, before)
	})

	return append([]*syncdecide.Item(nil), kept...)
}

// answeredLook is a look with every direct read answered that it asks for. The
// part asks what the whole does.
func (d *itemDrive) answeredLook(o *LookOptions) (part, whole syncdecide.Known, partLook, wholeLook *syncdecide.Look) {
	d.t.Helper()
	o.Answers = map[syncdecide.Read]*syncdecide.Entry{}
	for {
		part, whole, partLook, wholeLook = d.look(o)
		_, reads, err := syncdecide.Recognize(part, partLook)
		require.NoError(d.t, err)
		_, wholeReads, err := syncdecide.Recognize(whole, wholeLook)
		require.NoError(d.t, err)
		// Which of two things sync leaves alone has a name is of no use to it.
		require.ElementsMatch(d.t, slices.DeleteFunc(slices.Clone(wholeReads), func(read syncdecide.Read) bool {
			return !slices.Contains(reads, read) && d.isLeftAlone(read.Ref)
		}), reads, "the part asks something else than the whole")
		if len(wholeReads) == 0 {
			return part, whole, partLook, wholeLook
		}
		for _, read := range wholeReads {
			o.Answers[read] = d.answer(read)
		}
	}
}

// isLeftAlone reports whether sync leaves an item, or a folder above it, alone.
func (d *itemDrive) isLeftAlone(id string) (alone bool) {
	d.t.Helper()
	d.inTx(func(tx sqlTxRunner) (err error) {
		_, alone, err = remotePathTx(d.t.Context(), tx, id)

		return err
	})

	return alone
}

// syncOnce looks, decides from the part and from everything, and carries the
// decision out. It returns how many steps ran.
func (d *itemDrive) syncOnce(o *LookOptions) int {
	d.t.Helper()
	ctx := d.t.Context()
	part, whole, partLook, wholeLook := d.answeredLook(o)
	policy := &syncdecide.Policy{Now: time.Unix(0, d.now), Approved: map[syncdecide.ItemDelete]bool{}}
	decide := func(known syncdecide.Known, look *syncdecide.Look) *syncdecide.Decision {
		d.t.Helper()
		seen, reads, err := syncdecide.Recognize(known, look)
		require.NoError(d.t, err)
		require.Empty(d.t, reads)
		decision, err := syncdecide.Decide(seen, policy)
		require.NoError(d.t, err)

		return decision
	}
	for _, held := range decide(whole, wholeLook).Held {
		policy.Approved[held.ItemDelete] = true
	}
	all, decision := decide(whole, wholeLook), decide(part, partLook)
	require.Equal(d.t, besidesFolderTimes(all.Items, &whole, &part), decision.Items)
	require.Equal(d.t, all.Removed, decision.Removed)
	require.Equal(d.t, len(whole.Items), len(part.Items)+part.Settled)
	if part.Settled > 0 {
		d.parts++
	}
	if d.unlisted != nil {
		_, err := d.SaveAnswers(ctx, o.Answers)
		require.NoError(d.t, err)
	}
	require.NoError(d.t, d.SaveDecision(ctx, decision, o.NotRead))

	work, ran := syncdecide.OpenWork(decision, syncdomain.SyncBidirectional), 0
	for steps := work.Ready(); len(steps) > 0; steps = work.Ready() {
		for i := range steps {
			step := &steps[i]
			require.NoError(d.t, d.NoteStep(ctx, step, noteOf(step, &step.Source.Facts, d.tick())))
			result := d.carryOut(step)
			kept := d.keeps && step.Kind == syncdecide.Delete && step.Type == syncdomain.ItemTypeFolder
			require.NoError(d.t, d.CommitStep(ctx, &StepCommit{Step: step, Result: result, Kept: kept}))
			ran++
			if kept {
				work.Done(step, nil)

				continue
			}
			work.Done(step, result)
			d.requireSameItem(work, step)
		}
	}
	d.requireDone(work, &wholeLook[syncdecide.OneDrive])

	return ran
}

// requireDone fails when something is left that nothing holds back: what waits
// for another item waits in the end for one with a reason of its own, or for the name
// here of one that sync leaves alone on OneDrive, with which nothing is to be done.
func (d *itemDrive) requireDone(work *syncdecide.Work, there *syncdecide.Listing) {
	d.t.Helper()

	left := work.Left()
	of := map[syncdecide.ItemSide]syncdecide.Left{}
	for _, l := range left {
		of[l.ItemSide] = l
	}
	for _, l := range left {
		for range left {
			if l.Reason == syncdecide.Waits {
				on, isLeft := of[l.On]
				if !isLeft && l.On.Side == syncdecide.Here && slices.ContainsFunc(there.Entries, func(e syncdecide.Entry) bool {
					return e.LeftAlone && e.Ref == work.Item(l.On.Item).Sides[syncdecide.OneDrive].Facts.ID
				}) {
					on.Reason = syncdecide.Stays
				}
				l = on
			}
		}
		require.NotContains(d.t, []syncdecide.Reason{"", syncdecide.Running, syncdecide.Waits}, l.Reason, "stuck: %+v", left)
	}
}

// requireSameItem fails unless the store has the step's item as the work does.
// The work forgets a file that is as decided on both sides.
func (d *itemDrive) requireSameItem(work *syncdecide.Work, step *syncdecide.Step) {
	d.t.Helper()

	stored := d.item(step.Item)
	if known := work.Item(step.Item); known != nil {
		require.Equal(d.t, *known, stored, "the store and the work disagree after %s", step.Kind)

		return
	}
	require.NotNil(d.t, stored.Agreed, "the work forgot after %s what the store has not settled", step.Kind)
	for side := range stored.Sides {
		held := &stored.Sides[side]
		require.Equal(d.t, syncdecide.Has, held.Presence, "forgotten after %s", step.Kind)
		require.Equal(d.t, stored.Agreed.Place, held.Place, "forgotten after %s", step.Kind)
		require.Equal(d.t, stored.Agreed.Version, held.Version, "forgotten after %s", step.Kind)
		require.Nil(d.t, held.Begun, "forgotten after %s", step.Kind)
	}
}

func (d *itemDrive) item(key syncdecide.Key) (item syncdecide.Item) {
	d.t.Helper()
	d.inTx(func(tx sqlTxRunner) (err error) {
		item, err = itemTx(d.t.Context(), tx, key)

		return err
	})

	return item
}

func (d *itemDrive) answer(read syncdecide.Read) (found *syncdecide.Entry) {
	d.t.Helper()
	if folder, unlisted := d.unlisted[read.Ref]; unlisted {
		delete(d.unlisted, read.Ref) // the store has it from here on

		return folder
	}
	d.inTx(func(tx sqlTxRunner) error {
		entries, err := collectRows(d.t.Context(), tx, "the remote tree", `SELECT `+sqlRemoteTreeColumns+` FROM remote_tree r
			WHERE r.item_id = ? OR ? = '' AND r.parent_id = ? AND r.name = ?`, []any{read.Ref, read.Ref, read.Parent, read.Name}, scanRemoteEntry)
		if len(entries) > 0 {
			found = &entries[0]
		}

		return err
	})

	return found
}

// carryOut is what a side would report after the step.
func (d *itemDrive) carryOut(step *syncdecide.Step) *syncdecide.Result {
	d.made++
	f := step.Before.Facts
	if step.Kind == syncdecide.Make || step.Kind == syncdecide.Write {
		f = syncdecide.Facts{ID: f.ID, Hash: step.Source.Facts.Hash, Size: step.Source.Facts.Size, Identity: f.Identity, HasIdentity: f.HasIdentity}
	}
	if step.Side == syncdecide.Here {
		if step.Kind == syncdecide.Make {
			f.HasIdentity, f.Identity = true, synctree.FileIdentity{Device: 1, Inode: uint64(d.made)}
		}
		f.ID, f.ETag, f.ChangeTime = "", "", d.tick()
	} else {
		if step.Kind == syncdecide.Make {
			f.ID = fmt.Sprintf("made-%d", d.made)
		}
		f.HasIdentity, f.Identity = false, synctree.FileIdentity{}
		f.ChangeTime, f.ETag = 0, fmt.Sprintf("tag-%d", d.made)
	}

	return &syncdecide.Result{Facts: f, Version: step.Version, At: d.tick()}
}

// change is one random act of a user on one side.
func (d *itemDrive) change() {
	d.t.Helper()
	if d.rng.IntN(2) == 0 {
		d.changeHere()
	} else {
		d.changeThere()
	}
}

func pick[T any](rng *rand.Rand, from []T) T { return from[rng.IntN(len(from))] }

func (d *itemDrive) name() string { return pick(d.rng, []string{"a", "b", "c", "d", "e"}) }

func (d *itemDrive) rowsHere() []syncdomain.LocalStateRow {
	d.t.Helper()
	rows, err := d.ListLocalState(d.t.Context())
	require.NoError(d.t, err)

	return rows
}

func (d *itemDrive) changeHere() {
	d.t.Helper()
	ctx, rows := d.t.Context(), d.rowsHere()
	taken, dirs := map[string]bool{}, []string{""}
	for i := range rows {
		taken[rows[i].Path] = true
		if rows[i].ItemType == syncdomain.ItemTypeFolder {
			dirs = append(dirs, rows[i].Path)
		}
	}
	to := filepath.Join(pick(d.rng, dirs), d.name())
	act := d.rng.IntN(5)
	if len(rows) == 0 || act < 2 {
		if !taken[to] {
			d.made++
			row := syncdomain.LocalStateRow{
				Path: to, ItemType: syncdomain.ItemTypeFolder, Ctime: d.tick(),
				LocalDevice: 1, LocalInode: uint64(d.made), LocalHasIdentity: true,
			}
			if act == 0 {
				row.ItemType, row.Hash, row.Size, row.Mtime = syncdomain.ItemTypeFile, fmt.Sprintf("h%d", d.made), 1, d.now
			}
			changeLocalStateForTest(d.t, d.SyncStore, []syncdomain.LocalStateRow{row}, nil)
		}

		return
	}
	row := pick(d.rng, rows)
	switch {
	case act == 2:
		changeLocalStateForTest(d.t, d.SyncStore, nil, []string{row.Path})
	case act == 3 && row.ItemType == syncdomain.ItemTypeFile:
		d.made++
		row.Hash, row.Mtime, row.Ctime = fmt.Sprintf("h%d", d.made), d.tick(), d.now
		changeLocalStateForTest(d.t, d.SyncStore, []syncdomain.LocalStateRow{row}, nil)
	case !taken[to] && !syncdomain.PathInScope(to, row.Path):
		d.inTx(func(tx sqlTxRunner) error {
			if err := deleteLocalStatePathTx(ctx, tx, row.Path); err != nil {
				return err
			}
			if err := repathSubtreeTx(ctx, tx, row.Path, to); err != nil {
				return err
			}
			row.Path, row.Ctime = to, d.tick()

			return upsertLocalStateRowTx(ctx, tx, row)
		})
	}
}

func (d *itemDrive) rowsThere() []RemoteItemForTest {
	d.t.Helper()
	rows, err := d.ListRemoteStateForTest(d.t.Context())
	require.NoError(d.t, err)

	return rows
}

func (d *itemDrive) changeThere() {
	d.t.Helper()
	rows := d.rowsThere()
	taken, folders := map[string]bool{}, []RemoteItemForTest{{}}
	for i := range rows {
		taken[rows[i].Path] = true
		if rows[i].ItemType == syncdomain.ItemTypeFolder {
			folders = append(folders, rows[i])
		}
	}
	folder := pick(d.rng, folders)
	to := filepath.Join(folder.Path, d.name())
	d.made++
	act := d.rng.IntN(5)
	if len(rows) == 0 || act < 2 {
		event := syncdomain.ObservedItem{
			ItemID: fmt.Sprintf("id%d", d.made), ParentID: folder.ItemID, Name: filepath.Base(to), ItemType: syncdomain.ItemTypeFolder, ETag: "new",
		}
		if act == 0 {
			event.ItemType, event.Hash, event.Size, event.Mtime = syncdomain.ItemTypeFile, fmt.Sprintf("h%d", d.made), 1, d.tick()
		}
		if !taken[to] {
			d.observe(event)
		}

		return
	}
	row := pick(d.rng, rows)
	event := syncdomain.ObservedItem{
		ItemID: row.ItemID, ParentUnknown: true, ItemType: row.ItemType, Hash: row.Hash, Size: row.Size, Mtime: row.Mtime,
		ETag: fmt.Sprintf("tag-%d", d.made),
	}
	switch {
	case act == 2:
		event.IsDeleted = true
		d.observe(event)
	case act == 3:
		if row.ItemType == syncdomain.ItemTypeFile && d.rng.IntN(2) == 0 {
			event.Hash, event.Mtime = fmt.Sprintf("h%d", d.made), d.tick()
		}
		d.observe(event)
	case !taken[to] && !syncdomain.PathInScope(to, row.Path):
		event.Name, event.ParentID, event.ParentUnknown = filepath.Base(to), folder.ItemID, false
		d.observe(event)
	}
}

func (d *itemDrive) observe(events ...syncdomain.ObservedItem) {
	d.t.Helper()
	require.NoError(d.t, commitObservation(d.t.Context(), d.SyncStore, events, "", driveid.New(itemTestDrive)))
}

// list commits a listing of everything OneDrive holds.
func (d *itemDrive) list(covers syncdomain.Extent, items ...syncdomain.ObservedItem) ObservedWindow {
	d.t.Helper()
	did, err := d.CommitObservationWindow(d.t.Context(), &ObservationWindow{
		Items: items, Covers: covers, Cursor: "listed",
	})
	require.NoError(d.t, err)

	return did
}

func (d *itemDrive) requireSame() {
	d.t.Helper()
	type file struct{ path, kind, hash string }
	var here, there []file
	for _, row := range d.rowsHere() {
		here = append(here, file{row.Path, row.ItemType.String(), row.Hash})
	}
	for _, row := range d.rowsThere() {
		there = append(there, file{row.Path, row.ItemType.String(), row.Hash})
	}
	slices.SortFunc(there, func(a, b file) int { return slices.Compare([]string{a.path}, []string{b.path}) })
	slices.SortFunc(here, func(a, b file) int { return slices.Compare([]string{a.path}, []string{b.path}) })
	require.Equal(d.t, here, there)
}

// Validates: R-2.17.1
//
// The decision from the part of the drive the store reads is the decision
// from all of it, the store holds of every item what the work does, and both
// sides end equal.
func TestStoreItems_APartOfTheDriveDecidesAsTheWholeDoes(t *testing.T) {
	t.Parallel()
	parts := 0
	for seed := range partSeeds(40) {
		d := newItemDrive(t, seed)
		for range 8 {
			for range 1 + d.rng.IntN(5) {
				d.change()
			}
			for passes := 0; d.syncOnce(&LookOptions{Began: d.tick()}) > 0; passes++ {
				require.Less(t, passes, 6, "seed %d does not settle", seed)
			}
			d.requireSame()
		}
		parts += d.parts
	}
	assert.Greater(t, uint64(parts), 3*partSeeds(40), "too few looks left anything out")
}

// strayThere puts an item, new or known, into a folder no window reported: one
// that is somewhere in the drive, or is gone again with what is in it.
func (d *itemDrive) strayThere() {
	d.t.Helper()
	rows := d.rowsThere()
	d.made++
	lost := fmt.Sprintf("lost-%d", d.made)
	up := ""
	stray := fileThere(fmt.Sprintf("id%d", d.made), lost, "stray")
	var moved string // no folder goes into itself
	if len(rows) > 0 && d.rng.IntN(3) > 0 {
		row := pick(d.rng, rows)
		moved = row.Path
		stray = syncdomain.ObservedItem{ItemID: row.ItemID, ParentID: lost, Name: "stray", ItemType: row.ItemType, TypeUnknown: true, ETag: "moved"}
	}
	for i := range rows {
		if rows[i].ItemType == syncdomain.ItemTypeFolder && (moved == "" || !syncdomain.PathInScope(rows[i].Path, moved)) && d.rng.IntN(2) == 0 {
			up = rows[i].ItemID
		}
	}
	d.unlisted[lost] = nil
	if d.rng.IntN(3) > 0 {
		d.unlisted[lost] = &syncdecide.Entry{
			Ref: lost, Parent: up, Name: lost, Type: syncdomain.ItemTypeFolder, Facts: syncdecide.Facts{ID: lost, ETag: "read", SizeUnknown: true},
		}
	}
	d.observe(stray)
}

// leftAloneThere reports something sync leaves alone, new or known until now,
// with something in it: a notebook, a shortcut, a vault.
func (d *itemDrive) leftAloneThere() {
	d.t.Helper()
	d.made++
	id, in := fmt.Sprintf("alone%d", d.made), fileThere(fmt.Sprintf("in%d", d.made), "", fmt.Sprintf("in%d", d.made))
	book := folderThere(id, "", d.name())
	rows := d.rowsThere()
	if len(rows) > 0 {
		row := pick(d.rng, rows)
		if d.rng.IntN(2) == 0 {
			book.ItemID, book.Name, book.ParentUnknown = row.ItemID, "", true
		} else if row.ItemType == syncdomain.ItemTypeFolder {
			book.ParentID = row.ItemID
		}
	}
	book.LeftAlone, in.ParentID = true, book.ItemID
	d.observe(book, in)
}

// Validates: R-2.4.7, R-2.12.6, R-2.17.1
//
// What sync leaves alone, and all in it, costs a look nothing while the folder
// it is in is settled, and changes nothing in what is decided.
func TestStoreItems_APartWithWhatSyncLeavesAloneDecidesAsTheWholeDoes(t *testing.T) {
	t.Parallel()
	parts := 0
	for seed := range partSeeds(60) {
		d := newItemDrive(t, seed)
		for range 8 {
			for range 1 + d.rng.IntN(4) {
				if d.rng.IntN(4) == 0 {
					d.leftAloneThere()
				} else {
					d.change()
				}
			}
			for passes := 0; d.syncOnce(&LookOptions{Began: d.tick()}) > 0; passes++ {
				require.Less(t, passes, 10, "seed %d does not settle", seed)
			}
		}
		parts += d.parts
	}
	assert.Greater(t, uint64(parts), 3*partSeeds(40), "too few looks left anything out")
}

// Validates: R-2.4.20, R-2.15.4, R-2.17.1
//
// An item whose folder no window reported is loaded like any other change,
// with what is in it: the part of the drive the store reads then asks what
// all of it asks, and decides the same.
func TestStoreItems_APartWithAnUnknownFolderDecidesAsTheWholeDoes(t *testing.T) {
	t.Parallel()
	parts, strays := 0, 0
	for seed := range partSeeds(60) {
		d := newItemDrive(t, seed)
		d.unlisted = map[string]*syncdecide.Entry{}
		for range 8 {
			for range 1 + d.rng.IntN(4) {
				if d.rng.IntN(3) == 0 {
					d.strayThere()
					strays++
				} else {
					d.change()
				}
			}
			d.now += int64(ListingLag) // what sync wrote is seen by now
			// A folder found gone takes what was in it off the next look only.
			for passes, idle := 0, 0; idle < 2; passes++ {
				require.Less(t, passes, 10, "seed %d does not settle", seed)
				idle++
				if d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
					idle = 0
				}
			}
			d.requireSame()
		}
		parts += d.parts
	}
	assert.Greater(t, uint64(parts), 3*partSeeds(40), "too few looks left anything out")
	assert.Greater(t, uint64(strays), 3*partSeeds(40))
}

// partSeeds is a tenth of n under the race detector: these drives are one
// goroutine's.
func partSeeds(n uint64) uint64 {
	if syncfixture.RaceDetectorEnabled {
		return n / 10
	}

	return n
}

func fileThere(id, parentID, name string) syncdomain.ObservedItem {
	return syncdomain.ObservedItem{ItemID: id, ParentID: parentID, Name: name, ItemType: syncdomain.ItemTypeFile, Hash: "h" + id, Size: 1, ETag: "1"}
}

func folderThere(id, parentID, name string) syncdomain.ObservedItem {
	return syncdomain.ObservedItem{ItemID: id, ParentID: parentID, Name: name, ItemType: syncdomain.ItemTypeFolder, ETag: "1"}
}

func (d *itemDrive) pathsThere() []string {
	d.t.Helper()
	var paths []string
	for _, row := range d.rowsThere() {
		paths = append(paths, row.Path)
	}
	slices.Sort(paths)

	return paths
}

// Validates: R-2.12.7
//
// The tree holds what a window says whatever order it says it in, and what
// moved out of a deleted folder stays.
func TestStoreItems_AWindowAppliesInAnyOrder(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	d.observe(fileThere("f", "in", "f"), folderThere("in", "out", "in"), folderThere("out", "", "out"), fileThere("g", "out", "g"))
	require.Equal(t, []string{"out", "out/g", "out/in", "out/in/f"}, d.pathsThere())

	gone := folderThere("out", "", "out")
	gone.IsDeleted = true
	d.observe(gone, folderThere("in", "", "in"))
	assert.Equal(t, []string{"in", "in/f"}, d.pathsThere())

	a, b := fileThere("a", "", "one"), fileThere("b", "", "two")
	d.observe(a, b)
	a.Name, b.Name = "two", "one"
	d.observe(a, b)
	issues, err := d.ListObservationIssues(t.Context())
	require.NoError(t, err)
	assert.Empty(t, issues, "a swap is not two items of one name")
	assert.Equal(t, []string{"in", "in/f", "one", "two"}, d.pathsThere())
}

// alone are the entries of a side sync leaves alone, by name.
func alone(l *syncdecide.Listing) []string {
	var names []string
	for i := range l.Entries {
		if l.Entries[i].LeftAlone {
			names = append(names, l.Entries[i].Name)
		}
	}
	slices.Sort(names)

	return names
}

// Validates: R-2.12.6
//
// What sync does not touch still has its name in a look: what the filter
// hides, what could not be read, OneDrive's two items of one name, and a
// folder another engine syncs. A synced item there is not one that is gone.
func TestStoreItems_WhatSyncLeavesAloneKeepsItsName(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	ctx := t.Context()
	d.observe(folderThere("dir", "", "dir"), fileThere("f", "dir", "f"), fileThere("g", "dir", "g"))
	for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
	}
	d.requireSame()

	d.observe(fileThere("t1", "", "twin"), fileThere("t2", "", "twin"))
	changeLocalStateForTest(t, d.SyncStore, nil, []string{"dir/f", "dir/g"})
	require.NoError(t, d.ReconcileObservationFindings(ctx, &syncdomain.ObservationFindingsBatch{
		Issues:            []syncdomain.ObservationIssue{{Path: "dir/g", IssueType: syncdomain.IssueHashError}},
		ManagedIssueTypes: []syncdomain.IssueType{syncdomain.IssueHashError},
	}))
	o := &LookOptions{
		Began: d.tick(), Protected: map[string]ProtectedPath{"shared": {There: true}},
		Shortcuts: []LookShortcut{{ID: "link", Name: "shared"}},
		Filter:    syncdomain.NewContentFilter(syncdomain.ContentFilterConfig{IgnoredPaths: []string{"f"}}),
	}
	_, look, err := d.ReadLook(ctx, o)
	require.NoError(t, err)
	assert.Equal(t, []string{"f", "g", "shared"}, alone(&look[syncdecide.Here]))
	assert.Equal(t, []string{"f", "shared", "twin", "twin"}, alone(&look[syncdecide.OneDrive]))
	assert.Zero(t, d.syncOnce(o), "nothing is made or deleted")
	assert.Equal(t, []string{"dir", "dir/f", "dir/g", "twin", "twin"}, d.pathsThere())
}

// Validates: R-2.4.2, R-2.4.20
//
// An item that left a name sync does not look at is shown once, where it is: a
// second entry at the old name would hide that it moved, or that nobody knows
// where to.
func TestStoreItems_AnItemThatLeftAHiddenNameIsShownOnce(t *testing.T) {
	t.Parallel()
	for name, parent := range map[string]string{"to a folder sync looks at": "seen", "to a folder nobody reported": "nowhere"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newItemDrive(t, 1)
			d.observe(folderThere("dir", "", "dir"), folderThere("seen", "", "seen"), fileThere("f", "dir", "f"))
			for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
			}
			d.observe(fileThere("f", parent, "f"))
			_, look, err := d.ReadLook(t.Context(), &LookOptions{
				Began: d.tick(), Filter: syncdomain.NewContentFilter(syncdomain.ContentFilterConfig{IgnoredPaths: []string{"dir/f"}}),
			})
			require.NoError(t, err)
			var parents []string
			for _, e := range look[syncdecide.OneDrive].Entries {
				if e.Ref == "f" {
					parents = append(parents, e.Parent)
				}
			}
			assert.Equal(t, []string{parent}, parents)
		})
	}
}

// Validates: R-2.15.3, R-2.17.2
//
// A listing of everything takes the place of what was stored, with the
// position it leaves. An item in a folder the listing lacks waits for an answer
// about the folder.
func TestCommitObservationWindow_AListingOfEverythingReplacesTheTree(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	d.observe(folderThere("dir", "", "dir"), fileThere("in", "dir", "in"), fileThere("stays", "", "stays"), fileThere("goes", "", "goes"))
	did := d.list(syncdomain.ExtentWhole, fileThere("in", "dir", "in"), fileThere("stays", "", "stays"))
	assert.Equal(t, ObservedWindow{Changed: true}, did)
	assert.Equal(t, []string{"stays"}, d.pathsThere())
	_, known, err := remoteEntryTx(t.Context(), d.db, "in")
	require.NoError(t, err)
	assert.True(t, known)
	state, err := d.ReadObservationState(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "listed", state.Cursor)

	assert.Equal(t, ObservedWindow{}, d.list(syncdomain.ExtentWhole, fileThere("in", "dir", "in"), fileThere("stays", "", "stays")))
	assert.Equal(t, ObservedWindow{Changed: true}, d.list(syncdomain.ExtentWhole))
	assert.Empty(t, d.pathsThere(), "a listing of nothing is a listing")
}

// Validates: R-2.17.2
//
// A folder that stayed here for what sync ignores in it does not go up again.
func TestStoreItems_AFolderKeptHereDoesNotGoUpAgain(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	d.observe(folderThere("dir", "", "dir"), fileThere("f", "dir", "f"))
	for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
	}
	gone := folderThere("dir", "", "dir")
	gone.IsDeleted = true
	d.observe(gone)
	d.keeps = true
	assert.Equal(t, 2, d.syncOnce(&LookOptions{Began: d.tick()}), "the file goes and the folder stays")
	require.Len(t, d.rowsHere(), 1)
	assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick()}))
	assert.Empty(t, d.pathsThere())
}

// Validates: R-2.15.3
//
// What a listing lacks after OneDrive lost changes goes up again, folder and
// content, once OneDrive says that it is gone, however many listings lack it
// before OneDrive answers. One that OneDrive has shown since was not lost: that
// it is gone later is a delete.
func TestSaveAnswers_WhatOneDriveLostGoesUpAgain(t *testing.T) {
	t.Parallel()
	dir, in := folderThere("dir", "", "dir"), fileThere("f", "dir", "f")
	gone := dir
	gone.IsDeleted = true
	list := func(covers syncdomain.Extent, items ...syncdomain.ObservedItem) func(*itemDrive) {
		return func(d *itemDrive) { d.list(covers, items...) }
	}
	read := func(answer *syncdecide.Entry, forgets bool) func(*itemDrive) {
		return func(d *itemDrive) {
			forgot, err := d.SaveAnswers(d.t.Context(), map[syncdecide.Read]*syncdecide.Entry{{Ref: "dir"}: answer})
			require.NoError(d.t, err)
			assert.Equal(d.t, forgets, forgot)
		}
	}
	loses, lacks := list(syncdomain.ExtentWholeAfterLoss), list(syncdomain.ExtentWhole)
	for name, c := range map[string]struct {
		before []func(*itemDrive)
		lost   bool
	}{
		"after a loss":              {[]func(*itemDrive){loses}, true},
		"after no loss":             {[]func(*itemDrive){lacks}, false},
		"after a listing since":     {[]func(*itemDrive){loses, lacks}, true},
		"after two losses":          {[]func(*itemDrive){loses, loses}, true},
		"after another item's loss": {[]func(*itemDrive){list(syncdomain.ExtentWholeAfterLoss, dir), lacks}, false},
		"found by a listing since":  {[]func(*itemDrive){loses, list(syncdomain.ExtentWhole, dir, in), lacks}, false},
		"shown since":               {[]func(*itemDrive){loses, func(d *itemDrive) { d.observe(dir, in) }, lacks}, false},
		"read since": {[]func(*itemDrive){loses, read(&syncdecide.Entry{
			Ref: "dir", Name: "dir", Type: syncdomain.ItemTypeFolder, Facts: syncdecide.Facts{ID: "dir"},
		}, false)}, false},
		"reported gone since": {[]func(*itemDrive){loses, func(d *itemDrive) { d.observe(gone) }}, true},
		"deleted since":       {[]func(*itemDrive){list(syncdomain.ExtentWholeAfterLoss, dir, in), func(d *itemDrive) { d.observe(gone) }}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newItemDrive(t, 1)
			d.observe(dir, in)
			for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
			}
			for _, step := range c.before {
				step(d)
			}
			read(nil, c.lost)(d)
			assert.Equal(t, 2, d.syncOnce(&LookOptions{Began: d.tick()}))
			if c.lost {
				assert.Equal(t, []string{"dir", "dir/f"}, d.pathsThere())
			} else {
				assert.Empty(t, d.pathsThere())
			}
		})
	}
}

// A step whose record is lost at a crash is still noted as begun, and a store
// of another generation is refused.
func TestStoreItems_ACrashLosesTheRecordNotTheNote(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "items.db")
	store, err := OpenSyncStoreForTest(t.Context(), path, slog.New(slog.DiscardHandler), true, nil, Hooks{
		SkipFsync: true, CrashAt: func(point string) error {
			if point == syncdomain.CrashPointCommitOutcome {
				return assert.AnError
			}

			return nil
		},
	})
	require.NoError(t, err)
	item := syncdecide.Item{Key: 7, Type: syncdomain.ItemTypeFile}
	item.Sides[syncdecide.OneDrive] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "f"}, Version: 1, Facts: syncdecide.Facts{ID: "f", Hash: "h"}}
	require.NoError(t, store.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))
	step := &syncdecide.Step{Kind: syncdecide.Make, Item: 7, Type: item.Type, Side: syncdecide.Here, To: syncdecide.Place{Name: "f"}, Version: 1}
	require.NoError(t, store.NoteStep(t.Context(), step, noteOf(step, &syncdecide.Facts{Hash: "h"}, 5)))
	require.ErrorIs(t, store.CommitStep(t.Context(), &StepCommit{Step: step, Result: &syncdecide.Result{Version: 1, At: 6}}), assert.AnError)
	require.NoError(t, store.Close(t.Context()))

	d := &itemDrive{SyncStore: openStoreAt(t, path), t: t}
	item.Sides[syncdecide.Here].Begun = &syncdecide.Begun{Kind: syncdecide.Make, To: step.To, Version: 1, Facts: syncdecide.Facts{Hash: "h"}, At: 5}
	assert.Equal(t, item, d.item(7))
	assert.Empty(t, d.rowsHere())
	require.NoError(t, d.NoteStep(t.Context(), step, nil))
	assert.Nil(t, d.item(7).Sides[syncdecide.Here].Begun)
}

// Validates: R-2.5.5
//
// What is at the top of the drive has "" for its folder. Whatever asks to take out
// or to record an item without an ID is refused, and all of it stays.
func TestStoreItems_AnItemWithoutAnIDChangesNothingInTheTree(t *testing.T) {
	t.Parallel()

	noID := &syncdecide.Item{Key: 7, Type: syncdomain.ItemTypeFile}
	noID.Sides[syncdecide.OneDrive] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "f"}, Version: 1}
	for name, c := range map[string]struct {
		does    func(d *itemDrive) error
		refuses string
	}{
		"a report that it is gone": {func(d *itemDrive) error {
			return commitObservation(t.Context(), d.SyncStore, []syncdomain.ObservedItem{{IsDeleted: true}}, "", driveid.New(itemTestDrive))
		}, ""},
		"a report that it is there": {func(d *itemDrive) error {
			return commitObservation(t.Context(), d.SyncStore, []syncdomain.ObservedItem{fileThere("", "", "f")}, "", driveid.New(itemTestDrive))
		}, "has no ID"},
		"a delete": {func(d *itemDrive) error {
			require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{noID}}, nil))
			return d.CommitStep(t.Context(), &StepCommit{
				Step: &syncdecide.Step{
					Kind: syncdecide.Delete, Item: 7, Type: noID.Type, Side: syncdecide.OneDrive, Before: noID.Sides[syncdecide.OneDrive],
				},
				Result: &syncdecide.Result{At: 5},
			})
		}, "has no ID"},
		"a direct read": {func(d *itemDrive) error {
			_, err := d.SaveAnswers(t.Context(), map[syncdecide.Read]*syncdecide.Entry{{}: nil})
			return err
		}, ""},
		"a live read": {func(d *itemDrive) error { return d.ForgetRemoteItem(t.Context(), "") }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newItemDrive(t, 1)
			d.observe(fileThere("one", "", "one"), folderThere("two", "", "two"), fileThere("three", "two", "three"))

			if err := c.does(d); c.refuses != "" {
				require.ErrorContains(t, err, c.refuses)
			} else {
				require.NoError(t, err)
			}
			assert.Equal(t, []string{"one", "two", "two/three"}, d.pathsThere())
		})
	}
}

// Validates: R-2.8.6, R-5.6.15
//
// A look made while a file goes up takes the empty file that the upload began
// with for the item. When the upload fails and takes that away again, the item
// is as it was before the step: nothing waits for OneDrive to show its absence, and
// an answer that OneDrive gave before does not bring it back.
func TestStoreItems_AMakeTakenBackAfterALookLeavesTheItemAsItWas(t *testing.T) {
	t.Parallel()
	for name, before := range map[string]syncdecide.Held{
		"never there": {},
		"deleted there": {
			Presence: syncdecide.Gone, Place: syncdecide.Place{Name: "f"}, Version: 1, Facts: syncdecide.Facts{ID: "first", Hash: "old"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newItemDrive(t, 1)
			item := syncdecide.Item{Key: 7, Type: syncdomain.ItemTypeFile}
			item.Sides[syncdecide.Here] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "f"}, Version: 2, Facts: syncdecide.Facts{Hash: "h"}}
			step := &syncdecide.Step{Kind: syncdecide.Make, Item: 7, Type: item.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Name: "f"}, Version: 2, Before: before}
			step.Before.Begun = noteOf(step, &syncdecide.Facts{}, 5)
			seen := item
			seen.Agreed = &syncdecide.Agreement{Place: step.To}
			seen.Sides[syncdecide.OneDrive] = syncdecide.Held{Presence: syncdecide.Has, Place: step.To, Facts: syncdecide.Facts{ID: "made"}, Wrote: 6}
			require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&seen}}, nil))
			require.NoError(t, d.NoteStep(t.Context(), step, noteOf(step, &syncdecide.Facts{ID: "made"}, 7)))

			step.Before.Begun = noteOf(step, &syncdecide.Facts{ID: "made"}, 7)
			d.observe(fileThere("made", "", "f"), fileThere("other", "", "other"))
			require.NoError(t, d.NoteStep(t.Context(), step, nil))
			taken := d.item(7)
			assert.Equal(t, before, taken.Sides[syncdecide.OneDrive])
			assert.Equal(t, item.Sides[syncdecide.Here], taken.Sides[syncdecide.Here])
			assert.Equal(t, before.Presence == syncdecide.None, taken.Agreed == nil)
			listed := func() (ids string) {
				require.NoError(t, d.db.QueryRowContext(t.Context(),
					`SELECT group_concat(item_id) FROM (SELECT item_id FROM remote_tree ORDER BY item_id)`).Scan(&ids))
				return ids
			}
			assert.Equal(t, "other", listed())
			d.observe(fileThere("made", "", "f"))
			assert.Equal(t, "other", listed(), "OneDrive gave this answer before the file was removed")
			d.observe(syncdomain.ObservedItem{ItemID: "made", IsDeleted: true})
			d.observe(fileThere("made", "", "f"))
			assert.Equal(t, "made,other", listed(), "it was restored")
		})
	}
}

// Validates: R-2.8.6
//
// An upload that OneDrive refused before it made anything has nothing to take out
// of what was last seen there.
func TestStoreItems_AMakeThatMadeNothingTakesNothingOutOfTheTree(t *testing.T) {
	t.Parallel()

	d := newItemDrive(t, 1)
	item := syncdecide.Item{Key: 7, Type: syncdomain.ItemTypeFile}
	item.Sides[syncdecide.Here] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "f"}, Version: 2, Facts: syncdecide.Facts{Hash: "h"}}
	require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))
	d.observe(fileThere("one", "", "one"), fileThere("two", "", "two"))
	step := &syncdecide.Step{Kind: syncdecide.Make, Item: 7, Type: item.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Name: "f"}, Version: 2}
	step.Before.Begun = noteOf(step, &syncdecide.Facts{}, 5)
	require.NoError(t, d.NoteStep(t.Context(), step, step.Before.Begun))

	require.NoError(t, d.NoteStep(t.Context(), step, nil))

	var known int
	require.NoError(t, d.db.QueryRowContext(t.Context(), `SELECT count(*) FROM remote_tree`).Scan(&known))
	assert.Equal(t, 2, known)
}

// Validates: R-2.8.6
//
// A look made while a file goes up can end with the folder it goes into forgotten.
// A note of that step would name a folder that no item is, and every look would
// fail on it: the step is stale instead.
func TestStoreItems_ANoteOfAStepIntoAForgottenFolderIsRefused(t *testing.T) {
	t.Parallel()

	d := newItemDrive(t, 1)
	folder := syncdecide.Item{Key: 6, Type: syncdomain.ItemTypeFolder}
	folder.Sides[syncdecide.OneDrive] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "d"}, Facts: syncdecide.Facts{ID: "d"}}
	item := syncdecide.Item{Key: 7, Type: syncdomain.ItemTypeFile}
	item.Sides[syncdecide.Here] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "f"}, Version: 2, Facts: syncdecide.Facts{Hash: "h"}}
	require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&folder, &item}}, nil))
	step := &syncdecide.Step{
		Kind: syncdecide.Make, Item: 7, Type: item.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Parent: 6, Name: "f"}, Version: 2,
	}
	require.NoError(t, d.NoteStep(t.Context(), step, noteOf(step, &syncdecide.Facts{}, 5)))
	require.NotNil(t, d.item(7).Sides[syncdecide.OneDrive].Begun)

	require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}, Removed: []syncdecide.Key{6}}, nil))
	require.ErrorIs(t, d.NoteStep(t.Context(), step, noteOf(step, &syncdecide.Facts{ID: "made"}, 6)), syncdomain.ErrStepPreconditionChanged)
	assert.Nil(t, d.item(7).Sides[syncdecide.OneDrive].Begun)
}

// A file that a cut move left under two names loses both to the step that puts
// it elsewhere, and what is recorded of this side loses them too.
//
// Validates: R-2.12.9
func TestStoreItems_AStepTakesBothNamesOfAHalfMovedFileOutOfTheRecord(t *testing.T) {
	t.Parallel()
	for _, kind := range []syncdecide.StepKind{syncdecide.Move, syncdecide.Delete} {
		d := newItemDrive(t, 1)
		item := syncdecide.Item{Key: 7, Type: syncdomain.ItemTypeFile}
		held := syncdecide.Held{
			Presence: syncdecide.Has, Place: syncdecide.Place{Name: "old"}, Version: 1, Facts: syncdecide.Facts{Hash: "h"},
			Begun: &syncdecide.Begun{Kind: syncdecide.Move, To: syncdecide.Place{Name: "second"}, Version: 1, At: 5},
		}
		item.Sides[syncdecide.Here] = held
		require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))
		d.inTx(func(tx sqlTxRunner) error {
			return errors.Join(insertPath("old")(t.Context(), tx), insertPath("second")(t.Context(), tx), insertPath("other")(t.Context(), tx))
		})

		step := &syncdecide.Step{Kind: kind, Item: 7, Type: item.Type, Side: syncdecide.Here, Version: 1, Before: held}
		want := []string{"other"}
		if kind == syncdecide.Move {
			step.To = syncdecide.Place{Name: "new"}
			want = []string{"new", "other"}
		}
		require.NoError(t, d.CommitStep(t.Context(), &StepCommit{Step: step, Result: &syncdecide.Result{Version: 1, At: 6, Facts: held.Facts}}))

		var paths []string
		for _, row := range d.rowsHere() {
			paths = append(paths, row.Path)
		}
		assert.ElementsMatch(t, want, paths, kind)
	}
}

// A look made while a file is written can see it renamed on the side it is written on. The write leaves it
// there, and what is recorded of that side says so, not the name that the write began with.
//
// Validates: R-2.8.6
func TestStoreItems_AWriteLeavesAFileWhereALookHasSeenItSince(t *testing.T) {
	t.Parallel()
	for _, side := range []syncdecide.Side{syncdecide.Here, syncdecide.OneDrive} {
		d := newItemDrive(t, 1)
		held := syncdecide.Held{
			Presence: syncdecide.Has, Place: syncdecide.Place{Name: "old"}, Version: 1, Facts: syncdecide.Facts{ID: "f", Hash: "h"},
		}
		item := syncdecide.Item{Key: 7, Type: syncdomain.ItemTypeFile, Sides: [2]syncdecide.Held{held, held}}
		step := &syncdecide.Step{
			Kind: syncdecide.Write, Item: 7, Type: item.Type, Side: side, Before: held, Source: held, To: held.Place, Version: 2,
		}
		item.Sides[side].Place.Name = "renamed"
		require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))

		written := syncdecide.Facts{ID: "f", Hash: "h2"}
		require.NoError(t, d.CommitStep(t.Context(), &StepCommit{Step: step, Result: &syncdecide.Result{Version: 2, At: 6, Facts: written}}))

		require.Equal(t, "renamed", d.item(7).Sides[side].Place.Name)
		var names []string
		for _, row := range d.rowsHere() {
			names = append(names, row.Path)
		}
		for _, row := range d.rowsThere() {
			names = append(names, row.Path)
		}
		assert.Equal(t, []string{"renamed"}, names, "on side %d", side)
	}
}

// A file that was set aside went from the side while it had its temporary name. Made there again, it is
// where the step put it, and the name it had meanwhile is no longer its own.
//
// Validates: R-2.3.1
func TestStoreItems_AFileMadeAgainHasNoTemporaryName(t *testing.T) {
	t.Parallel()
	for _, side := range []syncdecide.Side{syncdecide.Here, syncdecide.OneDrive} {
		d := newItemDrive(t, 1)
		held := syncdecide.Held{
			Presence: syncdecide.Has, Place: syncdecide.Place{Name: "f"}, Version: 1, Facts: syncdecide.Facts{ID: "f", Hash: "h"},
		}
		gone := held
		gone.Presence, gone.Aside = syncdecide.Gone, ".swap-7-f"
		item := syncdecide.Item{Key: 7, Type: syncdomain.ItemTypeFile, Sides: [2]syncdecide.Held{held, held}}
		item.Sides[side] = gone
		require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))
		step := &syncdecide.Step{
			Kind: syncdecide.Make, Item: 7, Type: item.Type, Side: side, Before: gone, Source: held, To: held.Place, Version: 1,
		}

		require.NoError(t, d.CommitStep(t.Context(), &StepCommit{Step: step, Result: &syncdecide.Result{Version: 1, At: 6, Facts: held.Facts}}))

		made := d.item(7).Sides[side]
		assert.Equal(t, step.To, made.On(), "on side %d", side)
		names := make([]string, 0, 1)
		for _, row := range d.rowsHere() {
			names = append(names, row.Path)
		}
		for _, row := range d.rowsThere() {
			names = append(names, row.Path)
		}
		assert.Equal(t, []string{"f"}, names, "on side %d", side)
	}
}

// A row that cannot be read back is no file that is gone: the look ends with an
// error that names what it read, and nothing is decided from the rest.
//
// Validates: R-2.2, R-2.5.8
func TestStoreItems_ARowThatCannotBeReadEndsTheLook(t *testing.T) {
	t.Parallel()
	for _, damage := range []string{
		`UPDATE remote_tree SET size = 'five' WHERE item_id = 'f'`,
		`UPDATE local_state SET size = 'five' WHERE path = 'dir/f'`,
		`UPDATE items SET r_size = 'five' WHERE r_id = 'f'`,
		`UPDATE items SET l_begun = 'no note' WHERE r_id = 'f'`,
	} {
		d := newItemDrive(t, 1)
		d.observe(folderThere("dir", "", "dir"), fileThere("f", "dir", "f"))
		for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
		}
		_, err := d.db.ExecContext(t.Context(), damage)
		require.NoError(t, err, damage)
		_, _, err = d.ReadLook(t.Context(), &LookOptions{Began: d.tick()})
		assert.Error(t, err, damage)
	}
}

// What is in a folder is where the folder is: one row says that it moved.
//
// Validates: R-2.17.2
func TestStoreItems_WhatIsInAFolderFollowsItsMove(t *testing.T) {
	t.Parallel()
	d := newItemDrive(t, 1)
	settle := func() {
		for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
		}
	}
	d.observe(folderThere("dir", "", "dir"), fileThere("f", "dir", "f"))
	settle()
	before, err := d.SyncedByID(t.Context(), "f")
	require.NoError(t, err)
	require.NotNil(t, before)
	assert.Equal(t, "dir/f", before.Path)

	d.observe(folderThere("dir", "", "moved"), folderThere("new", "", "new"))
	settle()

	after, err := d.SyncedByID(t.Context(), "f")
	require.NoError(t, err)
	require.NotNil(t, after)
	assert.Equal(t, "moved/f", after.Path)
	old, err := d.SyncedAt(t.Context(), "dir/f")
	require.NoError(t, err)
	assert.Nil(t, old)
	made, err := d.SyncedAt(t.Context(), "new")
	require.NoError(t, err)
	assert.NotNil(t, made)
}

// Every field of an item has a value of its own, so one that is not written,
// or read back as another, shows.
//
// Validates: R-2.2, R-2.5.2, R-6.7.17
func TestStoreItems_AnItemReadsBackAsItWasSaved(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "items.db")
	d := &itemDrive{SyncStore: openStoreAt(t, path), t: t}
	folder := syncdecide.Item{
		Key: 1, Type: syncdomain.ItemTypeFolder,
		Agreed: &syncdecide.Agreement{Place: syncdecide.Place{Name: "d"}},
		Sides: [2]syncdecide.Held{
			{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "d"}},
			{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "d"}, Facts: syncdecide.Facts{ID: "folder"}},
		},
	}
	saved := syncdecide.Item{
		Key: 2, Type: syncdomain.ItemTypeFile,
		Agreed: &syncdecide.Agreement{Place: syncdecide.Place{Parent: 1, Name: "agreed"}, Version: 3},
		Sides: [2]syncdecide.Held{{
			Presence: syncdecide.Has, Place: syncdecide.Place{Parent: 1, Name: "here"}, Version: 3, Aside: "aside here", Wrote: 5,
			Away: syncdomain.Sighting{Path: "a/b", In: []synctree.FileIdentity{{Device: 1, Inode: 1<<63 + 5, BirthTime: 7}}},
			Facts: syncdecide.Facts{
				Hash: "hash here", Size: 6, ModTime: 7, ChangeTime: 8, HasIdentity: true,
				Identity: synctree.FileIdentity{Device: 9, Inode: 10, BirthTime: 11},
			},
			Begun: &syncdecide.Begun{
				Kind: syncdecide.Move, To: syncdecide.Place{Parent: 1, Name: "to here"}, Version: 12, Facts: syncdecide.Facts{Hash: "begun"}, At: 13,
			},
		}, {
			Presence: syncdecide.Has, Place: syncdecide.Place{Parent: 1, Name: "there"}, Version: 3, Aside: "aside there", Wrote: 15,
			Facts: syncdecide.Facts{ID: "id", ETag: "tag", SizeUnknown: true, ModTime: 16},
			Begun: &syncdecide.Begun{Kind: syncdecide.Write, To: syncdecide.Place{Name: "to there"}, Version: 17, Facts: syncdecide.Facts{ID: "made"}, At: 18},
		}},
	}
	empty := syncdecide.Item{
		Key: 3, Type: syncdomain.ItemTypeFile, Agreed: &syncdecide.Agreement{Place: syncdecide.Place{Name: "empty"}, Version: 1},
		Sides: [2]syncdecide.Held{
			{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "empty"}, Version: 1},
			{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "empty"}, Version: 1, Facts: syncdecide.Facts{ID: "none"}},
		},
	}
	require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&folder, &saved, &empty}}, nil))
	require.NoError(t, d.Close(t.Context()))

	d.SyncStore = openStoreAt(t, path)
	assert.Equal(t, folder, d.item(1))
	assert.Equal(t, saved, d.item(2))
	assert.Equal(t, empty, d.item(3))

	synced, err := syncfixture.SyncedOf(t.Context(), d.SyncStore)
	require.NoError(t, err)
	file, found := synced.GetByPath("d/agreed")
	require.True(t, found, "it is synced where both sides agreed")
	assert.Equal(t, "id", file.ItemID)
	assert.Equal(t, "hash here", file.LocalHash)
	assert.Empty(t, file.RemoteHash, "OneDrive gave no hash")
	assert.Equal(t, int64(11), file.LocalBirthTime)
	none, found := synced.GetByPath("empty")
	require.True(t, found)
	assert.True(t, none.LocalSizeKnown, "zero bytes is a known size")
	assert.Zero(t, none.LocalSize)
}

// A statement that fails, and a commit that fails, leave the store without the
// change. The change is made once the fault is gone.
//
// Validates: R-6.5.1, R-6.5.2
func TestStoreItems_AFailedCommitChangesNothing(t *testing.T) {
	t.Parallel()

	registerFaultDriver(t)
	path := filepath.Join(t.TempDir(), "items.db")
	store, err := OpenSyncStoreForTest(t.Context(), path, slog.New(slog.DiscardHandler), true, nil, Hooks{
		SkipFsync: true, Driver: syncfixture.FaultDriverName,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.Close(context.WithoutCancel(t.Context()))) })
	fault := syncfixture.FaultForPath(path)
	d := &itemDrive{SyncStore: store, t: t}
	ctx := t.Context()

	held := syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "a"}, Version: 1, Facts: syncdecide.Facts{ID: "id", Hash: "h"}}
	item := syncdecide.Item{Key: 1, Type: syncdomain.ItemTypeFile, Agreed: &syncdecide.Agreement{Place: held.Place, Version: 1}}
	item.Sides = [2]syncdecide.Held{held, held}
	step := &syncdecide.Step{
		Kind: syncdecide.Move, Item: 1, Type: item.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Name: "b"}, Version: 1, Before: held,
	}
	moved := item
	moved.Agreed = &syncdecide.Agreement{Place: step.To, Version: 1}
	moved.Sides[syncdecide.Here].Place = step.To
	for _, change := range []struct {
		name string
		do   func() error
		// paths are what is synced afterwards.
		paths []string
	}{
		{"a decision", func() error {
			return store.SaveDecision(ctx, &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil)
		}, []string{"a"}},
		{"what both sides agree on since", func() error {
			return store.SaveDecision(ctx, &syncdecide.Decision{Items: []*syncdecide.Item{&moved}}, nil)
		}, []string{"b"}},
		{"the note of a step", func() error { return store.NoteStep(ctx, step, noteOf(step, &held.Facts, 2)) }, []string{"b"}},
		{"a step", func() error {
			return store.CommitStep(ctx, &StepCommit{
				Step: step, Result: &syncdecide.Result{Facts: held.Facts, Version: 1, At: 3},
			})
		}, []string{"b"}},
	} {
		before, err := syncfixture.SyncedOf(ctx, store)
		require.NoError(t, err)
		was := syncedPaths(before)
		rows := d.allItems()
		write := "INTO items"
		if change.name == "the note of a step" {
			write = "UPDATE items"
		}
		for _, at := range []string{write, syncfixture.FaultCommit} {
			fault.Arm(at, syncfixture.ErrInjectedFault)
			require.ErrorIs(t, change.do(), syncfixture.ErrInjectedFault, "%s: %s", change.name, at)
			assert.Equal(t, rows, d.allItems(), "%s: nothing is written after a failed %s", change.name, at)
			still, loadErr := syncfixture.SyncedOf(ctx, store)
			require.NoError(t, loadErr)
			assert.Equal(t, was, syncedPaths(still), "%s: %s", change.name, at)
		}
		require.NoError(t, change.do(), change.name)
		after, err := syncfixture.SyncedOf(ctx, store)
		require.NoError(t, err)
		assert.Equal(t, change.paths, syncedPaths(after), change.name)
		assert.NotEqual(t, rows, d.allItems(), change.name)
	}
}

func syncedPaths(synced *syncfixture.SyncedSnapshot) (paths []string) {
	synced.ForEachPath(func(path string, _ syncdomain.SyncedEntry) { paths = append(paths, path) })
	slices.Sort(paths)

	return paths
}

func everyItemTx(ctx context.Context, tx sqlTxRunner) ([]syncdecide.Item, error) {
	return queryItemsTx(ctx, tx, `1 ORDER BY key`)
}

func (d *itemDrive) allItems() (items []syncdecide.Item) {
	d.t.Helper()
	d.inTx(func(tx sqlTxRunner) (err error) {
		items, err = everyItemTx(d.t.Context(), tx)

		return err
	})

	return items
}

// Validates: R-2.12.6, R-5.6.15
//
// A read by name that finds nothing says nothing of any other item, and one
// that finds a second item of a name reports the two.
func TestStoreItems_DirectReadsAreRecordedForWhatTheyNamed(t *testing.T) {
	t.Parallel()

	store := openStoreAt(t, filepath.Join(t.TempDir(), "state.db"))
	ctx, drive := t.Context(), driveid.New(syncfixture.TestDriveID)
	require.NoError(t, commitObservation(ctx, store, []syncdomain.ObservedItem{
		{ItemID: "a", ParentID: "", Name: "a.txt", ItemType: syncdomain.ItemTypeFile, Size: 1},
	}, "link", drive))

	_, err := store.SaveAnswers(ctx, map[syncdecide.Read]*syncdecide.Entry{{Name: "b.txt"}: nil})
	require.NoError(t, err)
	rows, err := store.ListRemoteStateForTest(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 1)

	_, err = store.SaveAnswers(ctx, map[syncdecide.Read]*syncdecide.Entry{
		{Ref: "twin"}: {Ref: "twin", Name: "a.txt", Type: syncdomain.ItemTypeFile, Facts: syncdecide.Facts{ID: "twin", Size: 2}},
	})
	require.NoError(t, err)
	issues, err := store.ListObservationIssues(ctx)
	require.NoError(t, err)
	require.Len(t, issues, 1)
	require.Equal(t, syncdomain.IssueRemoteNameTwin, issues[0].IssueType)
}

// Validates: R-2.4.12
//
// A delete that OneDrive reports is no silence of a listing. It ends the time in
// which the item may only be late, also when sync had just begun to write it.
func TestStoreItems_AReportedDeleteEndsTheTimeOfAWrite(t *testing.T) {
	t.Parallel()

	d := newItemDrive(t, 1)
	d.observe(fileThere("a", "root", "a"), fileThere("b", "root", "b"))
	d.syncOnce(&LookOptions{Began: d.tick()})
	d.inTx(func(tx sqlTxRunner) error {
		_, err := tx.ExecContext(t.Context(), `UPDATE items SET r_wrote = 7, r_begun = '{"Kind":"write","At":8}'`)

		return err //nolint:wrapcheck // a test
	})
	gone := fileThere("a", "root", "a")
	gone.IsDeleted = true
	d.observe(gone)
	for _, item := range d.allItems() {
		held, want := &item.Sides[syncdecide.OneDrive], []int64{7, 8}
		if held.Facts.ID == "a" {
			want = []int64{0, 0}
		}
		assert.Equal(t, want, []int64{held.Wrote, held.Begun.At}, held.Facts.ID)
	}
}

// Validates: R-2.10.33, R-5.6.13
//
// The retry of an item goes where the item goes. The prune gives back the key
// as it was, so that an upload session opened for the old path ends.
func TestStoreItems_ARetryRowFollowsItsItem(t *testing.T) {
	t.Parallel()

	d, ctx := newItemDrive(t, 1), t.Context()
	key := func(item int64, path string) RetryWork {
		return RetryWorkForTest(item, "make on OneDrive", path, "")
	}
	fail := func(work RetryWork) *RetryWorkRow {
		row, err := d.RecordRetryWorkFailure(ctx, &RetryWorkFailure{Work: work}, func(int) time.Duration { return time.Minute })
		require.NoError(t, err)

		return row
	}
	fail(key(1, "a"))
	fail(key(2, "b"))
	fail(key(3, "c"))
	pruned, err := d.PruneRetryWorkToPlan(ctx, []RetryWork{key(1, "b"), key(3, "c")})
	require.NoError(t, err)
	assert.ElementsMatch(t, []RetryWork{key(1, "a"), key(2, "b")}, pruned)

	assert.Equal(t, 2, fail(key(1, "e")).AttemptCount, "wherever it is")
	rows, err := d.ListRetryWork(ctx)
	require.NoError(t, err)
	require.Len(t, rows, 2)
	assert.Equal(t, key(3, "c"), rows[0].RetryWork)
	assert.Equal(t, key(1, "e"), rows[1].RetryWork)
}

// Validates: R-6.2.17
func TestStoreItems_AHeldDeleteNamesItsItem(t *testing.T) {
	t.Parallel()

	d, ctx := newItemDrive(t, 1), t.Context()
	held := []syncdomain.HeldDelete{{
		ItemID: "f-id",
		Path:   "f", Side: syncdomain.DeleteSafetySideRemote, Reason: syncdomain.DeleteSafetyReasonTooMany, ItemType: syncdomain.ItemTypeFile,
	}}
	require.NoError(t, d.ReplaceHeldDeletes(ctx, held))
	got, err := d.ListHeldDeletes(ctx)
	require.NoError(t, err)
	assert.Equal(t, held, got)
	held[0].ItemID = ""
	require.Error(t, d.ReplaceHeldDeletes(ctx, held), "a delete of no item cannot be confirmed")
}

// Validates: R-6.5.1
//
// The statements steps use are kept from their first use. One that fails
// after that leaves nothing of the step and is no obstacle to the next try.
func TestStoreItems_APreparedStatementThatFailsLeavesNothing(t *testing.T) {
	t.Parallel()

	registerFaultDriver(t)
	path := filepath.Join(t.TempDir(), "items.db")
	store, err := OpenSyncStoreForTest(t.Context(), path, slog.New(slog.DiscardHandler), true, nil, Hooks{
		SkipFsync: true, Driver: syncfixture.FaultDriverName,
	})
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, store.Close(context.WithoutCancel(t.Context()))) })
	d, fault := &itemDrive{SyncStore: store, t: t}, syncfixture.FaultForPath(path)
	item := syncdecide.Item{Key: 1, Type: syncdomain.ItemTypeFile}
	item.Sides[syncdecide.Here] = syncdecide.Held{Presence: syncdecide.Has, Place: syncdecide.Place{Name: "a"}, Version: 1}
	require.NoError(t, store.SaveDecision(t.Context(), &syncdecide.Decision{Items: []*syncdecide.Item{&item}}, nil))
	note := func(at int64) error {
		step := &syncdecide.Step{Kind: syncdecide.Make, Item: 1, Type: item.Type, Side: syncdecide.OneDrive, To: syncdecide.Place{Name: "a"}, Version: 1}

		return store.NoteStep(t.Context(), step, noteOf(step, &syncdecide.Facts{}, at))
	}
	require.NoError(t, note(1))
	was := d.allItems()

	fault.Arm("UPDATE items", syncfixture.ErrInjectedFault)
	require.ErrorIs(t, note(2), syncfixture.ErrInjectedFault)
	assert.Equal(t, was, d.allItems())
	require.NoError(t, note(3))
	assert.NotEqual(t, was, d.allItems())
}

// An item that a look missed, and that is back just as it was, is not settled:
// what the store remembers of the look that missed it must go, or the next time
// it goes missing it is taken for deleted at once.
//
// Validates: R-2.4.12
func TestStoreByItem_WhatWasMissedIsNotSettled(t *testing.T) {
	t.Parallel()

	for _, mark := range []string{
		`UPDATE items SET l_unseen = 1 WHERE item_type = 'file'`, `UPDATE items SET r_unseen = 1 WHERE item_type = 'file'`,
	} {
		d := newItemDrive(t, 1)
		d.observe(folderThere("dir", "", "dir"), fileThere("file", "dir", "file"))
		for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
		}
		_, err := d.db.ExecContext(t.Context(), mark)
		require.NoError(t, err)
		require.Zero(t, d.syncOnce(&LookOptions{Began: d.tick()}))
		var marked int
		require.NoError(t, d.db.QueryRowContext(t.Context(),
			`SELECT count(*) FROM items WHERE l_unseen + r_unseen > 0`).Scan(&marked))
		assert.Zero(t, marked, mark)
	}
}

// noteOf is the note a worker writes of step at that time, with what it knows
// of what the step leaves.
func noteOf(step *syncdecide.Step, known *syncdecide.Facts, at int64) *syncdecide.Begun {
	return &syncdecide.Begun{Kind: step.Kind, To: step.To, Version: step.Version, Facts: *known, At: at}
}

// Validates: R-2.4.12, R-6.1.1
//
// What the listing shows just as remembered is in the look all the same when a
// direct read said something about it, and when the file here is another one.
func TestReadLook_WhatElseIsNotSettled(t *testing.T) {
	t.Parallel()

	for name, unsettle := range map[string]func(d *itemDrive, o *LookOptions){
		"a direct read found it gone": func(_ *itemDrive, o *LookOptions) {
			o.Answers = map[syncdecide.Read]*syncdecide.Entry{{Ref: "file"}: nil}
		},
		"a direct read by name found it": func(_ *itemDrive, o *LookOptions) {
			o.Answers = map[syncdecide.Read]*syncdecide.Entry{{Name: "new"}: {Ref: "file", Name: "new", Type: syncdomain.ItemTypeFile}}
		},
		"another file with the same content and times": func(d *itemDrive, _ *LookOptions) {
			_, err := d.db.ExecContext(d.t.Context(), `UPDATE local_state SET local_inode = local_inode + 100 WHERE path = 'dir/file'`)
			require.NoError(d.t, err)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newItemDrive(t, 1)
			d.observe(folderThere("dir", "", "dir"), fileThere("file", "dir", "file"))
			for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
			}
			o := &LookOptions{Began: d.tick()}
			known, _, err := d.ReadLook(t.Context(), o)
			require.NoError(t, err)
			require.Empty(t, known.Items, "all is settled")

			unsettle(d, o)
			known, _, err = d.ReadLook(t.Context(), o)
			require.NoError(t, err)
			assert.True(t, slices.ContainsFunc(known.Items, func(x syncdecide.Item) bool {
				return x.Sides[syncdecide.OneDrive].Facts.ID == "file"
			}))
		})
	}
}

func unreadableFolders(paths ...string) (folders []syncdomain.UnreadFolder) {
	for _, path := range paths {
		folders = append(folders, syncdomain.UnreadFolder{Path: path, Reason: syncdomain.IssueLocalReadDenied})
	}

	return folders
}

// Validates: R-2.4.12
//
// Since when a folder is unread is kept for that folder alone, where it was: what went missing at
// the look that another one came, or that it moved, may be in there.
func TestUnreadFoldersTx_ADateIsOfOneFolderAtOnePlace(t *testing.T) {
	t.Parallel()

	numbered := syncdomain.UnreadFolder{
		Path: "x", Reason: syncdomain.IssueLocalReadDenied, Is: synctree.FileIdentity{Device: 1, Inode: 1<<63 + 2, BirthTime: 3},
	}
	unnumbered := syncdomain.UnreadFolder{Path: "x", Reason: syncdomain.IssueLocalMountBoundary}
	for name, tc := range map[string]struct {
		was    syncdomain.UnreadFolder
		change func(f *syncdomain.UnreadFolder)
		isNew  bool
	}{
		"unchanged":                         {was: numbered, change: func(*syncdomain.UnreadFolder) {}},
		"the disk has another number":       {was: numbered, change: func(f *syncdomain.UnreadFolder) { f.Is.Device = 9 }},
		"moved":                             {was: numbered, change: func(f *syncdomain.UnreadFolder) { f.Path = "y" }, isNew: true},
		"another folder":                    {was: numbered, change: func(f *syncdomain.UnreadFolder) { f.Is.Inode = 9 }, isNew: true},
		"a new one with its number":         {was: numbered, change: func(f *syncdomain.UnreadFolder) { f.Is.BirthTime = 9 }, isNew: true},
		"nothing tells which, unchanged":    {was: unnumbered, change: func(*syncdomain.UnreadFolder) {}},
		"nothing tells which, another path": {was: unnumbered, change: func(f *syncdomain.UnreadFolder) { f.Path = "y" }, isNew: true},
		"nothing tells which, other reason": {
			was: unnumbered, change: func(f *syncdomain.UnreadFolder) { f.Reason = syncdomain.IssueLocalMountMissing }, isNew: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := newItemDrive(t, 1)
			now := tc.was
			tc.change(&now)
			_, look, err := d.ReadLook(t.Context(), &LookOptions{NotRead: []syncdomain.UnreadFolder{tc.was}})
			require.NoError(t, err)
			require.Equal(t, look[syncdecide.Here].Began, look[syncdecide.Here].Unread, "it is unread from this look on")
			require.NoError(t, d.SaveDecision(t.Context(), &syncdecide.Decision{}, []syncdomain.UnreadFolder{tc.was}))

			_, look, err = d.ReadLook(t.Context(), &LookOptions{NotRead: []syncdomain.UnreadFolder{now}})

			require.NoError(t, err)
			assert.Equal(t, tc.isNew, look[syncdecide.Here].Unread == look[syncdecide.Here].Began)
		})
	}
}

// Validates: R-2.4.12
//
// What the scan can say nothing of is not gone, and what else is missing is. The next look
// that lacks it too deletes it, and is the first that says since when it is missing: when a
// folder cannot be read any more by then, it may be in there.
func TestReadLook_WhatAScanCannotSayIsNotGone(t *testing.T) {
	t.Parallel()

	for name, unreadable := range map[string]bool{"all can be read": false, "a folder cannot be read any more": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			d := newItemDrive(t, 1)
			d.observe(folderThere("dir", "", "dir"), fileThere("moves", "dir", "moves"), fileThere("gone", "dir", "gone"),
				folderThere("one", "", "one"), folderThere("two", "", "two"))
			for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
			}
			exec := func(query string) {
				_, err := d.db.ExecContext(t.Context(), query)
				require.NoError(t, err)
			}
			assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick(), NotRead: unreadableFolders("one")}))

			exec(`DELETE FROM local_state WHERE path IN ('dir/moves', 'dir/gone')`)
			unsure := map[string]bool{"moves": true}
			assert.Equal(t, 1, d.syncOnce(&LookOptions{Began: d.tick(), Unsure: unsure}), "the other file is gone")
			assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick(), Unsure: unsure}))

			last, want := &LookOptions{Began: d.tick()}, 1
			if unreadable {
				last.NotRead, want = unreadableFolders("two"), 0
			}
			assert.Equal(t, want, d.syncOnce(last))
		})
	}
}

// Validates: R-2.4.12
//
// The numbers of looks begin anew once everything can be read. An item that was missing before
// that, and that the scan then cannot say anything of, is not gone when a folder that it may be
// in goes out of sight next.
func TestReadLook_SinceWhenAnItemIsMissingBeginsAnewOnceAllCanBeRead(t *testing.T) {
	t.Parallel()

	d := newItemDrive(t, 1)
	d.observe(fileThere("moves", "", "moves"), folderThere("one", "", "one"), folderThere("two", "", "two"))
	for d.syncOnce(&LookOptions{Began: d.tick()}) > 0 {
	}
	assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick(), NotRead: unreadableFolders("one")}))
	_, err := d.db.ExecContext(t.Context(), `DELETE FROM local_state WHERE path = 'moves'`)
	require.NoError(t, err)
	assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick(), NotRead: unreadableFolders("one", "two")}))
	assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick(), Unsure: map[string]bool{"moves": true}}))
	assert.Zero(t, d.syncOnce(&LookOptions{Began: d.tick(), NotRead: unreadableFolders("one")}), "it may be in that folder")
	assert.Equal(t, 1, d.syncOnce(&LookOptions{Began: d.tick()}))
}

// An item can have two steps of one kind on a side, a move out of the way and
// the move to its place: the retry row names the one that comes first.
//
// Validates: R-2.10.33
func TestPruneRetryWork_TheFirstStepOfAKeyNamesTheRow(t *testing.T) {
	t.Parallel()

	store := newTestStore(t)
	work := func(path, from string) RetryWork {
		return RetryWorkForTest(1, "move here", path, from)
	}
	_, err := store.RecordRetryWorkFailure(t.Context(), &RetryWorkFailure{Work: work("old", "a")}, func(int) time.Duration { return time.Minute })
	require.NoError(t, err)

	_, err = store.PruneRetryWorkToPlan(t.Context(), []RetryWork{work("aside", "a"), work("b", "aside")})
	require.NoError(t, err)

	rows, err := store.ListRetryWork(t.Context())
	require.NoError(t, err)
	require.Len(t, rows, 1)
	assert.Equal(t, "aside", rows[0].Path)
}
