package syncstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	slashpath "path"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// LookOptions say how the store reads a look.
type LookOptions struct {
	// Began is when OneDrive's listing began.
	Began int64
	// Now is when the look is made.
	Now int64
	// Answers are the direct reads of OneDrive made for this look so far.
	Answers map[syncdecide.Read]*syncdecide.Entry
	// Filter says which paths sync looks at.
	Filter syncdomain.ContentFilter
	// Protected are the names here that are kept for shared folders, by path.
	Protected map[string]ProtectedPath
	// Shortcuts are those on OneDrive of the shared folders. The listing in the
	// store has none of them.
	Shortcuts []LookShortcut
	// NotRead are the folders here that the scan did not look into, and those that this look found
	// another folder in front of so far (Seen.OutOfSight, syncdomain.IssueLocalMountMissing).
	NotRead []syncdomain.UnreadFolder
	// IsUnsettled, Lost and Unsure are what the scan cannot say anything of (syncdecide.Listing).
	IsUnsettled bool
	Lost        []synctree.FileIdentity
	Unsure      map[string]bool
	// Away is where items stand that cannot go up from there (syncdecide.Listing), by the
	// numbers of SyncedEntry.Item.
	Away map[int64]syncdomain.Sighting
	// SharedGone is whether a shared folder's folder is gone from the synced folder (syncdecide.Listing).
	SharedGone bool
}

// ProtectedPath is what a name here is kept for.
type ProtectedPath struct {
	// There says that a shared folder's folder is there, and Stays that the
	// folder it is in is not deleted for it. Fixed says that this drive's sync does
	// not move it from there.
	There, Stays, Fixed bool
}

// LookShortcut is a shared folder's shortcut: its ID, and its name in the folder
// with the ID In, which is not deleted while it is there.
type LookShortcut struct{ ID, In, Name string }

// ListingLag is how far OneDrive's listing can be behind the item itself
// (docs/reference/graph-api-quirks.md, Delta Endpoint Consistency Lag): a
// listing that contradicts what sync did up to this long before is asked about.
const ListingLag = 2 * time.Minute

// The settled items are those both sides hold as agreed, with nothing left to
// remember of a look that missed them. They are found inside the database, so a
// look costs memory for what changed and not for the drive.
// A folder's times, size and tag follow what is in it, so they unsettle nothing.
const (
	// sqlMakeLookTables makes the tables a look fills. They stay with the connection:
	// each time a table is made or goes, SQLite reads every statement anew.
	sqlMakeLookTables = `CREATE TEMP TABLE IF NOT EXISTS settled (key INTEGER PRIMARY KEY, parent INTEGER NOT NULL, path TEXT NOT NULL UNIQUE,
			rid TEXT NOT NULL UNIQUE, item_type TEXT NOT NULL);
		CREATE INDEX IF NOT EXISTS temp.idx_settled_parent ON settled(parent);
		CREATE TEMP TABLE IF NOT EXISTS answered (rid TEXT PRIMARY KEY);
		CREATE TEMP TABLE IF NOT EXISTS named (path TEXT PRIMARY KEY);
		CREATE TEMP TABLE IF NOT EXISTS around (key INTEGER PRIMARY KEY);
		CREATE TEMP TABLE IF NOT EXISTS apart (rid TEXT PRIMARY KEY);`
	sqlFindSettled = `INSERT INTO settled
		WITH RECURSIVE s(key, parent, path, rid, item_type) AS (
			SELECT 0, -1, '', '', 'folder'
			UNION ALL
			SELECT i.key, s.key, l.path, r.item_id, i.item_type
			FROM s
			JOIN items i ON i.agreed_parent = s.key AND i.agreed = 1
			JOIN remote_tree r ON r.item_id = i.r_id AND r.parent_id = s.rid
			JOIN local_state l ON l.path = CASE s.path WHEN '' THEN '' ELSE s.path || '/' END || i.agreed_name
			WHERE i.l_presence = 1 AND i.r_presence = 1
			  AND i.l_parent = i.agreed_parent AND i.r_parent = i.agreed_parent
			  AND i.l_name = i.agreed_name AND i.r_name = i.agreed_name AND r.name = i.agreed_name
			  AND i.l_version = i.agreed_version AND i.r_version = i.agreed_version
			  AND i.l_unseen = 0 AND i.r_unseen = 0 AND i.l_missed = 0 AND i.l_out_of_sight = 0 AND i.l_away IS NULL
			  AND i.l_aside = '' AND i.r_aside = '' AND i.l_begun IS NULL AND i.r_begun IS NULL
			  AND r.item_id NOT IN (SELECT rid FROM answered)
			  AND r.item_type = i.item_type AND l.item_type = i.item_type AND r.left_alone = 0
			  AND i.r_hash = COALESCE(r.hash, '') AND i.l_hash = COALESCE(l.hash, '')
			  AND (i.item_type = 'folder' OR i.r_etag = COALESCE(r.etag, '')
			    AND i.r_size = COALESCE(r.size, 0) AND i.r_size_unknown = (r.size IS NULL) AND i.r_mtime = COALESCE(r.mtime, 0)
			    AND i.l_size = COALESCE(l.size, 0) AND i.l_mtime = COALESCE(l.mtime, 0) AND i.l_ctime = l.ctime)
			  AND i.l_has_identity = l.local_has_identity
			  AND i.l_device = l.local_device AND i.l_inode = l.local_inode AND i.l_birth = l.local_birth_time
			  AND i.l_mount_top = l.local_mount_top AND i.l_link = l.local_link
		)
		SELECT key, parent, path, rid, item_type FROM s`
	sqlUnsettle = `WITH RECURSIVE gone(key) AS (
			SELECT ? UNION SELECT s.key FROM gone JOIN settled s ON s.parent = gone.key
		)
		DELETE FROM settled WHERE key IN (SELECT key FROM gone)`
	// sqlTakeSiblings and sqlTakeParents add what is in the folders of around, then every
	// folder above what is in around.
	sqlTakeSiblings = `INSERT OR IGNORE INTO around SELECT key FROM settled WHERE parent IN (SELECT key FROM around)`
	sqlTakeParents  = `INSERT OR IGNORE INTO around
		WITH RECURSIVE up(key) AS (
			SELECT key FROM around
			UNION
			SELECT s.parent FROM up JOIN settled s ON s.key = up.key WHERE s.parent > 0
		)
		SELECT key FROM up`
	// sqlSetApart finds what a look needs nothing of: what is in the things
	// sync leaves alone, such as every page of a notebook, and each of these
	// things itself while its folder is settled. An item that is known stays,
	// with the folders above it.
	sqlSetApart = `INSERT INTO apart
		WITH RECURSIVE inside(rid) AS (
			SELECT r.item_id FROM remote_tree a JOIN remote_tree r ON r.parent_id = a.item_id WHERE a.left_alone = 1
			UNION
			SELECT r.item_id FROM inside JOIN remote_tree r ON r.parent_id = inside.rid
		), needed(rid) AS (
			SELECT i.r_id FROM remote_tree a JOIN items i ON i.r_id = a.item_id WHERE a.left_alone = 1
			UNION
			SELECT i.r_id FROM inside JOIN items i ON i.r_id = inside.rid
			UNION
			SELECT r.parent_id FROM needed JOIN remote_tree r ON r.item_id = needed.rid
		)
		SELECT rid FROM inside WHERE rid NOT IN (SELECT rid FROM needed)
		UNION
		SELECT item_id FROM remote_tree WHERE left_alone = 1 AND parent_id IN (SELECT rid FROM settled)
			AND item_id NOT IN (SELECT rid FROM needed)`
	sqlRemoteTreeColumns = `r.item_id, r.parent_id, r.name, r.item_type, r.hash, r.size, r.mtime, r.etag, r.left_alone`
	sqlLocalColumns      = `path, item_type, hash, size, mtime, ctime, local_device, local_inode, local_birth_time, local_has_identity,
		local_mount_top, leads_back, local_link`
)

// ReadLook reads what the sides hold and what is remembered of it, leaving
// out the settled items that nothing to decide is near.
func (s *SyncStore) ReadLook(ctx context.Context, o *LookOptions) (_ syncdecide.Known, _ *syncdecide.Look, err error) {
	var known syncdecide.Known
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return known, nil, fmt.Errorf("syncstore: getting a connection for a look: %w", err)
	}
	defer func() { err = errors.Join(err, conn.Close()) }()
	if _, err = conn.ExecContext(ctx, sqlMakeLookTables); err != nil {
		return known, nil, fmt.Errorf("syncstore: making the tables of a look: %w", err)
	}
	tx, err := beginPerfReadTx(ctx, conn, s.logger)
	if err != nil {
		return known, nil, fmt.Errorf("syncstore: beginning a look: %w", err)
	}
	// What is in the temporary tables goes with the transaction, which changes nothing else.
	defer func() { err = finalizeTxRollback(err, tx, "syncstore: ending a look") }()
	issues, err := queryObservationIssueRowsWithRunner(ctx, tx)
	if err != nil {
		return known, nil, err
	}
	// What the last decision found says nothing of what is at a path now.
	issues = slices.DeleteFunc(issues, func(issue syncdomain.ObservationIssueRow) bool {
		return issue.IssueType == syncdomain.IssueLocalMountMissing || issue.IssueType == syncdomain.IssueChangeWaits
	})
	for _, folder := range o.NotRead {
		if folder.Reason == syncdomain.IssueLocalMountMissing {
			issues = append(issues, syncdomain.ObservationIssueRow{
				Path: folder.Path, IssueType: folder.Reason, ScopeKey: syncdomain.SKPermLocalRead(folder.Path),
			})
		}
	}
	l := &lookReader{
		tx: tx, options: o, issues: issues, truth: syncdomain.NewTruthAvailabilityIndex(issues).StatusForPath,
		byKey: map[syncdecide.Key]*syncdecide.Item{}, paths: [2]map[syncdecide.Key]string{{}, {}},
	}
	if err := l.read(ctx); err != nil {
		return known, nil, err
	}

	return l.known, &l.look, nil
}

type lookReader struct {
	tx      sqlTxRunner
	options *LookOptions
	issues  []syncdomain.ObservationIssueRow
	truth   func(path string) syncdomain.PathTruthStatus
	known   syncdecide.Known
	look    syncdecide.Look
	byKey   map[syncdecide.Key]*syncdecide.Item
	// paths are where each side has the items that were read.
	paths [2]map[syncdecide.Key]string
}

func (l *lookReader) read(ctx context.Context) error {
	if err := l.settle(ctx); err != nil {
		return err
	}
	unsettled, err := queryItemsTx(ctx, l.tx, `key NOT IN (SELECT key FROM settled) ORDER BY key`)
	if err != nil {
		return err
	}
	if _, err = l.tx.ExecContext(ctx, sqlSetApart); err != nil {
		return fmt.Errorf("syncstore: setting apart what sync leaves alone: %w", err)
	}
	err = l.readEntries(ctx, `NOT IN (SELECT path FROM settled)`,
		`NOT IN (SELECT rid FROM settled) AND r.item_id NOT IN (SELECT rid FROM apart)`)
	if err != nil {
		return err
	}
	err = l.surround(ctx, unsettled)
	if err != nil {
		return err
	}
	near, err := queryItemsTx(ctx, l.tx, `key IN (SELECT key FROM around) ORDER BY key`)
	if err != nil {
		return err
	}
	err = l.readEntries(ctx, `IN (SELECT path FROM settled JOIN around USING (key) WHERE key <> 0)`,
		`IN (SELECT rid FROM settled JOIN around USING (key) WHERE key <> 0
			UNION SELECT item_id FROM remote_tree WHERE left_alone = 1 AND item_id IN (SELECT rid FROM apart)
				AND parent_id IN (SELECT '' UNION SELECT rid FROM settled JOIN around USING (key)))`)
	if err != nil {
		return err
	}
	if err := l.dateHere(ctx); err != nil {
		return err
	}
	l.known.Items = slices.Concat(unsettled, near)
	if err := l.tx.QueryRowContext(ctx, `SELECT releasing FROM observation_state`).Scan(&l.known.Releasing); err != nil {
		return fmt.Errorf("syncstore: reading whether the tree here is being let go of: %w", err)
	}
	for i := range l.known.Items {
		l.byKey[l.known.Items[i].Key] = &l.known.Items[i]
	}
	l.leaveAlone()
	if err := l.keepFolders(ctx); err != nil {
		return err
	}

	return l.count(ctx)
}

// settle fills the settled table.
func (l *lookReader) settle(ctx context.Context) error {
	for read, answer := range l.options.Answers {
		ids := []string{read.Ref}
		if answer != nil {
			ids = append(ids, answer.Ref)
		}
		for _, id := range ids {
			if _, err := l.tx.ExecContext(ctx, `INSERT OR IGNORE INTO answered SELECT ? WHERE ? <> ''`, id, id); err != nil {
				return fmt.Errorf("syncstore: noting a direct read: %w", err)
			}
		}
	}
	if _, err := l.tx.ExecContext(ctx, sqlFindSettled); err != nil {
		return fmt.Errorf("syncstore: finding what is settled: %w", err)
	}
	hidden, err := collectRows(ctx, l.tx, "what is settled", `SELECT key, path, item_type FROM settled WHERE key <> 0`, nil,
		func(rows *sql.Rows) (syncdecide.Key, error) {
			var (
				key      syncdecide.Key
				path     string
				itemType syncdomain.ItemType
			)
			if err := scanRow(rows, &key, &path, &itemType); err != nil {
				return 0, err
			}
			if l.isHidden(syncdecide.Here, path, itemType) || l.isHidden(syncdecide.OneDrive, path, itemType) {
				return key, nil
			}

			return 0, nil
		})
	if err != nil {
		return err
	}
	for _, key := range hidden {
		if key == syncdecide.Root {
			continue
		}
		if _, err := l.tx.ExecContext(ctx, sqlUnsettle, key); err != nil {
			return fmt.Errorf("syncstore: taking in a hidden item: %w", err)
		}
	}

	return nil
}

// isHidden reports whether sync leaves what the side has at path alone.
func (l *lookReader) isHidden(side syncdecide.Side, path string, itemType syncdomain.ItemType) bool {
	if !l.options.Filter.Visible(path, itemType) {
		return true
	}
	truth := l.truth(path)
	if side == syncdecide.Here {
		return l.options.Protected[path].There || len(truth.Local) > 0
	}

	return len(truth.Remote) > 0
}

// readEntries adds the entries of both sides whose path, or ID, is as named.
func (l *lookReader) readEntries(ctx context.Context, paths, ids string) error {
	fromHere, fromThere := ` FROM local_state WHERE path `+paths, ` FROM remote_tree r WHERE r.item_id `+ids
	here, there := &l.look[syncdecide.Here].Entries, &l.look[syncdecide.OneDrive].Entries
	for entries, from := range map[*[]syncdecide.Entry]string{here: fromHere, there: fromThere} {
		var count int // a first sync takes in the whole drive: what grows by copying needs twice the memory
		if err := l.tx.QueryRowContext(ctx, `SELECT COUNT(*)`+from).Scan(&count); err != nil {
			return fmt.Errorf("syncstore: counting the entries of a look: %w", err)
		}
		*entries = slices.Grow(*entries, count)
	}
	if err := forEachLocalStateRow(ctx, l.tx, `SELECT `+sqlLocalColumns+fromHere, func(row *syncdomain.LocalStateRow) error {
		*here = append(*here, syncdecide.Entry{
			Ref: row.Path, Parent: parentPath(row.Path), Name: slashpath.Base(row.Path), Type: row.ItemType, Facts: localFacts(row),
			LeadsBack: row.LeadsBack,
		})

		return nil
	}); err != nil {
		return err
	}
	if err := forEachRow(ctx, l.tx, "the items on OneDrive", `SELECT `+sqlRemoteTreeColumns+fromThere, nil, func(rows *sql.Rows) error {
		entry, err := scanRemoteEntry(rows)
		*there = append(*there, entry)

		return err
	}); err != nil {
		return err
	}
	listing := &l.look[syncdecide.OneDrive]
	listing.Began, listing.Lag, listing.TakenAt = l.options.Began, int64(ListingLag), l.options.Now
	listing.Answers = l.options.Answers

	return nil
}

func scanRemoteEntry(rows *sql.Rows) (syncdecide.Entry, error) {
	var (
		e           syncdecide.Entry
		hash, etag  sql.NullString
		size, mtime sql.NullInt64
	)
	err := scanRow(rows, &e.Ref, &e.Parent, &e.Name, &e.Type, &hash, &size, &mtime, &etag, &e.LeftAlone)
	e.Facts = syncdecide.Facts{
		ID: e.Ref, Hash: hash.String, ETag: etag.String, Size: size.Int64, SizeUnknown: !size.Valid, ModTime: mtime.Int64,
	}

	return e, err
}

func parentPath(path string) string {
	if dir := slashpath.Dir(path); dir != "." {
		return dir
	}

	return ""
}

// surround puts into around every settled item that has a name in a folder
// something unsettled is in, leaves or enters, and the folders above.
func (l *lookReader) surround(ctx context.Context, unsettled []syncdecide.Item) error {
	folders := map[syncdecide.Key]bool{}
	for i := range unsettled {
		x := &unsettled[i]
		if x.Agreed != nil {
			folders[x.Agreed.Place.Parent] = true
		}
		for side := range x.Sides {
			if held := &x.Sides[side]; held.Place.Name != "" {
				folders[held.Place.Parent] = true
			}
			if b := x.Sides[side].Begun; b != nil {
				folders[b.To.Parent] = true
			}
		}
	}
	for key := range folders {
		if _, err := l.tx.ExecContext(ctx, `INSERT OR IGNORE INTO around SELECT key FROM settled WHERE key = ?`, key); err != nil {
			return fmt.Errorf("syncstore: taking in folder %d: %w", key, err)
		}
	}
	if err := l.nameFolders(ctx); err != nil {
		return err
	}
	for _, query := range []string{
		`INSERT OR IGNORE INTO around SELECT key FROM settled WHERE path IN (SELECT path FROM named)`,
		`INSERT OR IGNORE INTO around SELECT key FROM settled WHERE rid IN (
			SELECT parent_id FROM remote_tree WHERE item_id NOT IN (SELECT rid FROM settled) AND item_id NOT IN (SELECT rid FROM apart))`,
		sqlTakeSiblings,
		sqlTakeParents,
		`DELETE FROM around WHERE key = 0`,
	} {
		if _, err := l.tx.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("syncstore: taking in the surroundings of the changes: %w", err)
		}
	}

	return nil
}

// nameFolders notes the folders that entries, issues and direct reads name.
func (l *lookReader) nameFolders(ctx context.Context) error {
	named := map[string]bool{}
	for i := range l.look[syncdecide.Here].Entries {
		named[l.look[syncdecide.Here].Entries[i].Parent] = true
	}
	for i := range l.issues { // what cannot be read has a name too
		named[parentPath(l.issues[i].Path)] = true
	}
	for path := range named {
		if _, err := l.tx.ExecContext(ctx, `INSERT INTO named VALUES (?)`, path); err != nil {
			return fmt.Errorf("syncstore: noting the folder of a change: %w", err)
		}
	}
	for read, answer := range l.options.Answers {
		parents := []string{read.Parent}
		if answer != nil {
			parents = append(parents, answer.Parent)
		}
		for _, id := range parents {
			if _, err := l.tx.ExecContext(ctx, `INSERT OR IGNORE INTO around SELECT key FROM settled WHERE rid = ?`, id); err != nil {
				return fmt.Errorf("syncstore: taking in the folder of a direct read: %w", err)
			}
		}
	}

	return nil
}

// leaveAlone marks the entries sync leaves alone, with all that is in them,
// and adds one for each name that is known to hold such a thing while the
// listing shows nothing there.
func (l *lookReader) leaveAlone() {
	twins := l.layAnswers()
	for _, side := range []syncdecide.Side{syncdecide.Here, syncdecide.OneDrive} {
		entries := l.look[side].Entries
		byRef := make(map[string]int, len(entries))
		for i := range entries {
			byRef[entries[i].Ref] = i
		}
		paths, alone := map[string]string{"": ""}, map[string]bool{} // of each Ref
		var place func(ref string, depth int) bool
		place = func(ref string, depth int) (known bool) {
			if _, known = paths[ref]; known {
				return true
			}
			i, listed := byRef[ref]
			if !listed || depth > len(entries) || !place(entries[i].Parent, depth+1) {
				return false
			}
			e := &entries[i]
			paths[ref] = slashpath.Join(paths[e.Parent], e.Name)
			e.LeftAlone = e.LeftAlone || alone[e.Parent] || side == syncdecide.OneDrive && twins[ref] || l.isHidden(side, paths[ref], e.Type)
			alone[ref] = e.LeftAlone

			return true
		}
		refs := map[string]string{"": ""} // by path
		for i := range entries {
			if place(entries[i].Ref, 0) {
				refs[paths[entries[i].Ref]] = entries[i].Ref
			}
		}
		l.hideFolders(side, byRef, refs)
		l.addUnseen(side, byRef, refs, alone)
		if side == syncdecide.OneDrive {
			l.addShortcuts(paths, refs, alone)
		}
	}
	there := &l.look[syncdecide.OneDrive]
	there.Answers = maps.Clone(there.Answers)
	markAnswers(there)
}

// hideFolders takes away what the folders say that only stand in front of a synced
// one here: that one has other facts.
func (l *lookReader) hideFolders(side syncdecide.Side, byRef map[string]int, refs map[string]string) {
	for _, folder := range l.options.NotRead {
		if folder.Reason != syncdomain.IssueLocalMountMissing {
			continue
		}
		if i, listed := byRef[refs[folder.Path]]; listed && side == syncdecide.Here {
			l.look[side].Entries[i].Facts, l.look[side].Entries[i].InFront = syncdecide.Facts{}, true
		}
	}
}

// markAnswers marks the direct answers about entries that are left alone.
func markAnswers(there *syncdecide.Listing) {
	alone := map[string]bool{}
	for i := range there.Entries {
		alone[there.Entries[i].Ref] = there.Entries[i].LeftAlone
	}
	for read, answer := range there.Answers {
		if answer != nil && alone[answer.Ref] {
			marked := *answer
			marked.LeftAlone = true
			there.Answers[read] = &marked
		}
	}
}

// layAnswers lays the direct reads over OneDrive's listing, and returns the
// entries that share a name there. OneDrive holds one item per name, except
// for spellings this computer stores as one (R-2.12.6).
func (l *lookReader) layAnswers() (twins map[string]bool) {
	there := &l.look[syncdecide.OneDrive]
	there.Entries = there.Now()
	type name struct{ in, name string }
	at := make(map[name]string, len(there.Entries))
	twins = map[string]bool{}
	for i := range there.Entries {
		e := &there.Entries[i]
		here := name{in: e.Parent, name: namekey.Stored(e.Name)}
		if other, taken := at[here]; taken {
			twins[e.Ref], twins[other] = true, true
		}
		at[here] = e.Ref
	}
	// What was read says it now, not the issue of the last observation.
	l.issues = slices.DeleteFunc(l.issues, func(issue syncdomain.ObservationIssueRow) bool {
		return issue.IssueType == syncdomain.IssueRemoteNameTwin
	})
	l.truth = syncdomain.NewTruthAvailabilityIndex(l.issues).StatusForPath

	return twins
}

// addUnseen adds the entries of the names something is known to be at: an
// issue, a folder of another engine, or an item at a path sync does not look
// at. refs are the entries by path, alone those left alone, byRef all.
func (l *lookReader) addUnseen(side syncdecide.Side, byRef map[string]int, refs map[string]string, alone map[string]bool) {
	unseen := l.unseen(side, byRef)
	for _, path := range slices.Sorted(maps.Keys(unseen)) {
		e := unseen[path]
		parent, placed := refs[parentPath(path)]
		if _, seen := refs[path]; seen || !placed || alone[parent] || !e.Reserved && !l.isHidden(side, path, e.Type) {
			continue
		}
		if e.Ref == "" || side == syncdecide.Here {
			e.Ref = "unseen:" + path
		}
		e.Parent, e.Name, e.LeftAlone = parent, slashpath.Base(path), true
		here := l.truth(path).Local
		isMount := side == syncdecide.Here && slices.Contains(here, syncdomain.IssueLocalMountBoundary)
		isFile := e.Type == syncdomain.ItemTypeFile
		// A folder can be behind a disk that is mounted at its place. A file cannot.
		e.Elsewhere, e.InFront = slices.Contains(here, syncdomain.IssueLocalUnsyncableReplacement) || isMount && isFile, isMount && !isFile
		refs[path], alone[e.Ref] = e.Ref, true
		l.look[side].Entries = append(l.look[side].Entries, e)
	}
}

// addShortcuts adds the shortcuts, but for one in a folder that is left alone. One
// whose name another item is listed at, which the listing may be late with, has a name
// of its own. So has one at the top whose folder the look has not, settled or not on
// OneDrive any more: with a shortcut on it, OneDrive has not vanished.
func (l *lookReader) addShortcuts(paths, refs map[string]string, alone map[string]bool) {
	for _, shortcut := range l.options.Shortcuts {
		if alone[shortcut.In] {
			continue
		}
		e := syncdecide.Entry{
			Ref: "shared:" + shortcut.ID, Parent: shortcut.In, Name: shortcut.Name, Type: syncdomain.ItemTypeFolder,
			LeftAlone: true, Shared: true, Stays: true,
		}
		in, known := paths[shortcut.In]
		if !known {
			e.Parent = ""
		}
		if _, taken := refs[slashpath.Join(in, e.Name)]; taken || !known {
			e.Name = e.Ref
		}
		refs[slashpath.Join(in, e.Name)] = e.Ref
		l.look[syncdecide.OneDrive].Entries = append(l.look[syncdecide.OneDrive].Entries, e)
	}
}

// unseen is what may be at a path without being listed there. The issue of an item that was found
// elsewhere is at the place where it was synced, and says nothing of that place.
func (l *lookReader) unseen(side syncdecide.Side, byRef map[string]int) map[string]syncdecide.Entry {
	unseen := map[string]syncdecide.Entry{}
	for i := range l.issues {
		if path := l.issues[i].Path; path != "" {
			unseen[path] = syncdecide.Entry{Type: syncdomain.ItemTypeFile}
		}
	}
	for i := range l.known.Items {
		x := &l.known.Items[i]
		ref := x.Sides[side].Facts.ID
		if _, listed := byRef[ref]; x.Sides[side].Presence != syncdecide.Has || listed && side == syncdecide.OneDrive {
			continue // OneDrive lists it elsewhere, or where nobody knows (R-2.4.20)
		}
		if path, known := l.pathOf(side, x.Key); known {
			unseen[path] = syncdecide.Entry{Ref: ref, Type: x.Type}
		}
	}
	if side == syncdecide.OneDrive {
		return unseen
	}
	for i := range l.known.Items {
		if x := &l.known.Items[i]; l.options.Away[int64(x.Key)].Path != "" {
			delete(unseen, l.syncedAt(x))
		}
	}
	for path, kept := range l.options.Protected { // whatever was there of the drive's own is not any more
		unseen[path] = syncdecide.Entry{
			Type: syncdomain.ItemTypeFolder, Shared: true, Stays: kept.Stays, Reserved: !kept.There,
		}
	}

	return unseen
}

// syncedAt is the path at which the item was synced, "" when it was not.
func (l *lookReader) syncedAt(x *syncdecide.Item) (path string) {
	for range l.known.Items {
		if x == nil || x.Agreed == nil {
			return ""
		}
		path = slashpath.Join(x.Agreed.Place.Name, path)
		if x.Agreed.Place.Parent == syncdecide.Root {
			return path
		}
		x = l.byKey[x.Agreed.Place.Parent]
	}

	return ""
}

// keepFolders reads which folders stayed for what sync ignores in them. The scan does
// not list what it ignores.
func (l *lookReader) keepFolders(ctx context.Context) error {
	l.known.Kept = map[syncdecide.Key]int64{}

	return forEachRow(ctx, l.tx, "the folders kept here", `SELECT item, mtime FROM kept_local_folders`, nil, func(rows *sql.Rows) error {
		var key syncdecide.Key
		var mtime int64
		err := scanRow(rows, &key, &mtime)
		l.known.Kept[key] = mtime

		return err
	})
}

// pathOf is where the side has a remembered item.
func (l *lookReader) pathOf(side syncdecide.Side, key syncdecide.Key) (string, bool) {
	if key == syncdecide.Root {
		return "", true
	}
	if path, known := l.paths[side][key]; known {
		return path, path != ""
	}
	l.paths[side][key] = "" // a folder in itself has no path
	x := l.byKey[key]
	if x == nil || x.Sides[side].Presence != syncdecide.Has || x.Sides[side].Place.Name == "" {
		return "", false
	}
	held := &x.Sides[side]
	up, known := l.pathOf(side, held.Place.Parent)
	if !known {
		return "", false
	}
	l.paths[side][key] = slashpath.Join(up, held.On().Name)

	return l.paths[side][key], true
}

// dateHere numbers the look here, and says since which one a part is unread and what it
// cannot say anything of.
func (l *lookReader) dateHere(ctx context.Context) error {
	here := &l.look[syncdecide.Here]
	_, unread, look, err := unreadFoldersTx(ctx, l.tx, l.options.NotRead)
	if err != nil {
		return err
	}
	here.Began, here.IsUnsettled, here.Lost, here.Unsure = look, l.options.IsUnsettled, l.options.Lost, l.options.Unsure
	here.Away = make(map[syncdecide.Key]syncdomain.Sighting, len(l.options.Away))
	for item, at := range l.options.Away {
		here.Away[syncdecide.Key(item)] = at
	}
	here.SharedGone = l.options.SharedGone
	here.LinksUnfollowed = !l.options.Filter.ShouldFollowSymlinks()
	for _, since := range unread {
		here.Unread = max(here.Unread, since)
	}

	return nil
}

// count fills in how much was left out.
func (l *lookReader) count(ctx context.Context) error {
	if err := l.tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(seq), 0) + 1 FROM sqlite_sequence WHERE name = 'items'`).
		Scan(&l.known.NextKey); err != nil {
		return fmt.Errorf("syncstore: reading the next item number: %w", err)
	}
	const leftOut = ` FROM settled WHERE key <> 0 AND key NOT IN (SELECT key FROM around)`
	if err := l.tx.QueryRowContext(ctx, `SELECT COUNT(*)`+leftOut).Scan(&l.known.Settled); err != nil {
		return fmt.Errorf("syncstore: counting what is settled: %w", err)
	}
	if err := l.tx.QueryRowContext(ctx, `SELECT COALESCE(SUM(l_unproven), 0), COALESCE(SUM(r_unproven), 0)
		FROM settled JOIN items USING (key) WHERE parent = 0 AND key NOT IN (SELECT key FROM around)`).
		Scan(&l.known.SettledUnproven[syncdecide.Here], &l.known.SettledUnproven[syncdecide.OneDrive]); err != nil {
		return fmt.Errorf("syncstore: counting what is settled and unproven: %w", err)
	}
	type count struct {
		in syncdecide.Key
		n  int
	}
	counts, err := collectRows(ctx, l.tx, "how many are settled in each folder", `SELECT parent, COUNT(*)`+leftOut+
		` AND (parent = 0 OR parent IN (SELECT key FROM around)) GROUP BY parent`, nil,
		func(rows *sql.Rows) (c count, err error) {
			err = scanRow(rows, &c.in, &c.n)

			return c, err
		})
	if err != nil {
		return err
	}
	l.known.SettledIn = make(map[syncdecide.Key]int, len(counts))
	for _, c := range counts {
		l.known.SettledIn[c.in] = c.n
	}

	return nil
}
