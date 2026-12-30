package sync

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"maps"
	"math/rand/v2"
	"path"
	"regexp"
	"slices"
	"sort"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// scenarioRootID is the drive root's item ID in moveScenarioRemote.
const scenarioRootID = "root"

// moveScenarioRemote is a small in-memory OneDrive for multi-pass engine
// scenarios. It follows the Graph behaviors the engine depends on:
//
//   - Delta: an empty token enumerates the whole tree; a saved token returns
//     only the items changed since it, plus tombstones for deleted ones. A
//     folder move or delete reports the folder (and ancestors whose eTag
//     changed), never its unchanged descendants. A fake that returned the
//     whole tree on every call hid two engine bugs that left descendants at
//     stale remote paths.
//   - Names are unique per folder under OneDrive's equivalence (namekey).
//     A create (upload of a new file, folder create) or move onto a taken
//     name fails with 409, as the client's create by body with
//     conflictBehavior=fail does; an overwrite, move or delete by ID honors
//     If-Match, and a move into the item's own subtree is refused.
//   - Deleting a folder deletes its subtree, and a deleted file's content
//     goes to the recycle bin; an overwrite keeps the replaced content as a
//     version. Together they are the no-loss oracle (assertSyncInvariants).
//   - A folder's eTag changes whenever anything beneath it changes, but delta
//     keeps reporting the eTag recorded when the folder was created (see
//     observedFolderETags).
//   - Delta pages are deterministic: an incremental page lists changes in
//     the order they happened, a full one by item ID after the root. With
//     shuffleDelta the order is a seeded permutation instead, as
//     Graph promises no order within a window.
type moveScenarioRemote struct {
	mu       stdsync.Mutex
	driveID  driveid.ID
	items    map[string]*graph.Item // by item ID, as GetItem sees them live
	contents map[string]string      // file content by item ID
	// shared is the files in the friends' folders that shortcuts lead to, by
	// the folder's ID and the file's name.
	shared  map[string]map[string]string
	etagSeq int
	// uploading, when set, is called when all of an upload's content is there and before
	// the item changes.
	uploading func(itemID string)
	// idCounts counts the items named per kind, parent and name (nextID),
	// so an item's ID follows from what it names, not from how many items
	// any other request created before it.
	idCounts map[string]int
	// observedFolderETags is the folder eTag delta reports. Live, a folder's
	// eTag also changes whenever a descendant changes, but remote_state kept
	// the eTag recorded when the folder was created (live retest, movesrc).
	// GetItem returns the churned eTag; delta returns this one.
	observedFolderETags map[string]string

	// changeSeq numbers mutations; changedAt and tombstones record the
	// sequence of each item's last change so delta can return only what a
	// token has not seen.
	changeSeq  int
	changedAt  map[string]int
	tombstones map[string]deletedScenarioItem

	// ancestorsUnreported keeps the folders above a change out of delta.
	ancestorsUnreported bool
	// deltaRand, when set, shuffles every delta page (shuffleDelta).
	deltaRand *rand.Rand
	// fullDeltaAt records when each full enumeration (delta without a
	// token) was served.
	fullDeltaAt []time.Time

	// recycled and versions hold every file content OneDrive still keeps
	// after a delete or an overwrite.
	recycled []string
	versions []string

	uploads int
	// begunUploads are the items that an upload of a file with content has made: one
	// that is empty is waiting for its content, or the upload failed.
	begunUploads map[string]bool
	// downloads counts the file contents OneDrive served.
	downloads int
	// interruptCreates stops every create after its empty item exists.
	interruptCreates bool
	// churnInterruptedCreates also moves an interrupted create's eTag without
	// touching its content, as opening and then canceling an upload session
	// on the empty item does live (e2e TestE2E_SyncWatch_FileModification).
	churnInterruptedCreates bool
	// afterCreate runs between a new file's create and its content, as
	// another device can.
	afterCreate func()
	// loseCreateAnswers makes every create land without its answer: the empty
	// item exists, the hook never runs, and the caller gets the error
	// graph.CreateFile returns for a create whose outcome it cannot know.
	loseCreateAnswers bool
	// refuseCreate, when set, answers every create (a new file, a folder)
	// before anything is made; a non-nil error refuses it, as the 400
	// invalidRequest for a path OneDrive counts as too long did (live,
	// 2026-11-02). It runs without the remote's lock.
	refuseCreate func(parentID, name string) error
	// refuseMove, when set, answers every move (a rename too) of the item
	// itemID before anything changes, with newName as the engine sends it
	// (empty when the name stays); a non-nil error refuses it. It runs
	// without the remote's lock.
	refuseMove func(itemID, newName string) error
	// invisibleFor hides the item at a root-relative path from path reads
	// and child listings for that many such reads, as Graph's path and
	// children routes lag behind a create (LI-20260405-07, LI-20260405-09).
	// Delta and reads by ID see it at once.
	invisibleFor map[string]int
	// hashlessEmptyFiles gives every zero-byte file no hash, as a Business
	// drive does: its eTag and modification time are then all a
	// comparison has.
	hashlessEmptyFiles bool
	// sessions are the open upload sessions by URL
	// (scenario_remote_session_test.go), and sessionFragments every fragment
	// that reached each of them, for a test to read.
	sessions         map[graph.UploadURL]scenarioSession
	sessionFragments map[graph.UploadURL][]scenarioFragment
	sessionSeq       int
	// sessionCounts counts the sessions opened per item, which names each
	// session's upload URL (openSessionLocked).
	sessionCounts map[string]int
	// interruptFragmentAt, when nonzero, drops the connection of the next
	// session fragment sent at that offset before it reaches OneDrive, once.
	interruptFragmentAt int64
	folderCreates       []string
	deletes             []string
	moves               []string
	// afterDelete, when set, sees the drive as tree returns it after each
	// delete the engine sends, for a test of what a delete leaves at the
	// moment it runs. It runs under the remote's lock.
	afterDelete func(live map[string]string)
}

type deletedScenarioItem struct {
	item graph.Item
	seq  int
}

func newMoveScenarioRemote(driveID driveid.ID) *moveScenarioRemote {
	return &moveScenarioRemote{
		driveID: driveID,
		items: map[string]*graph.Item{
			"root": {ID: "root", IsRoot: true, IsFolder: true, DriveID: driveID},
		},
		contents:            map[string]string{},
		shared:              map[string]map[string]string{"target-1": {"friends.txt": friendsContent}},
		observedFolderETags: map[string]string{},
		changedAt:           map[string]int{},
		tombstones:          map[string]deletedScenarioItem{},
	}
}

// touch records that delta must report id again.
func (r *moveScenarioRemote) touch(id string) {
	r.changeSeq++
	r.changedAt[id] = r.changeSeq
}

// bumpAncestorETags models OneDrive changing every ancestor folder's eTag when
// something beneath it changes.
// With ancestorsUnreported delta does not name them, only what changed itself.
func (r *moveScenarioRemote) bumpAncestorETags(parentID string) {
	for id := parentID; id != "" && id != syncdomain.StrRoot; {
		item, ok := r.items[id]
		if !ok {
			return
		}
		item.ETag = r.nextETag()
		if !r.ancestorsUnreported {
			r.touch(id)
		}
		id = item.ParentID
	}
}

func (r *moveScenarioRemote) nextETag() string {
	r.etagSeq++
	return fmt.Sprintf("etag-%d", r.etagSeq)
}

// nextID names a new item from what it names: its kind (prefix), its parent
// and its name, case-folded as OneDrive compares names, numbered by how many
// items were named that way before. Two runs that create the same items in
// another order hand out the same IDs, so a chaos stream keyed by an item ID
// does not depend on other streams' traffic.
func (r *moveScenarioRemote) nextID(prefix, parentID, name string) string {
	key := prefix + "/" + parentID + "/" + strings.ToLower(name)
	if r.idCounts == nil {
		r.idCounts = map[string]int{}
	}
	r.idCounts[key]++
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(key)) // a hash.Hash never fails a write
	return fmt.Sprintf("%s-%016x-%d", prefix, hash.Sum64(), r.idCounts[key])
}

// childNamed finds parentID's child whose name matches name the way OneDrive
// compares names: case-insensitively.
func (r *moveScenarioRemote) childNamed(parentID, name string) (*graph.Item, bool) {
	for _, item := range r.items {
		if item.ParentID == parentID && namekey.Equal(item.Name, name) {
			return item, true
		}
	}

	return nil, false
}

func (r *moveScenarioRemote) addFolder(id, parentID, name string) {
	etag := r.nextETag()
	r.items[id] = &graph.Item{ID: id, Name: name, ParentID: parentID, IsFolder: true, DriveID: r.driveID, ETag: etag}
	r.observedFolderETags[id] = etag
	r.touch(id)
	r.bumpAncestorETags(parentID)
}

func (r *moveScenarioRemote) addFile(t *testing.T, id, parentID, name, content string) {
	t.Helper()
	r.items[id] = &graph.Item{ID: id, Name: name, ParentID: parentID, DriveID: r.driveID}
	r.setContent(t, id, content)
}

// setContent replaces a file's bytes in place, as an overwrite on OneDrive
// does: the item keeps its ID and gets a new hash, size and eTag.
func (r *moveScenarioRemote) setContent(t *testing.T, id, content string) {
	t.Helper()
	item := r.items[id]
	if previous, ok := r.contents[id]; ok && previous != content {
		r.versions = append(r.versions, previous)
	}
	item.Size = int64(len(content))
	item.QuickXorHash = syncfixture.HashContentQuickXor(t, content)
	if content == "" && r.hashlessEmptyFiles {
		item.QuickXorHash = ""
	}
	item.ETag = r.nextETag()
	item.ModifiedAt = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).Add(time.Duration(r.etagSeq) * time.Second)
	r.contents[id] = content
	r.touch(id)
	r.bumpAncestorETags(item.ParentID)
}

func (r *moveScenarioRemote) move(id, parentID, name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.moveLocked(id, parentID, name)
}

func (r *moveScenarioRemote) moveLocked(id, parentID, name string) {
	item := r.items[id]
	r.bumpAncestorETags(item.ParentID)
	item.ParentID = parentID
	item.Name = name
	item.ETag = r.nextETag()
	if item.IsFolder {
		r.observedFolderETags[id] = item.ETag
	}
	r.touch(id)
	r.bumpAncestorETags(parentID)
}

// deleteRemotely deletes id on "OneDrive" as another client would.
func (r *moveScenarioRemote) deleteRemotely(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.remove(id)
}

// remove deletes id and, for a folder, its whole subtree, as OneDrive does.
// Only id itself gets a tombstone: delta reports a deleted folder alone.
func (r *moveScenarioRemote) remove(id string) {
	item, ok := r.items[id]
	if !ok {
		return
	}
	r.bumpAncestorETags(item.ParentID)
	for _, childID := range r.childIDs(id) {
		r.removeUnreported(childID)
	}
	r.recycle(id)
	delete(r.items, id)
	delete(r.changedAt, id)
	r.changeSeq++
	tombstone := *item
	tombstone.IsDeleted = true
	r.tombstones[id] = deletedScenarioItem{item: tombstone, seq: r.changeSeq}
}

func (r *moveScenarioRemote) removeUnreported(id string) {
	for _, childID := range r.childIDs(id) {
		r.removeUnreported(childID)
	}
	r.recycle(id)
	delete(r.items, id)
	delete(r.changedAt, id)
}

// recycle moves a deleted file's content to the recycle bin.
func (r *moveScenarioRemote) recycle(id string) {
	if content, ok := r.contents[id]; ok {
		r.recycled = append(r.recycled, content)
		delete(r.contents, id)
	}
}

// retainedContents is every file content OneDrive keeps outside the live
// tree: the recycle bin and version history.
func (r *moveScenarioRemote) retainedContents() []string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return append(append([]string(nil), r.recycled...), r.versions...)
}

func (r *moveScenarioRemote) childIDs(parentID string) []string {
	var ids []string
	for id, item := range r.items {
		if item.ParentID == parentID {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)

	return ids
}

// pathOf is id's root-relative path, "" for the root.
func (r *moveScenarioRemote) pathOf(id string) string {
	var parts []string
	for current := id; current != "" && current != syncdomain.StrRoot; {
		item, ok := r.items[current]
		if !ok {
			return ""
		}
		parts = append([]string{item.Name}, parts...)
		current = item.ParentID
	}

	return strings.Join(parts, "/")
}

// itemAt resolves a root-relative path case-insensitively, as OneDrive does.
func (r *moveScenarioRemote) itemAt(remotePath string) (*graph.Item, bool) {
	current := r.items[syncdomain.StrRoot]
	if remotePath == "" {
		return current, true
	}
	for _, name := range strings.Split(remotePath, "/") {
		child, ok := r.childNamed(current.ID, name)
		if !ok {
			return nil, false
		}
		current = child
	}

	return current, true
}

// tree is the drive as path -> content for files and path -> "/" for folders.
func (r *moveScenarioRemote) tree() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.treeLocked()
}

func (r *moveScenarioRemote) treeLocked() map[string]string {
	out := make(map[string]string, len(r.items))
	for id, item := range r.items {
		if id == syncdomain.StrRoot {
			continue
		}
		if item.IsFolder {
			out[r.pathOf(id)] = "/"
			continue
		}
		out[r.pathOf(id)] = r.contents[id]
	}

	return out
}

// emptyFiles is every zero-byte file of the drive as path -> item ID.
func (r *moveScenarioRemote) emptyFiles() map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := map[string]string{}
	for id, item := range r.items {
		if !item.IsFolder && r.contents[id] == "" {
			out[r.pathOf(id)] = id
		}
	}

	return out
}

// Remote-side edits by path, as another device would make them.

func (r *moveScenarioRemote) putFileAt(t *testing.T, remotePath, content string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	parent, ok := r.itemAt(remoteParentPath(remotePath))
	require.True(t, ok && parent.IsFolder, "remote parent of %s missing", remotePath)
	name := path.Base(remotePath)
	if existing, ok := r.childNamed(parent.ID, name); ok {
		require.False(t, existing.IsFolder, "remote %s is a folder", remotePath)
		r.setContent(t, existing.ID, content)
		return
	}
	r.addFile(t, r.nextID("remote-file", parent.ID, name), parent.ID, name, content)
}

func (r *moveScenarioRemote) mkdirAt(t *testing.T, remotePath string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	parent, ok := r.itemAt(remoteParentPath(remotePath))
	require.True(t, ok && parent.IsFolder, "remote parent of %s missing", remotePath)
	if _, exists := r.childNamed(parent.ID, path.Base(remotePath)); exists {
		return
	}
	r.addFolder(r.nextID("remote-folder", parent.ID, path.Base(remotePath)), parent.ID, path.Base(remotePath))
}

func (r *moveScenarioRemote) deleteAt(t *testing.T, remotePath string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.itemAt(remotePath)
	require.True(t, ok, "remote %s missing", remotePath)
	r.remove(item.ID)
}

// folderInTheWay is an empty folder OneDrive has at a name that a move made
// here needs.
type folderInTheWay struct {
	remote *moveScenarioRemote
	id     string
}

func (r *moveScenarioRemote) emptyFolderInTheWay(t *testing.T, remotePath string) *folderInTheWay {
	t.Helper()

	r.mkdirAt(t, remotePath)
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.itemAt(remotePath)
	require.True(t, ok)

	return &folderInTheWay{remote: r, id: item.ID}
}

// assertDeletesAre asserts that sync deleted these items on OneDrive, in this
// order, and before them the folder, which gives way.
func (f *folderInTheWay) assertDeletesAre(t *testing.T, items ...string) {
	t.Helper()

	items = append([]string{f.id}, items...)
	assert.Equal(t, items, append([]string(nil), f.remote.deletes...), "what is deleted on OneDrive")
}

var conflictDate = regexp.MustCompile(`\.conflict-\d{8}-\d{6}`)

// undated is a tree whose conflict names lack the time in them.
func undated(tree map[string]string) map[string]string {
	named := make(map[string]string, len(tree))
	for at, content := range tree {
		named[conflictDate.ReplaceAllString(at, ".conflict")] = content
	}

	return named
}

// temporaryMark is what stands before the name of an entry while another one needs its own. It is
// a new one for each decision, and asidePattern stands for it in moves.
var temporaryMark = regexp.MustCompile(`^\.swap-[0-9a-z]+-[0-9a-z]+-`)

const asidePattern = ".swap-*-"

func asideName(t *testing.T, name string) string {
	t.Helper()

	return asidePattern + name
}

func (r *moveScenarioRemote) moveAt(t *testing.T, fromPath, toPath string) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.itemAt(fromPath)
	require.True(t, ok, "remote %s missing", fromPath)
	parent, ok := r.itemAt(remoteParentPath(toPath))
	require.True(t, ok && parent.IsFolder, "remote parent of %s missing", toPath)
	r.moveLocked(item.ID, parent.ID, path.Base(toPath))
}

// fullDeltaCount is how many full enumerations delta has served.
func (r *moveScenarioRemote) fullDeltaCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()

	return len(r.fullDeltaAt)
}

// shuffleDelta makes every later delta page a seeded permutation.
func (r *moveScenarioRemote) shuffleDelta(seed uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deltaRand = rand.New(rand.NewPCG(seed, seed^0x2545f4914f6cdd1d)) //nolint:gosec // deterministic test RNG
}

func (r *moveScenarioRemote) shuffleLocked(items []graph.Item) {
	if r.deltaRand == nil {
		return
	}
	r.deltaRand.Shuffle(len(items), func(i, j int) { items[i], items[j] = items[j], items[i] })
}

func (r *moveScenarioRemote) snapshot() []graph.Item {
	r.mu.Lock()
	defer r.mu.Unlock()
	var rest []graph.Item
	for _, id := range r.sortedIDs() {
		if id == scenarioRootID {
			continue
		}
		rest = append(rest, r.reported(id))
	}
	r.shuffleLocked(rest)
	return append([]graph.Item{*r.items["root"]}, rest...)
}

func (r *moveScenarioRemote) sortedIDs() []string {
	ids := make([]string, 0, len(r.items))
	for id := range r.items {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	return ids
}

func (r *moveScenarioRemote) reported(id string) graph.Item {
	reported := *r.items[id]
	if observed, ok := r.observedFolderETags[id]; ok {
		reported.ETag = observed
	}

	return reported
}

// delta returns the page for token: the whole tree for "", otherwise the
// items changed and deleted since that token's sequence.
func (r *moveScenarioRemote) delta(token string) *graph.DeltaPage {
	r.mu.Lock()
	since, incremental := parseScenarioDeltaToken(token)
	next := fmt.Sprintf("seq-%d", r.changeSeq)
	r.mu.Unlock()
	if !incremental {
		r.mu.Lock()
		r.fullDeltaAt = append(r.fullDeltaAt, time.Now())
		r.mu.Unlock()
		return syncfixture.DeltaPageWithItems(r.snapshot(), next)
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	type change struct {
		seq  int
		item graph.Item
	}
	var changes []change
	for _, id := range r.sortedIDs() {
		if seq, ok := r.changedAt[id]; ok && seq > since {
			changes = append(changes, change{seq: seq, item: r.reported(id)})
		}
	}
	for id := range r.tombstones {
		if r.tombstones[id].seq > since {
			changes = append(changes, change{seq: r.tombstones[id].seq, item: r.tombstones[id].item})
		}
	}
	sort.Slice(changes, func(i, j int) bool {
		if changes[i].seq != changes[j].seq {
			return changes[i].seq < changes[j].seq
		}
		return changes[i].item.ID < changes[j].item.ID
	})
	items := make([]graph.Item, 0, len(changes)+1)
	for i := range changes {
		items = append(items, changes[i].item)
	}
	r.shuffleLocked(items)
	if len(items) > 0 { // every change of a drive changes its root folder
		items = slices.Insert(items, 0, *r.items[scenarioRootID])
	}

	return syncfixture.DeltaPageWithItems(items, next)
}

func parseScenarioDeltaToken(token string) (int, bool) {
	var seq int
	if _, err := fmt.Sscanf(token, "seq-%d", &seq); err != nil {
		return 0, false
	}

	return seq, true
}

func (r *moveScenarioRemote) client(t *testing.T) *syncfixture.EngineMockClient {
	t.Helper()

	return &syncfixture.EngineMockClient{
		DeltaFn: func(_ context.Context, _ driveid.ID, token string) (*graph.DeltaPage, error) {
			return r.delta(token), nil
		},
		GetItemFn: func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
			return r.getItem(itemID)
		},
		ListChildrenFn: func(_ context.Context, _ driveid.ID, parentID string) ([]graph.Item, error) {
			return r.listChildren(parentID), nil
		},
		ListChildrenRecursiveFn: func(_ context.Context, _ driveid.ID, folderID string) ([]graph.Item, error) {
			var files []graph.Item
			for name, content := range r.shared[folderID] {
				files = append(files, graph.Item{
					ID: folderID + "/" + name, Name: name, ParentID: folderID,
					Size: int64(len(content)), QuickXorHash: syncfixture.HashContentQuickXor(t, content),
				})
			}

			return files, nil
		},
		DownloadFn: func(_ context.Context, _ driveid.ID, itemID string, w io.Writer) (int64, error) {
			return r.download(itemID, w)
		},
		MoveItemOptsFn: func(
			_ context.Context, _ driveid.ID, itemID, newParentID, newName string, opts graph.MoveOptions,
		) (*graph.Item, error) {
			return r.moveItem(itemID, newParentID, newName, opts)
		},
		CreateFolderFn: func(_ context.Context, _ driveid.ID, parentID, name string) (*graph.Item, error) {
			return r.createFolder(parentID, name)
		},
		DeleteItemIfMatchFn: func(_ context.Context, _ driveid.ID, itemID, ifMatch string) error {
			return r.deleteItem(itemID, ifMatch)
		},
		UploadFn: func(
			_ context.Context, _ driveid.ID, parentID, name string, content io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc,
		) (*graph.Item, error) {
			return r.upload(t, parentID, name, content, size)
		},
		UploadCreatingFn: func(
			_ context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
		) (*graph.Item, error) {
			return r.uploadCreating(t, parentID, name, content, size, onCreated)
		},
		UploadToItemFn: func(
			_ context.Context, _ driveid.ID, itemID, ifMatch string, content io.ReaderAt, size int64, _ time.Time, _ graph.ProgressFunc,
		) (*graph.Item, error) {
			return r.uploadToItem(t, itemID, ifMatch, content, size)
		},
	}
}

func (r *moveScenarioRemote) listChildren(parentID string) []graph.Item {
	r.mu.Lock()
	defer r.mu.Unlock()
	var children []graph.Item
	for _, id := range r.childIDs(parentID) {
		if r.hiddenLocked(r.pathOf(id)) {
			continue
		}
		children = append(children, *r.items[id])
	}

	return children
}

// hiddenLocked reports whether the item at remotePath is still invisible to
// a path read or a listing (invisibleFor), and counts this read against its
// lag. The caller holds the lock.
func (r *moveScenarioRemote) hiddenLocked(remotePath string) bool {
	left := r.invisibleFor[remotePath]
	if left <= 0 {
		return false
	}
	if left == 1 {
		delete(r.invisibleFor, remotePath)
	} else {
		r.invisibleFor[remotePath] = left - 1
	}

	return true
}

// refusal is the answer to a create of name under parentID that OneDrive
// refuses, or nil: its folder is gone, or refuseCreate says so. The caller does
// not hold the lock.
func (r *moveScenarioRemote) refusal(parentID, name string) error {
	r.mu.Lock()
	refuse, isThere := r.refuseCreate, r.items[parentID] != nil
	r.mu.Unlock()
	if !isThere {
		return graph.ErrNotFound
	}
	if refuse == nil {
		return nil
	}

	return refuse(parentID, name)
}

func (r *moveScenarioRemote) getItem(itemID string) (*graph.Item, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.items[itemID]
	if !ok {
		return nil, graph.ErrNotFound
	}
	return r.answered(item), nil
}

// answered is item as a read of it answers, with the path of its folder when
// OneDrive has that.
func (r *moveScenarioRemote) answered(item *graph.Item) *graph.Item {
	answer := *item
	if r.items[answer.ParentID] != nil {
		answer.ParentPath, answer.ParentPathKnown = r.pathOf(answer.ParentID), true
	}

	return &answer
}

func (r *moveScenarioRemote) getItemByPath(remotePath string) (*graph.Item, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.itemAt(strings.Trim(remotePath, "/"))
	if !ok || r.hiddenLocked(r.pathOf(item.ID)) {
		return nil, graph.ErrNotFound
	}
	return r.answered(item), nil
}

func (r *moveScenarioRemote) download(itemID string, w io.Writer) (int64, error) {
	r.mu.Lock()
	content, ok := r.contents[itemID]
	if ok {
		r.downloads++
	}
	r.mu.Unlock()
	if !ok {
		return 0, graph.ErrNotFound
	}
	n, err := w.Write([]byte(content))
	if err != nil {
		return int64(n), fmt.Errorf("write scenario download: %w", err)
	}
	return int64(n), nil
}

func scenarioNameConflict() error {
	return &graph.GraphError{StatusCode: 409, Message: "Name already exists", Err: graph.ErrConflict}
}

// scenarioConnectionReset is how a connection that dropped mid-request reads.
const scenarioConnectionReset = "connection reset by peer"

// scenarioCreateAnswerLost is what graph.CreateFile returns when the create
// left and no answer came back: the cause, marked as an unknown outcome
// (R-5.6.15).
func scenarioCreateAnswerLost(name string) error {
	return fmt.Errorf("graph: creating file %q: %w: %w", name, graph.ErrCreateOutcomeUnknown, errors.New(scenarioConnectionReset))
}

// scenarioPreconditionFailed is Graph's answer to an If-Match that no longer
// matches the item's eTag (live probe L-02).
func scenarioPreconditionFailed() error {
	return &graph.GraphError{StatusCode: 412, Code: "resourceModified", Err: graph.ErrPreconditionFailed}
}

// scenarioRenameTime is the "now" a rename without a modification time to
// keep stamps on the item, as OneDrive does (L-09).
func scenarioRenameTime() time.Time {
	return time.Date(2026, 10, 25, 20, 55, 50, 0, time.UTC)
}

func (r *moveScenarioRemote) moveItem(itemID, newParentID, newName string, opts graph.MoveOptions) (*graph.Item, error) {
	r.mu.Lock()
	refuse := r.refuseMove
	r.mu.Unlock()
	if refuse != nil {
		if refusal := refuse(itemID, newName); refusal != nil {
			return nil, refusal
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.items[itemID]
	if !ok {
		return nil, graph.ErrNotFound
	}
	if opts.IfMatch != "" && item.ETag != opts.IfMatch {
		return nil, scenarioPreconditionFailed()
	}
	if newParentID == "" {
		newParentID = item.ParentID
	}
	if r.items[newParentID] == nil {
		return nil, graph.ErrNotFound
	}
	if r.isSelfOrDescendant(newParentID, itemID) {
		return nil, &graph.GraphError{StatusCode: 400, Code: "invalidRequest", Message: "Cannot move an item into itself", Err: graph.ErrBadRequest}
	}
	keepModified := opts.KeepModified
	if newName == "" {
		newName = item.Name
	}
	if taken, exists := r.childNamed(newParentID, newName); exists && taken.ID != itemID {
		return nil, scenarioNameConflict()
	}
	switch {
	case !keepModified.IsZero():
		item.ModifiedAt = keepModified
	case newName != item.Name:
		item.ModifiedAt = scenarioRenameTime()
	}
	r.moveLocked(itemID, newParentID, newName)
	r.moves = append(r.moves, itemID+"->"+temporaryMark.ReplaceAllString(newName, asidePattern))
	copied := *r.items[itemID]
	return &copied, nil
}

// isSelfOrDescendant reports whether id is ancestor or lies beneath it:
// OneDrive refuses to move a folder into its own subtree.
func (r *moveScenarioRemote) isSelfOrDescendant(id, ancestor string) bool {
	for current := id; current != ""; {
		if current == ancestor {
			return true
		}
		item, ok := r.items[current]
		if !ok {
			return false
		}
		current = item.ParentID
	}

	return false
}

func (r *moveScenarioRemote) createFolder(parentID, name string) (*graph.Item, error) {
	if refusal := r.refusal(parentID, name); refusal != nil {
		return nil, refusal
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, exists := r.childNamed(parentID, name); exists {
		return nil, scenarioNameConflict()
	}
	id := r.nextID("created-folder", parentID, name)
	r.addFolder(id, parentID, name)
	r.folderCreates = append(r.folderCreates, name)
	copied := *r.items[id]
	return &copied, nil
}

func (r *moveScenarioRemote) deleteItem(itemID, ifMatch string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.items[itemID]
	if !ok {
		return graph.ErrNotFound
	}
	if ifMatch != "" && item.ETag != ifMatch {
		return scenarioPreconditionFailed()
	}
	r.remove(itemID)
	r.deletes = append(r.deletes, itemID)
	if r.afterDelete != nil {
		r.afterDelete(r.treeLocked())
	}
	return nil
}

func (r *moveScenarioRemote) uploadBegunLocked(id string) {
	if r.begunUploads == nil {
		r.begunUploads = map[string]bool{}
	}
	r.begunUploads[id] = true
}

// upload follows the client's create by body with conflictBehavior=fail
// (R-5.6.14): any item OneDrive treats as having that name, file or folder,
// refuses the create with 409 nameAlreadyExists (live probe L-01).
func (r *moveScenarioRemote) upload(t *testing.T, parentID, name string, content io.ReaderAt, size int64) (*graph.Item, error) {
	t.Helper()
	data, err := readScenarioUpload(content, size)
	if err != nil {
		return nil, err
	}
	if refusal := r.refusal(parentID, name); refusal != nil {
		return nil, refusal
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.uploads++
	if _, exists := r.childNamed(parentID, name); exists {
		return nil, scenarioNameConflict()
	}
	id := r.nextID("uploaded", parentID, name)
	r.addFile(t, id, parentID, name, data)
	copied := *r.items[id]
	return &copied, nil
}

// uploadCreating follows the client's two-step create (R-5.6.14): an empty
// item with conflictBehavior=fail, the hook, then the content by ID. A
// zero-byte file is complete as created: the hook never runs for it. With
// interruptCreates set it stops after the hook, as a process killed mid-upload
// would, leaving the empty item behind. With loseCreateAnswers set it stops
// before the hook: the empty item exists and the client never learned its ID.
// refuseCreate refuses it before anything is made.
func (r *moveScenarioRemote) uploadCreating(
	t *testing.T, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
) (*graph.Item, error) {
	t.Helper()
	data, err := readScenarioUpload(content, size)
	if err != nil {
		return nil, err
	}
	if refusal := r.refusal(parentID, name); refusal != nil {
		return nil, refusal
	}

	r.mu.Lock()
	if _, exists := r.childNamed(parentID, name); exists {
		r.mu.Unlock()
		return nil, scenarioNameConflict()
	}
	r.uploads++
	id := r.nextID("created", parentID, name)
	r.addFile(t, id, parentID, name, "")
	if size > 0 {
		r.uploadBegunLocked(id)
	}
	created := *r.items[id]
	interrupt := r.interruptCreates
	churn := r.churnInterruptedCreates
	loseAnswer := r.loseCreateAnswers
	afterCreate := r.afterCreate
	r.mu.Unlock()

	if loseAnswer {
		return nil, scenarioCreateAnswerLost(name)
	}
	if size == 0 {
		// Complete as created, as in graph.UploadCreating: no hook, and no
		// content step to interrupt.
		return &created, nil
	}
	if onCreated != nil {
		if hookErr := onCreated(&created); hookErr != nil {
			return nil, &graph.CreatedItemError{Item: &created, Err: hookErr}
		}
	}
	if interrupt {
		if churn {
			r.churnETag(id)
		}
		return nil, &graph.CreatedItemError{Item: &created, Err: errors.New(scenarioConnectionReset)}
	}

	if afterCreate != nil {
		afterCreate()
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	// The content goes into the created item under its eTag, as in
	// graph.UploadCreating.
	item, ok := r.items[id]
	switch {
	case !ok:
		return nil, &graph.CreatedItemError{Item: &created, Err: graph.ErrNotFound}
	case item.ETag != created.ETag:
		return nil, &graph.CreatedItemError{Item: &created, Err: scenarioPreconditionFailed()}
	}
	r.setContent(t, id, data)
	copied := *r.items[id]
	return &copied, nil
}

// churnETag moves id's eTag without touching its content, as opening and then
// canceling an upload session on an empty item does live (e2e
// TestE2E_SyncWatch_FileModification). An item already gone is left alone.
func (r *moveScenarioRemote) churnETag(id string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.churnETagLocked(id)
}

func (r *moveScenarioRemote) churnETagLocked(id string) {
	item, ok := r.items[id]
	if !ok {
		return
	}
	item.ETag = r.nextETag()
	r.touch(id)
}

// uploadToItem honors If-Match like Graph does (live probe L-02).
func (r *moveScenarioRemote) uploadToItem(t *testing.T, itemID, ifMatch string, content io.ReaderAt, size int64) (*graph.Item, error) {
	t.Helper()
	data, err := readScenarioUpload(content, size)
	if err != nil {
		return nil, err
	}
	if r.uploading != nil {
		r.uploading(itemID)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	item, ok := r.items[itemID]
	if !ok {
		return nil, graph.ErrNotFound
	}
	if ifMatch != "" && item.ETag != ifMatch {
		return nil, scenarioPreconditionFailed()
	}
	r.uploads++
	r.setContent(t, itemID, data)
	copied := *r.items[itemID]
	return &copied, nil
}

func readScenarioUpload(content io.ReaderAt, size int64) (string, error) {
	data := make([]byte, size)
	if _, err := content.ReadAt(data, 0); err != nil && err != io.EOF {
		return "", fmt.Errorf("read upload content: %w", err)
	}

	return string(data), nil
}

// clone is an independent copy of the drive as it is now, recycle bin,
// versions, change log and open upload sessions included: the OneDrive a
// crashed client meets when it starts again (crash_points_test.go). The
// fault knobs are the test's, not OneDrive's, and are not copied; the kind of
// drive (hashlessEmptyFiles) is OneDrive's and is.
func (r *moveScenarioRemote) clone() *moveScenarioRemote {
	r.mu.Lock()
	defer r.mu.Unlock()

	c := &moveScenarioRemote{
		driveID:             r.driveID,
		hashlessEmptyFiles:  r.hashlessEmptyFiles,
		items:               make(map[string]*graph.Item, len(r.items)),
		contents:            make(map[string]string, len(r.contents)),
		etagSeq:             r.etagSeq,
		idCounts:            maps.Clone(r.idCounts),
		observedFolderETags: make(map[string]string, len(r.observedFolderETags)),
		changeSeq:           r.changeSeq,
		changedAt:           make(map[string]int, len(r.changedAt)),
		tombstones:          make(map[string]deletedScenarioItem, len(r.tombstones)),
		recycled:            append([]string(nil), r.recycled...),
		versions:            append([]string(nil), r.versions...),
		sessions:            make(map[graph.UploadURL]scenarioSession, len(r.sessions)),
		sessionSeq:          r.sessionSeq,
		sessionCounts:       maps.Clone(r.sessionCounts),
	}
	for url, session := range r.sessions {
		c.sessions[url] = session
	}
	for id, item := range r.items {
		copied := *item
		c.items[id] = &copied
	}
	for id, content := range r.contents {
		c.contents[id] = content
	}
	for id, etag := range r.observedFolderETags {
		c.observedFolderETags[id] = etag
	}
	for id, seq := range r.changedAt {
		c.changedAt[id] = seq
	}
	for id := range r.tombstones {
		c.tombstones[id] = r.tombstones[id]
	}

	return c
}
