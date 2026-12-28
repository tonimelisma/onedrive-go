package syncdecide

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// mount puts disk i on the folder at the path here, with the device number.
func (m *mountsPlay) mount(i int, on string, device uint64) {
	m.t.Helper()
	folder := m.here().find(on)
	require.NotNil(m.t, folder, on)
	m.disks[i].device = device
	m.here().swap(m.disks[i], folder)
}

func (m *mountsPlay) unmount(i int) {
	m.t.Helper()
	require.NotEmpty(m.t, m.disks[i].on)
	m.here().swap(m.disks[i], m.here().things[m.disks[i].on])
}

// The drive of a diskCase has a/m/f, a/m/in/g, a/n/, b/m/, b/k and c/. Disk 0 is mounted on
// a/m with its files, and synced.
const diskCaseDrive = "a/m/f a/m/in/g a/n/ b/m/ b/k c/"

type diskCase struct {
	noBirthTimes bool
	then         func(m *mountsPlay)
	want         string
	wantHere     string
	same         string
	hides        bool
}

// disksInSight have nothing in the folder that is left.
func disksInSight() map[string]diskCase {
	return map[string]diskCase{
		"not mounted": {
			then: func(m *mountsPlay) { m.unmount(0) },
			want: diskCaseDrive, wantHere: "a/m/ a/n/ b/m/ b/k c/", hides: true,
		},
		"back with another device number": {
			then: func(m *mountsPlay) { m.unmount(0); m.settle(); m.mount(0, "a/m", 9) },
			want: diskCaseDrive, wantHere: diskCaseDrive,
		},
		"back with another device number, its own given to another disk": {
			then: func(m *mountsPlay) { m.unmount(0); m.mount(1, "c", 7); m.mount(0, "a/m", 9) },
			want: diskCaseDrive, wantHere: diskCaseDrive,
		},
		"another disk with its numbers elsewhere, no birth times": {
			noBirthTimes: true,
			then:         func(m *mountsPlay) { m.unmount(0); m.mount(1, "c", 7) },
			want:         diskCaseDrive, wantHere: "a/m/ a/n/ b/m/ b/k c/", hides: true,
		},
		"mounted elsewhere": {
			then: func(m *mountsPlay) { m.unmount(0); m.step("here: rm a/m"); m.mount(0, "c", 7) },
			want: "a/n/ b/m/ b/k c/f=a/m/f c/in/g=a/m/in/g", wantHere: "a/n/ b/m/ b/k c/f=a/m/f c/in/g=a/m/in/g",
			same: "a/m/f>c/f a/m/in/g>c/in/g",
		},
		"mounted elsewhere, and its mount point is still there": {
			then: func(m *mountsPlay) { m.unmount(0); m.mount(0, "c", 7) },
			want: "a/m/ a/n/ b/m/ b/k c/f=a/m/f c/in/g=a/m/in/g", wantHere: "a/m/ a/n/ b/m/ b/k c/f=a/m/f c/in/g=a/m/in/g",
			same: "a/m>c a/m/f>c/f a/m/in/g>c/in/g",
		},
		"the folder above renamed while it is not mounted": {
			then: func(m *mountsPlay) { m.unmount(0); m.step("here: mv a d") },
			want: "d/m/f=a/m/f d/m/in/g=a/m/in/g d/n/ b/m/ b/k c/", wantHere: "d/m/ d/n/ b/m/ b/k c/", hides: true,
		},
	}
}

// disksWithContent have something in the folder that is there now, which changes nothing: it
// is not the one that was synced.
func disksWithContent() map[string]diskCase {
	return map[string]diskCase{
		"everything is in the folder below": {
			then: func(m *mountsPlay) {
				m.unmount(0)
				m.step("here: put a/m/f =a/m/f; mkdir a/m/in; put a/m/in/g =a/m/in/g; put a/m/new =new")
			},
			want: diskCaseDrive, wantHere: diskCaseDrive + " a/m/new=new", hides: true,
		},
		"a file is moved into the folder below, and the disk comes back": {
			then: func(m *mountsPlay) {
				m.unmount(0)
				m.settle()
				m.step("here: mv b/k a/m/k; mkdir a/m/new; mv b/m a/m/new/m")
				m.settle()
				m.mount(0, "a/m", 7)
			},
			want: diskCaseDrive, wantHere: "a/m/f a/m/in/g a/n/ b/ c/", // their deletes are held
		},
		"everything is in the folder below, but for what was moved in just before": {
			then: func(m *mountsPlay) {
				m.step("here: mv b/k a/m/k")
				m.unmount(0)
				m.step("here: put a/m/f =a/m/f; mkdir a/m/in; put a/m/in/g =a/m/in/g")
			},
			want: diskCaseDrive, wantHere: "a/m/f a/m/in/g a/n/ b/m/ c/", hides: true,
		},
		"a disk covers a synced folder with nothing in it": {
			then: func(m *mountsPlay) { m.mount(1, "c", 8); m.step("here: put c/new =new") },
			want: diskCaseDrive + " c/new=new", wantHere: diskCaseDrive + " c/new=new",
		},
		"a synced disk with nothing in it goes": {
			then: func(m *mountsPlay) {
				m.mount(1, "c", 8)
				m.settle()
				m.unmount(1)
				m.step("here: put c/new =new")
			},
			want: diskCaseDrive, wantHere: diskCaseDrive + " c/new=new", hides: true,
		},
		"a file is missing in the folder below": {
			then: func(m *mountsPlay) {
				m.unmount(0)
				m.step("here: mkdir a/m/in; put a/m/in/g =a/m/in/g; put a/m/new =new")
			},
			want: diskCaseDrive, wantHere: "a/m/in/g a/m/new=new a/n/ b/m/ b/k c/", hides: true,
		},
		"a file is another one in the folder below": {
			then: func(m *mountsPlay) {
				m.unmount(0)
				m.step("here: put a/m/f =other; mkdir a/m/in; put a/m/in/g =a/m/in/g")
			},
			want: diskCaseDrive, wantHere: "a/m/f=other a/m/in/g a/n/ b/m/ b/k c/", hides: true,
		},
		"a file is where an empty folder was": {
			then: func(m *mountsPlay) {
				m.step("here: rm a/m/in/g")
				m.settle()
				m.unmount(0)
				m.step("here: put a/m/f =a/m/f; put a/m/in =file")
			},
			want: "a/m/f a/m/in/ a/n/ b/m/ b/k c/", wantHere: "a/m/f a/m/in=file a/n/ b/m/ b/k c/", hides: true,
		},
		"everything but what was deleted before is in the folder below": {
			then: func(m *mountsPlay) {
				m.step("here: rm a/m/f")
				m.sync.refuses = func(*Step) bool { return true } // the delete on OneDrive has not run yet
				m.syncOnce()
				m.sync.refuses = func(*Step) bool { return false }
				m.unmount(0)
				m.step("here: mkdir a/m/in; put a/m/in/g =a/m/in/g")
			},
			want: diskCaseDrive, wantHere: "a/m/in/g a/n/ b/m/ b/k c/", hides: true, // the delete waits too
		},
		"a disk covers a synced folder": {
			then: func(m *mountsPlay) { m.mount(1, "b", 8) },
			want: diskCaseDrive, wantHere: "a/m/f a/m/in/g a/n/ b/ c/", hides: true,
		},
		"the synced disk of another folder covers one": {
			then: func(m *mountsPlay) { m.mount(1, "b", 8); m.settle(); m.unmount(1); m.unmount(0); m.mount(0, "b", 7) },
			want: diskCaseDrive, wantHere: "a/m/ a/n/ b/f=a/m/f b/in/g=a/m/in/g c/", hides: true,
		},
		"a disk with everything covers a synced folder": {
			then: func(m *mountsPlay) { m.mount(1, "b", 8); m.step("here: mkdir b/m; put b/k =b/k; put b/new =new") },
			want: diskCaseDrive, wantHere: "a/m/f a/m/in/g a/n/ b/m/ b/k b/new=new c/", hides: true,
		},
		"another synced folder is moved to its place": {
			then: func(m *mountsPlay) { m.unmount(0); m.step("here: rm a/m; mv b a/m") },
			want: diskCaseDrive, wantHere: "a/m/m/ a/m/k=b/k a/n/ c/", hides: true,
		},
		"what was in it is deleted, and the disk goes": {
			then: func(m *mountsPlay) { m.step("here: rm a/m/f"); m.settle(); m.unmount(0) },
			want: "a/m/in/g a/n/ b/m/ b/k c/", wantHere: "a/m/ a/n/ b/m/ b/k c/", hides: true,
		},
	}
}

// foldersMadeAgain are at the place of one whose deletes have not run.
func foldersMadeAgain() map[string]diskCase {
	return map[string]diskCase{
		"its folder is deleted, and made again while the deletes wait": {
			then: func(m *mountsPlay) {
				m.unmount(0)
				m.step("here: rm a/m")
				m.syncOnce()
				m.step("here: mkdir a/m; put a/m/f =a/m/f")
			},
			want: diskCaseDrive, wantHere: "a/m/f a/n/ b/m/ b/k c/", hides: true,
		},
		"a disk is on the new folder at the place of one whose delete has not run": {
			then: func(m *mountsPlay) {
				m.step("here: rm b")
				m.sync.refuses = func(*Step) bool { return true }
				m.syncOnce()
				m.sync.refuses = func(*Step) bool { return false }
				m.step("here: mkdir b")
				m.mount(1, "b", 8)
			},
			want: diskCaseDrive, wantHere: "a/m/f a/m/in/g a/n/ b/ c/", hides: true,
		},
	}
}

// Validates: R-6.2.15
//
// Which folder that a disk came to or went from is the synced one, which only stands in
// front of it, and which has moved.
func TestRecognize_TheFolderOfADiskThatCameOrWent(t *testing.T) {
	t.Parallel()

	cases := disksInSight()
	maps.Copy(cases, disksWithContent())
	maps.Copy(cases, foldersMadeAgain())
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			for seed := range int64(caseSeeds) {
				m := newMountsPlay(t, seed)
				m.w.noBirthTimes, m.w.reuses, m.here().noMounts = c.noBirthTimes, false, false
				m.disks[0].top.number, m.disks[1].top.number = 2, 2
				m.step("here: rm a/m/f; rm a/m/in")
				m.mount(0, "a/m", 7)
				m.step("here: put a/m/f =a/m/f; mkdir a/m/in; put a/m/in/g =a/m/in/g")
				m.sync.loseStore() // what is there now is what is synced
				m.settle()
				m.requireEnd(diskCaseDrive, "")

				c.then(m)
				m.settle()
				m.settle()
				if strings.HasPrefix(c.want, diskCaseDrive) {
					c.same = "a/m>a/m a/m/f>a/m/f a/m/in/g>a/m/in/g b/k>b/k"
				}
				m.requireEnds(c.want, c.wantHere, c.same)
				require.Equal(t, c.hides, len(m.sync.inFront) > 0)
			}
		})
	}
}

// Validates: R-6.2.15
//
// Nothing is decided on a look in which a folder stands in front of a synced one: the
// caller has to mark it first.
func TestDecide_RefusesALookWithAFolderInFrontOfASyncedOne(t *testing.T) {
	t.Parallel()

	const folder = 1 // in benchDrive's order
	known, look := benchDrive(benchFilesPerFolder * 2)
	known.Items[folder].Sides[Here].Facts.Identity.MountTop = true
	ref := look[Here].Entries[folder].Ref
	look[Here].Entries = slices.DeleteFunc(look[Here].Entries, func(e Entry) bool { return e.Parent == ref })
	at := &look[Here].Entries[folder]
	at.Facts.Identity.Inode = 9999

	seen, reads, err := Recognize(known, look)
	require.NoError(t, err)
	require.Empty(t, reads)
	assert.Equal(t, []string{at.Ref}, seen.OutOfSight)
	_, err = Decide(seen, &Policy{})
	require.ErrorIs(t, err, ErrPart)

	at.LeftAlone, at.InFront = true, true
	d, err := decideOn(t, known, look, &Policy{})
	require.NoError(t, err)
	assert.Empty(t, d.Held)
	assert.Empty(t, OpenWork(d, syncdomain.SyncBidirectional).Ready())
}

// Validates: R-6.2.15
//
// The delete of a file is held when that very file is in the folder that stands in front, where
// the user put it back, and not when another one only has its name there.
func TestDecide_ADeletedFileIsHeldOnlyWhenItIsInTheFolderInFront(t *testing.T) {
	t.Parallel()

	for name, isBack := range map[string]bool{"it was put back": true, "another has its name": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			known, look := benchDrive(benchFilesPerFolder * 2)
			folder, file := 1, 0 // in benchDrive's order
			for i := range known.Items {
				if known.Items[i].Type == syncdomain.ItemTypeFile && known.Items[i].Sides[Here].Place.Parent == known.Items[folder].Key {
					file = i
				}
			}
			require.NotZero(t, file)
			deleted := known.Items[file].Key
			known.Items[folder].Sides[Here].Facts.Identity.MountTop = true
			known.Items[file].Sides[Here].Presence = Gone
			at := &look[Here].Entries[folder]
			mounted := at.Facts.Identity
			at.Facts.Identity.Inode, at.LeftAlone, at.InFront = 9999, true, true
			is := slices.IndexFunc(look[Here].Entries, func(e Entry) bool {
				return e.Facts.Identity.Inode == known.Items[file].Sides[Here].Facts.Identity.Inode
			})
			for i := range look[Here].Entries {
				if look[Here].Entries[i].Parent == at.Ref {
					look[Here].Entries[i].LeftAlone = true
				}
			}
			if !isBack {
				look[Here].Entries[is].Facts.Identity.Inode = 9998
			}
			d, err := decideOn(t, known, look, &Policy{})
			require.NoError(t, err)

			// The disk is back, without the file.
			for _, changed := range d.Items {
				known.Items[slices.IndexFunc(known.Items, func(x Item) bool { return x.Key == changed.Key })] = *changed
			}
			at.Facts.Identity, at.LeftAlone, at.InFront = mounted, false, false
			for i := range look[Here].Entries {
				look[Here].Entries[i].LeftAlone = false
			}
			look[Here].Entries = slices.Delete(look[Here].Entries, is, is+1)
			d, err = decideOn(t, known, look, &Policy{})
			require.NoError(t, err)
			steps := OpenWork(d, syncdomain.SyncBidirectional).Ready()
			if isBack {
				assert.Len(t, d.Held, 1)
				assert.Empty(t, steps)

				return
			}
			assert.Empty(t, d.Held)
			require.Len(t, steps, 1)
			assert.Equal(t, deleted, steps[0].Item)
		})
	}
}
