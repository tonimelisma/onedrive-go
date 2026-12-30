package syncobserve

import (
	"context"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

// treeReadings is what the folders of a tree held when each was last read, and the proof
// that they all held it at one moment. A disk changes a folder's change time whenever an
// entry comes or goes. So a folder whose change time is what it was when it was read held
// all that time what was read, and when that is so of every folder, the tree looked like
// that at the moment the last reading ended: what none of them holds was nowhere.
type treeReadings struct {
	disk diskTime
	// at are the readings, by the paths the walk came to the folders by.
	at map[string]*folderReading
	// walked are those the walk that is under way came to, which replace at when it ends.
	walked map[string]*folderReading
	// isAnew says that a walk read a folder itself: at says nothing of the tree at one moment.
	isAnew bool
	// isMixed says that a folder was another one when it was read than when the walk met it.
	isMixed bool
	// rounds counts how often settle asked which folders hold.
	rounds int
}

func newTreeReadings(disk diskTime) *treeReadings {
	return &treeReadings{disk: disk, walked: map[string]*folderReading{}}
}

// folderReading is one folder as it was last read.
type folderReading struct {
	folder *synctree.Folder
	// path is the one that the walk came to it by.
	path string
	// info describes the folder as it was read, and entries are what was in it, or err says why
	// that failed.
	info    fs.FileInfo
	entries []fs.DirEntry
	err     error
	// changed is the change time it was read with, and latest the newest one seen, which it
	// has had at least since then.
	changed, latest int64
	since           time.Duration
	// began is when the reading began.
	began time.Duration
}

// settleRounds is how often a scan asks which folders hold, and reads the others again, before
// it gives up: a tree that never rests must not hold up a sync.
const settleRounds = 10

// read is what a walk finds in a folder: what was read before, if it was, and not of another
// folder that a followed link led to then. The first walk keeps no entries: when something is
// missing, every folder is read again.
func (t *treeReadings) read(in *walkedFolder) ([]fs.DirEntry, error) {
	r, isRead := t.at[in.fsPath]
	if !isRead || r.folder.Path() != in.folder.Path() {
		r, t.isAnew = &folderReading{folder: in.folder, path: in.fsPath}, true
		r.read(t.disk)
		t.isMixed = t.isMixed || r.isAnother(in.seen)
	}
	t.walked[in.fsPath] = r
	entries := r.entries
	if t.at == nil {
		r.entries = nil
	}

	return entries, r.err
}

// read reads the folder.
func (r *folderReading) read(disk diskTime) {
	r.began = disk.now()
	r.info, r.entries, r.err = r.folder.Read()
	if r.err != nil {
		r.info, _ = r.folder.Stat() //nolint:errcheck // without one it has no change time
	}
	r.see(r.info, disk)
	r.changed = r.latest
}

// isAnother reports whether another folder was read than the one the walk met. On a disk that
// keeps no birth times only the disk tells: some of these number their folders anew at every look.
func (r *folderReading) isAnother(met synctree.FileIdentity) bool {
	is, known := synctree.IdentityFromFileInfo(r.info)

	return known && met != (synctree.FileIdentity{}) &&
		(is.Device != met.Device || is.BirthTime != 0 && !synctree.SameIdentity(is, met))
}

// see notes the change time that the folder has now, zero when it is not there.
func (r *folderReading) see(info fs.FileInfo, disk diskTime) {
	changed, _ := synctree.ChangeTimeFromFileInfo(info)
	if changed != r.latest || r.since == 0 {
		r.latest, r.since = changed, disk.now()
	}
}

// tick is the most by which a folder's change time can lag: two changes within it can leave
// one time. FAT, the coarsest of all, counts in two seconds, and what keeps whole seconds may be
// a FAT disk behind a network share. Every other time is of a system's clock, which steps by
// 1/100 s at most on Linux and by 1/64 s on Windows, which can be the file server.
func (r *folderReading) tick() time.Duration {
	const fatTick, systemTick = 2 * time.Second, 20 * time.Millisecond
	switch {
	case r.changed == 0: // no time at all
		return 0
	case r.changed%int64(time.Second) == 0:
		return fatTick
	default:
		return systemTick
	}
}

// isHeld reports whether the folder read is still at its place, with the change time it was
// read with. Two folders made in one go have one change time, so that alone says nothing once
// they change places.
func (r *folderReading) isHeld(disk diskTime) bool {
	info, _ := r.folder.Stat() //nolint:errcheck // what is not there has no change time
	r.see(info, disk)
	is, _ := synctree.IdentityFromFileInfo(info)

	return r.latest == r.changed && !r.isAnother(is)
}

// fromLeaves are the readings, each folder after all that are in it. They are asked in this
// order whether they hold: when a folder does, what is in it was at its place when it was asked.
// In another order two folders that change places and back can each be asked while the other's
// content is there, and one is held twice, the other nowhere.
func (t *treeReadings) fromLeaves() []*folderReading {
	return slices.SortedFunc(maps.Values(t.at), func(a, b *folderReading) int { return strings.Compare(b.path, a.path) })
}

// hold reports whether no folder changed since it was read, as far as change times tell.
func (t *treeReadings) hold() bool {
	for _, r := range t.fromLeaves() {
		if !r.isHeld(t.disk) {
			return false
		}
	}

	return true
}

// loose are the folders that changed since they were read, and those whose reading began so
// soon after their last change that another one could have left the same change time.
func (t *treeReadings) loose() []*folderReading {
	var loose []*folderReading
	for _, r := range t.fromLeaves() {
		if !r.isHeld(t.disk) || r.began-r.since < r.tick() {
			loose = append(loose, r)
		}
	}

	return loose
}

// prove has walk go through the tree, and again over what was read each time the folders have
// come to hold still, until it went over folders that all held at one moment, or isDone says that
// what it met needs no such proof. It answers false when the folders never hold still: what the
// walk did not meet can have been in one or another all the time.
func (t *treeReadings) prove(ctx context.Context, walk func() error, isDone func() bool) (bool, error) {
	held := false
	for {
		t.walked, t.isAnew, t.isMixed = map[string]*folderReading{}, false, false
		if err := walk(); err != nil {
			return false, err
		}
		t.at = t.walked
		if held && !t.isAnew || isDone() {
			return true, nil
		}
		if t.rounds == settleRounds {
			return false, nil
		}
		var err error
		if held, err = t.settle(ctx); err != nil {
			return false, err
		}
	}
}

// settle reads the folders again that do not hold, until all do, and reports whether that
// was so before the scan has to give up.
func (t *treeReadings) settle(ctx context.Context) (bool, error) {
	for t.rounds < settleRounds {
		t.rounds++
		loose := t.loose()
		if len(loose) == 0 {
			return true, nil
		}
		until := time.Duration(math.MinInt64)
		for _, r := range loose {
			until = max(until, r.since+r.tick())
		}
		if err := t.disk.wait(ctx, until); err != nil {
			return false, err
		}
		for _, r := range slices.Backward(loose) {
			r.read(t.disk)
		}
	}

	return false, nil
}

// diskTime is the time that goes by for the disk. A test can stop the program's clock, and a
// user can set the system's; this one only goes on.
type diskTime struct {
	now  func() time.Duration
	wait func(ctx context.Context, until time.Duration) error
}

func diskClock() time.Duration {
	var now unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &now) //nolint:errcheck // every system has it; without it nothing would count as held

	return time.Duration(now.Nano())
}

// waitForDisk waits until the disk's clock is at until, and no longer than ctx lasts.
func waitForDisk(ctx context.Context, until time.Duration) error {
	for diskClock() < until {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("wait for the disk's clock: %w", err)
		}
		_, _ = unix.Poll(nil, 1) //nolint:errcheck // a millisecond's sleep that no test's clock ends; the loop asks how long it was
	}

	return nil
}
