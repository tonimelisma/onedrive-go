package syncdecide

import (
	"testing"
)

// loseStore has a new store take over, whose first look at OneDrive is old.
func (p *play) loseStore(old *Listing) {
	p.sync.store, p.sync.next, p.sync.serve = map[Key]Item{}, 1, old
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

// Once both sides were seen twice, a delete is the user's.
func TestDecide_ARebuiltStoreDeletesAfterASecondLook(t *testing.T) {
	t.Parallel()

	for _, side := range []string{"here", "onedrive"} {
		p := newPlay(t, 1, "d/a d/b x")
		p.loseStore(nil)
		p.syncOnce()
		p.syncOnce()
		p.step(side + ": rm d/a; rm x")
		p.settle()
		p.requireEnd("d/b", "d/b>d/b")
	}
}
