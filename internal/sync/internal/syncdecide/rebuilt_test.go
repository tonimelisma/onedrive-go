package syncdecide

import (
	"testing"
)

// loseStore has a new store take over, whose first look at OneDrive is old.
func (p *play) loseStore(old *Listing) {
	p.sync.loseStore()
	p.sync.serve = old
}

// Validates: R-2.5.8
//
// Sync had deleted the file on OneDrive, by a mistake of the scan, died and
// lost its store. The new store's first look is an old listing that still
// shows the file, so the next one seems to show that the user deleted it.
func TestDecide_ARebuiltStoreThatReadAnOldListingDeletesNothing(t *testing.T) {
	t.Parallel()

	for _, start := range []string{"a", "d/a d/b x"} {
		for seed := range int64(caseSeeds) {
			p := newPlay(t, seed, start)
			old := p.w.sides[OneDrive].list()
			for _, x := range p.w.sides[OneDrive].inside("") {
				p.w.sides[OneDrive].remove(x.id)
			}
			p.w.sides[OneDrive].remember()
			p.loseStore(&old)
			p.syncOnce()
			p.settle()
			p.requireEnd(start, "")
		}
	}
}

// Validates: R-2.5.9
//
// OneDrive's listing is behind its items. Something was deleted there, the store
// was lost, and the first listing of the new one still shows it. The next shows
// it gone, which is no delete of what sync remembers: it is from before.
func TestDecide_ADeleteFromBeforeTheStoreIsNoDelete(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		p := newPlay(t, seed, "d/a d/b x")
		late := p.w.sides[OneDrive].list()
		p.step("onedrive: rm d/a; rm x")
		p.loseStore(&late)
		late.Began = p.sync.since // begun after the store, and behind by the lag
		p.sync.lag, late.Lag = 1, 1
		p.syncOnce()
		p.settle()
		p.requireEnd("d/a d/b x", "")

		p.step("onedrive: rm d/a")
		p.settle()
		p.requireEnd("d/b x", "")
	}
}

// What a new store took in is known: the next delete is the user's.
func TestDecide_ARebuiltStoreDeletesAfterItsFirstLook(t *testing.T) {
	t.Parallel()

	for _, side := range []string{"here", "onedrive"} {
		p := newPlay(t, 1, "d/a d/b x")
		p.loseStore(nil)
		p.syncOnce()
		p.step(side + ": rm d/a; rm x")
		p.settle()
		p.requireEnd("d/b", "d/b>d/b")
	}
}

// Validates: R-2.4.12
//
// The listing is behind: it still shows a file the user removed on OneDrive,
// with the content and, but for its spelling, the name of a new one here. The
// two were never brought together, so the next listing, without it, is no
// delete of the one here.
func TestDecide_AFileOnlyAListingShowedDeletesNothing(t *testing.T) {
	t.Parallel()

	for seed := range int64(caseSeeds) {
		p := newPlay(t, seed, "x")
		p.settle()
		p.step("onedrive: put A =v")
		old := p.w.sides[OneDrive].list()
		p.step("onedrive: rm A")
		p.step("here: put a =v")
		p.sync.serve = &old
		p.sync.refuses = func(*Step) bool { return true } // the new spelling does not arrive
		p.syncOnce()
		p.sync.refuses = func(*Step) bool { return false }
		p.settle()
		p.requireEnd("a=v x", "")
	}
}
