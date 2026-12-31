package syncdecide

import (
	"errors"
	"fmt"
)

// ErrBroken says that a decision does not hold together. It is a bug: nothing
// of it is saved and no step of it runs.
var ErrBroken = errors.New("the decision does not hold together")

func broken(x *row, problem string) error {
	return fmt.Errorf("decide item %d (%q in %d): %s: %w", x.Key, x.want.Place.Name, x.want.Place.Parent, problem, ErrBroken)
}

// check proves the decision before anything of it is saved: what lives belongs
// somewhere, every folder something belongs in lives, none is inside itself, no two
// living items that need one (needsName) have one name, and some side holds every content that is wanted.
func (d *decider) check() error {
	names := make(map[slot]Key, len(d.names))
	for _, x := range d.rows {
		if !x.lives {
			continue
		}
		if x.want.Place.Name == "" {
			return broken(x, "it belongs nowhere")
		}
		if x.needsName() {
			at := slotOf(x.want.Place)
			if other, taken := names[at]; taken && !x.held {
				return broken(x, fmt.Sprintf("item %d belongs at the same name", other))
			}
			names[at] = x.Key
		}
		if err := d.checkFolders(x); err != nil {
			return err
		}
		if x.isFile() && !x.frozen && !x.held && !x.isWritten(Here) && !x.isWritten(OneDrive) {
			return broken(x, "no side holds the content it should have")
		}
	}

	return nil
}

// checkPart refuses a decision that what was left out could have changed: one
// that puts an item in a folder, or takes it away, without everything that has
// a name there, or that ends a folder without everything in it.
func (d *decider) checkPart() error {
	for _, x := range d.rows {
		here, there := &x.Sides[Here], &x.Sides[OneDrive]
		if here.Presence == Has && there.Presence == Has && here.Place == x.want.Place && there.Place == x.want.Place {
			continue
		}
		if d.known.SettledIn[x.Key] > 0 && (here.Presence != Has || there.Presence != Has) {
			return fmt.Errorf("decide item %d: %d things in it: %w", x.Key, d.known.SettledIn[x.Key], ErrPart)
		}
		for _, folder := range x.folders() {
			if n := d.known.SettledIn[folder]; n > 0 {
				return fmt.Errorf("decide item %d: %d things beside it in %d: %w", x.Key, n, folder, ErrPart)
			}
		}
	}

	return nil
}

func (d *decider) checkFolders(x *row) error {
	for at, steps := x.want.Place.Parent, 0; at != Root; steps++ {
		up := d.by[at]
		switch {
		case up == nil || up.isFile():
			return broken(x, "it belongs in a file, or in a folder nobody knows")
		case steps > len(d.rows):
			return broken(x, "its folder is inside itself")
		case !up.lives && !x.held && !x.frozen:
			return broken(x, "its folder does not live")
		case up.later: // what is in it waits with it
			return nil
		}
		at = up.want.Place.Parent
	}

	return nil
}
