package syncobserve

import (
	"context"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// modelDisk is a disk in memory with a clock of its own, on which something can happen
// before each thing that a scan asks of it.
type modelDisk struct {
	root *modelEntry
	// now is the disk's time, tick by how much its clock steps, and asks how often it was
	// asked something, each of which takes a microsecond.
	now, tick time.Duration
	asks      int
	plan      []modelEvent
	made      int // events that changed something
	// busy is a folder that changes just before each reading of it.
	busy    string
	numbers uint64
	// device is that of the folder that the disk stands for.
	device uint64
	// looked are the folders and files looked at by name.
	looked []string
}

type modelEntry struct {
	number  uint64
	changed int64
	in      map[string]*modelEntry // nil for a file
}

type modelEvent struct {
	at   int // before which ask
	does func(d *modelDisk) bool
}

func (d *modelDisk) stamp() int64 {
	stamp := int64(time.Hour) + int64(d.now.Truncate(d.tick))
	if d.tick < time.Second {
		stamp++ // no whole second, which stands for FAT
	}

	return stamp
}

func (d *modelDisk) ask() {
	for len(d.plan) > 0 && d.plan[0].at <= d.asks {
		if d.plan[0].does(d) {
			d.made++
		}
		d.plan = d.plan[1:]
	}
	d.asks++
	d.now += time.Microsecond
}

func (d *modelDisk) at(name string) *modelEntry {
	e := d.root
	if name == "." {
		return e
	}
	for _, part := range strings.Split(name, "/") {
		if e == nil {
			return nil
		}
		e = e.in[part]
	}

	return e
}

// put puts e at name, nil for nothing there, and returns what was there.
func (d *modelDisk) put(name string, e *modelEntry) *modelEntry {
	folder := d.at(path.Dir(name))
	was := folder.in[path.Base(name)]
	delete(folder.in, path.Base(name))
	if e != nil {
		folder.in[path.Base(name)] = e
		e.changed = d.stamp()
	}
	folder.changed = d.stamp()

	return was
}

func (d *modelDisk) make(name string, isFolder bool) bool {
	if in := d.at(path.Dir(name)); in == nil || in.in == nil || d.at(name) != nil {
		return false
	}
	d.numbers++
	e := &modelEntry{number: d.numbers}
	if isFolder {
		e.in = map[string]*modelEntry{}
	}
	d.put(name, e)

	return true
}

func moves(from, to string) func(d *modelDisk) bool {
	return func(d *modelDisk) bool {
		if in := d.at(path.Dir(to)); in == nil || in.in == nil || d.at(from) == nil || d.at(to) != nil {
			return false
		}
		d.put(to, d.put(from, nil))

		return true
	}
}

func swaps(one, other string) func(d *modelDisk) bool {
	return func(d *modelDisk) bool {
		d.put(one, d.put(other, d.at(one)))

		return true
	}
}

func makes(name string, isFolder bool) func(d *modelDisk) bool {
	return func(d *modelDisk) bool { return d.make(name, isFolder) }
}

func touches(name string) func(d *modelDisk) bool {
	return func(d *modelDisk) bool {
		d.at(name).changed = d.stamp()

		return true
	}
}

// each calls do for all that is on the disk, by path.
func (e *modelEntry) each(in string, do func(name string, e *modelEntry)) {
	for name, inner := range e.in {
		do(path.Join(in, name), inner)
		inner.each(path.Join(in, name), do)
	}
}

type modelInfo struct {
	name  string
	entry *modelEntry
	stat  syscall.Stat_t
}

func (d *modelDisk) info(name string, e *modelEntry) (fs.FileInfo, error) {
	if e == nil {
		return nil, &fs.PathError{Op: "lstat", Path: name, Err: fs.ErrNotExist}
	}

	return &modelInfo{
		name: path.Base(name), entry: &modelEntry{number: e.number, in: e.in},
		stat: syscall.Stat_t{Dev: d.device, Ino: e.number, Nlink: 1, Ctim: syscall.NsecToTimespec(e.changed)},
	}, nil
}

func (i *modelInfo) Name() string             { return i.name }
func (i *modelInfo) Size() int64              { return 1 }
func (i *modelInfo) ModTime() time.Time       { return time.Unix(1, 0) }
func (i *modelInfo) IsDir() bool              { return i.entry.in != nil }
func (i *modelInfo) Sys() any                 { return &i.stat }
func (i *modelInfo) BirthTime() (int64, bool) { return int64(i.entry.number), true }

func (i *modelInfo) Mode() fs.FileMode {
	if i.IsDir() {
		return fs.ModeDir | 0o700
	}

	return 0o600
}

type modelHandle struct {
	synctree.Handle

	d *modelDisk
}

func (h modelHandle) FS() fs.FS { return modelFS{h.d} }

func (h modelHandle) Lstat(name string) (fs.FileInfo, error) {
	h.d.ask()
	h.d.looked = append(h.d.looked, name)

	return h.d.info(name, h.d.at(name))
}

type modelFS struct{ d *modelDisk }

func (f modelFS) Open(name string) (fs.File, error) {
	if name == f.d.busy {
		touches(name)(f.d)
	}
	f.d.ask()
	e := f.d.at(name)
	if e == nil {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}

	return &modelFile{d: f.d, name: name, entry: e}, nil
}

// modelFile stays the entry it was opened as, wherever that goes.
type modelFile struct {
	d     *modelDisk
	name  string
	entry *modelEntry
}

func (f *modelFile) Read([]byte) (int, error) { return 0, io.EOF }
func (f *modelFile) Close() error             { return nil }

func (f *modelFile) Stat() (fs.FileInfo, error) {
	f.d.ask()

	return f.d.info(f.name, f.entry)
}

// ReadDir lists the folder in two parts, as the system does a large one: what is renamed
// between them can be in both, or in none.
func (f *modelFile) ReadDir(int) ([]fs.DirEntry, error) {
	var listed []fs.DirEntry
	for _, isLate := range []bool{false, true} {
		f.d.ask()
		for _, name := range slices.Sorted(maps.Keys(f.entry.in)) {
			if (name > "m") == isLate {
				info, _ := f.d.info(name, f.entry.in[name]) //nolint:errcheck // it is there
				listed = append(listed, modelListed{DirEntry: fs.FileInfoToDirEntry(info), f: f})
			}
		}
	}

	return listed, nil
}

// modelListed is one listed entry, which is looked at only when it is asked for.
type modelListed struct {
	fs.DirEntry

	f *modelFile
}

func (l modelListed) Info() (fs.FileInfo, error) {
	l.f.d.ask()

	return l.f.d.info(l.Name(), l.f.entry.in[l.Name()])
}

// scanModel is a synced folder, and what can happen to it while it is scanned.
type scanModel struct {
	folders, files []string
	isMissingOne   bool // so that the scan has to read again
	busy           string
	events         []func(d *modelDisk) bool
	tick           time.Duration
	isExhaustive   bool // left to the full tier
}

func (m *scanModel) disk() *modelDisk {
	d := &modelDisk{root: &modelEntry{number: 1, in: map[string]*modelEntry{}}, numbers: 1, now: time.Hour, tick: m.tick}
	for _, name := range m.folders {
		d.make(name, true)
	}
	for _, name := range m.files {
		d.make(name, false)
	}
	d.now += time.Hour

	return d
}

// observer is one that knows what is on the disk as synced.
func (m *scanModel) observer(t *testing.T, d *modelDisk) *LocalObserver {
	t.Helper()

	var synced []*syncdomain.SyncedEntry
	d.root.each("", func(name string, e *modelEntry) {
		entry := &syncdomain.SyncedEntry{Path: name, ItemID: "id " + name, ItemType: syncdomain.ItemTypeFile, LocalHasIdentity: true, LocalInode: e.number}
		if e.in != nil {
			entry.ItemType = syncdomain.ItemTypeFolder
		}
		synced = append(synced, entry)
	})
	obs := NewLocalObserver(&LocalObserverInputs{Synced: syncfixture.NewSyncedSnapshot(synced), Logger: slog.New(slog.DiscardHandler)})
	obs.disk = diskTime{
		now: func() time.Duration { d.now++; return d.now },
		wait: func(_ context.Context, until time.Duration) error {
			d.now = max(d.now, until)

			return nil
		},
	}

	return obs
}

// scanWith scans the disk while the plan happens, and says which of the synced entries that
// are there the scan takes for gone, or has in two places. One whose place another of its
// type has is neither: it counts as edited there.
func (m *scanModel) scanWith(t *testing.T, tree *synctree.Root, plan []modelEvent) (d *modelDisk, wrong []string) {
	t.Helper()

	d = m.disk()
	obs := m.observer(t, d)
	was, types := map[uint64]string{}, map[string]bool{}
	d.root.each("", func(name string, e *modelEntry) { was[e.number], types[name] = name, e.in != nil })
	if m.isMissingOne {
		d.put("gone", nil)
	}
	d.now += time.Hour
	identity, err := tree.RootIdentity()
	require.NoError(t, err)
	d.plan, d.busy, d.device = plan, m.busy, identity.Device
	scan, err := obs.findEntries(t.Context(), tree.Interpose(func(h synctree.Handle) synctree.Handle { return modelHandle{Handle: h, d: d} }))
	require.NoError(t, err)
	if scan.isUnsettled {
		return d, nil // which says nothing of what is missing
	}
	met := map[uint64]int{}
	for i := range scan.rows {
		if scan.paths[i].hasRow {
			met[scan.rows[i].LocalInode]++
		}
	}
	d.root.each("", func(_ string, e *modelEntry) {
		name, isSynced := was[e.number]
		row := scan.row(name)
		isEdited := row.Path != "" && (row.ItemType == syncdomain.ItemTypeFolder) == types[name]
		if isSynced && (met[e.number] > 1 || met[e.number] == 0 && !isEdited) {
			wrong = append(wrong, name)
		}
	})

	return d, wrong
}

// Validates: R-2.4.12
//
// Whether a folder is as it was read is asked after all that is in it, however often that is.
// Else what is in one of two folders that change places and back can be missed.
func TestFullScan_AFolderIsAskedAfterWhatIsInIt(t *testing.T) {
	t.Parallel()

	m := scanModel{folders: []string{"a", "a/x", "b", "b/x"}, files: []string{"gone"}, isMissingOne: true, tick: time.Nanosecond}
	d, _ := m.scanWith(t, syncfixture.MustOpenSyncTree(t, t.TempDir()), nil)
	once := []string{"b/x", "b", "a/x", "a", "."}
	assert.Equal(t, slices.Concat(once, once), d.looked)
}

// Validates: R-2.4.12, R-2.4.17
//
// Every way in which one or two things can happen during a scan, at each point where it asks
// the disk something. Nothing that is there is taken for gone or met twice.
func TestFullScan_EveryTwoEventsDuringAScan(t *testing.T) {
	t.Parallel()

	const fine, windows, fat = time.Nanosecond, time.Second / 64, 2 * time.Second
	files := []string{"gone", "a/x/f"}
	for name, m := range map[string]scanModel{
		"a renamed file, and a clock as on Windows": {
			folders: []string{"a", "a/x"}, files: files, isMissingOne: true, tick: windows,
			events: []func(d *modelDisk) bool{moves("a/x/f", "a/x/z"), moves("a/x/z", "a/x/f")},
		},
		"a file's old name is taken": {
			folders: []string{"a", "b"}, files: []string{"b/f"}, tick: fine,
			events: []func(d *modelDisk) bool{moves("b/f", "a/f"), makes("b/f", true), makes("b/f", false)},
		},
		"an empty folder's old name is taken": {
			folders: []string{"a", "b", "b/d"}, tick: fine,
			events: []func(d *modelDisk) bool{moves("b/d", "a/d"), makes("b/d", true), makes("b/d", false)},
		},
		"two folders swap places": {
			folders: []string{"a", "a/x", "b", "b/x"}, files: files, isMissingOne: true, tick: fine,
			events: []func(d *modelDisk) bool{swaps("a", "b")},
		},
		"a folder leaves and comes back": {
			folders: []string{"a", "a/x", "b"}, files: files, isMissingOne: true, tick: fat,
			events: []func(d *modelDisk) bool{moves("a/x", "b/x"), moves("b/x", "a/x")},
		},
		"a file moves beside a busy folder": {
			folders: []string{"a", "a/x", "b"}, files: files, isMissingOne: true, tick: windows, busy: "a/x",
			events: []func(d *modelDisk) bool{moves("a/x/f", "a/x/z"), moves("a/x/z", "a/x/f")},
		},
		"files and folders move": {
			folders: []string{"a", "a/x", "b", "b/x"}, files: files, isMissingOne: true, tick: windows, isExhaustive: true,
			events: []func(d *modelDisk) bool{
				moves("a/x/f", "b/f"), moves("b/f", "a/x/f"), swaps("a/x", "b/x"), swaps("a", "b"),
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if m.isExhaustive {
				syncfixture.SkipInShort(t)
			}

			tree := syncfixture.MustOpenSyncTree(t, t.TempDir())
			runs := 0
			var try func(plan []modelEvent, did []int)
			try = func(plan []modelEvent, did []int) {
				d, wrong := m.scanWith(t, tree, plan)
				runs++
				if d.made < len(plan) || !assert.Empty(t, wrong, "events and when: %v", did) || len(plan) == 2 {
					return
				}
				from := 0
				if len(plan) > 0 {
					from = plan[0].at
				}
				for at := from; at < d.asks; at++ {
					for i, does := range m.events {
						try(append(slices.Clone(plan), modelEvent{at: at, does: does}), append(slices.Clone(did), i, at))
					}
				}
			}
			try(nil, nil)
			t.Log("runs", runs)
		})
	}
}
