package sync

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// randomDisks is a drive in which disks come and go while its user works in what is there.
// Each file has a content of its own, by which the rule is told: what was on OneDrive once is
// there until the user deletes it.
type randomDisks struct {
	*diskDrive

	rnd   *rand.Rand
	disks []string // their folders, wherever they are mounted
	// mounted is the disk at each place of a mount in the synced folder, none for an empty one.
	mounted map[string]string
	made    int
	// deleted are the contents that the user deleted, and seen those that OneDrive has had.
	deleted, seen map[string]bool
	// changed are the places at which a disk came or went since sync ran last, and movedTo has
	// the files that the user moved since, with the folders. Of those, lost are the ones that
	// sync cannot find in a folder that waits: it is on a disk that sync does not go into, or
	// the file is a copy there. They have left the synced folder. The look that finds both at
	// once does not take them for deleted, those after it do.
	changed map[string]bool
	movedTo map[string]string
	lost    map[string]bool
	log     []string
}

const (
	anyMountPoint  = "photos"
	mountPointInIt = "photos/in"
	mountPointUp   = "up/disk"
	renamedUp      = "up2"
)

func newRandomDisks(d *diskDrive, seed uint64) *randomDisks {
	d.t.Helper()
	r := &randomDisks{
		diskDrive: d, rnd: rand.New(rand.NewPCG(seed, 23)), //nolint:gosec // a seeded test
		mounted: map[string]string{}, deleted: map[string]bool{}, seen: map[string]bool{}, changed: map[string]bool{},
		movedTo: map[string]string{}, lost: map[string]bool{},
	}
	for range 3 {
		disk := d.newDisk()
		require.NoError(d.t, os.Mkdir(filepath.Join(disk, "in"), 0o700))
		r.disks = append(r.disks, disk)
		r.make(disk)
	}
	for _, place := range []string{anyMountPoint, mountPointInIt, mountPointUp} {
		r.make(d.mountPoint(place))
	}

	return r
}

// make makes a file with a content of its own in a folder.
func (r *randomDisks) make(folder string) {
	r.t.Helper()
	r.made++
	name := fmt.Sprintf("f%d", r.made)
	require.NoError(r.t, os.WriteFile(filepath.Join(folder, name), []byte("content of "+name), 0o600))
}

// here are the paths of the files, or of the folders, that the user sees.
func (r *randomDisks) here(folders bool) (paths []string) {
	r.t.Helper()
	require.NoError(r.t, filepath.WalkDir(r.root, func(path string, entry fs.DirEntry, err error) error {
		if err == nil && entry.IsDir() == folders && path != r.root && entry.Name() != "keep.txt" {
			paths = append(paths, path)
		}

		return err
	}))

	return paths
}

func (r *randomDisks) any(paths []string) string { return paths[r.rnd.IntN(len(paths))] }

func (r *randomDisks) step() {
	r.t.Helper()
	files, folders := r.here(false), r.here(true)
	switch n := r.rnd.IntN(13); {
	case n < 4:
		r.note("sync")
		r.sync()
		r.check()
	case n < 6:
		r.mountOrUnmount()
	case n < 7:
		folder := r.any(folders)
		r.note("make a file in", folder)
		r.make(folder)
	case n < 8 && len(files) > 0:
		file := r.any(files)
		content, err := os.ReadFile(file) //nolint:gosec // the test's own file
		require.NoError(r.t, err)
		r.note("delete", file)
		r.deleted[string(content)] = true
		require.NoError(r.t, os.Remove(file))
	case n < 9 && len(files) > 0:
		from, to := r.any(files), r.any(folders)
		r.note("move", from, "to", to)
		content, err := os.ReadFile(from) //nolint:gosec // the test's own file
		require.NoError(r.t, err)
		waits := r.isLeftAlone(to)
		isCopy := r.move(from, filepath.Join(to, filepath.Base(from)))
		r.movedTo[string(content)] = to
		r.lost[string(content)] = isCopy || !r.filter.CrossFilesystems
		if waits && r.lost[string(content)] {
			r.deleted[string(content)] = true
		}
	case n < 10:
		r.copyIntoUnmounted()
	case n < 11:
		r.renameUp()
	case n < 12:
		r.removeOrMakeMountPoint()
	default:
		r.reset()
	}
}

// reset forgets all that sync knows.
func (r *randomDisks) reset() {
	r.t.Helper()
	r.note("reset")
	r.resetState()
	for _, place := range []string{anyMountPoint, mountPointInIt, mountPointUp, renamedUp + "/disk"} {
		r.changed[place] = true // nothing is known of it now
	}
}

// removeOrMakeMountPoint removes the empty folder at a place of a mount, or makes one there.
func (r *randomDisks) removeOrMakeMountPoint() {
	r.t.Helper()
	place := r.any([]string{anyMountPoint, mountPointInIt, mountPointUp})
	if r.mounted[place] != "" {
		return
	}
	r.note("remove or make", place)
	if err := os.Remove(r.at(place)); errors.Is(err, fs.ErrNotExist) {
		require.NoError(r.t, os.MkdirAll(r.at(place), 0o700))
	}
}

// mountOrUnmount changes what is at a place of a mount.
func (r *randomDisks) mountOrUnmount() {
	r.t.Helper()
	var places []string
	for _, place := range []string{anyMountPoint, mountPointInIt, mountPointUp, renamedUp + "/disk"} {
		if info, err := os.Lstat(r.at(place)); err == nil && info.IsDir() {
			places = append(places, place)
		}
	}
	if len(places) == 0 {
		return
	}
	place := r.any(places)
	if (r.mounted[place] == "" || r.changed[place]) && r.movedWhereNothingIsSynced(place) || r.movedWhereItWaits() {
		r.note("sync first")
		r.sync()
		r.check()
	}
	r.changed[place] = true
	if r.mounted[place] == "" {
		free := slices.DeleteFunc(slices.Clone(r.disks), func(disk string) bool {
			return slices.Contains(slices.Collect(maps.Values(r.mounted)), disk)
		})
		if len(free) == 0 {
			return
		}
		disk := r.any(free)
		r.note("mount", disk, "at", place)
		for in := range r.mounted {
			if strings.HasPrefix(in, place+"/") { // a mount below would be out of reach of the test
				return
			}
		}
		r.mount(disk, r.at(place))
		r.mounted[place] = disk

		return
	}
	for in := range r.mounted {
		if strings.HasPrefix(in, place+"/") {
			r.note("unmount", in)
			r.unmount(r.at(in))
			delete(r.mounted, in)
		}
	}
	r.note("unmount", place)
	r.unmount(r.at(place))
	delete(r.mounted, place)
}

// movedWhereNothingIsSynced reports whether the user moved a file, since sync ran last, into the
// folder at a place where sync saw nothing: one that was empty then, or that was not there, also
// because a disk came or went at a folder above since. When
// a disk covers it, or it is that of a disk that sync never saw and that goes, nothing says that
// there was something in it (docs/safety.md).
func (r *randomDisks) movedWhereNothingIsSynced(place string) bool {
	r.t.Helper()
	moved := false
	for _, folder := range r.movedTo {
		moved = moved || within(folder, r.at(place))
	}
	synced := true
	for changed := range r.changed {
		synced = synced && !within(r.at(place), r.at(changed))
	}
	for _, file := range r.here(false) {
		content, err := os.ReadFile(file) //nolint:gosec // the test's own file
		require.NoError(r.t, err)
		if _, isMoved := r.movedTo[string(content)]; within(file, r.at(place)) && !isMoved && r.seen[string(content)] {
			return moved && !synced
		}
	}

	return moved
}

// movedWhereItWaits reports whether the user moved a file into a folder that waits, since sync ran
// last: sync has to see it there before the disk comes or goes (docs/safety.md).
func (r *randomDisks) movedWhereItWaits() bool {
	r.t.Helper()
	for _, folder := range r.movedTo {
		if r.isLeftAlone(folder) {
			return true
		}
	}

	return false
}

// copyIntoUnmounted copies what a disk has into the folder that it is not mounted on.
func (r *randomDisks) copyIntoUnmounted() {
	r.t.Helper()
	disk := r.any(r.disks)
	for _, at := range r.mounted {
		if at == disk {
			return
		}
	}
	for _, place := range []string{anyMountPoint, mountPointUp} {
		if entries, err := os.ReadDir(r.at(place)); err == nil && len(entries) == 0 {
			r.note("copy", disk, "to", place)
			require.NoError(r.t, os.CopyFS(r.at(place), os.DirFS(disk)))

			return
		}
	}
}

// renameUp renames the folder that a mount point is in, when nothing is mounted there.
func (r *randomDisks) renameUp() {
	r.t.Helper()
	if r.mounted[mountPointUp] != "" || r.mounted[renamedUp+"/disk"] != "" {
		return
	}
	from, to := "up", renamedUp
	if _, err := os.Lstat(r.at(from)); err != nil {
		from, to = to, from
	}
	r.note("rename", from, "to", to)
	r.move(r.at(from), r.at(to))
}

// isLeftAlone reports whether status says already that the folder, or one that it is in, waits.
func (r *randomDisks) isLeftAlone(folder string) bool {
	r.t.Helper()
	issues, err := r.eng.store.ListObservationIssues(r.t.Context())
	require.NoError(r.t, err)

	return slices.ContainsFunc(issues, func(issue syncdomain.ObservationIssueRow) bool {
		return within(folder, r.at(issue.Path))
	})
}

// move reports whether the file was copied, to another disk, and the first one deleted.
func (r *randomDisks) move(from, to string) (isCopy bool) {
	r.t.Helper()
	if from == to {
		return false
	}
	content, err := os.ReadFile(from) //nolint:gosec // the test's own file
	isFile := err == nil
	err = os.Rename(from, to)
	if err != nil && isFile { // to another disk
		require.NoError(r.t, os.WriteFile(to, content, 0o600)) //nolint:gosec // a path the test made
		require.NoError(r.t, os.Remove(from))

		return true
	}

	return false
}

func (r *randomDisks) note(what ...string) { r.log = append(r.log, strings.Join(what, " ")) }

// check asserts, once sync has run, that OneDrive still has all that the user did not delete.
func (r *randomDisks) check() {
	r.t.Helper()
	have := map[string]bool{}
	for _, content := range r.remote.tree() {
		have[content], r.seen[content] = true, true
	}
	for content := range r.seen {
		if !have[content] && !r.deleted[content] {
			require.Fail(r.t, "deleted on OneDrive by nobody", "%q\n%s", content, strings.Join(r.log, "\n"))
		}
	}
	for content, folder := range r.movedTo {
		if r.lost[content] && r.isLeftAlone(folder) {
			r.deleted[content] = true
		}
	}
	clear(r.changed)
	clear(r.movedTo)
}

func runRandomDisks(d *diskDrive, seed uint64) {
	d.t.Helper()
	d.sync = func() { runScenarioPass(d.t, d.eng) }
	r := newRandomDisks(d, seed)
	r.sync()
	r.check()
	for range 25 {
		r.step()
	}
	r.sync()
	r.check()
}

// randomDiskSeeds is how many histories a test tries, a tenth of that under -short.
func randomDiskSeeds(all uint64) uint64 {
	if testing.Short() {
		return all / 10
	}

	return all
}

// Validates: R-6.2.15, R-2.5.9
//
// Whatever disks are mounted, unmounted and mounted over synced folders, and whatever the
// user does in between, a reset of the sync state too, sync deletes nothing on OneDrive that the
// user did not delete.
func TestRunOnce_RandomDisksDeleteNothing(t *testing.T) {
	t.Parallel()

	for seed := range randomDiskSeeds(60) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			runRandomDisks(newDiskDrive(t, syncdomain.ContentFilterConfig{CrossFilesystems: seed%4 != 0}), seed)
		})
	}
}
