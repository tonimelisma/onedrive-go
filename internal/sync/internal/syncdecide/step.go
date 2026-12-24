package syncdecide

import "github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"

// StepKind is what a step does.
type StepKind string

// The steps. Make makes the item on a side that lacks it: a file with its
// content, or without it where the side takes the two apart (Result.Version).
// When Step.Before.Begun is a move, that move left the file here with a second
// name, Begun.To, which a Move, a SetAside or a Delete takes away as well.
const (
	Make     StepKind = "make"
	Move     StepKind = "move"
	SetAside StepKind = "set aside"
	Write    StepKind = "write"
	Delete   StepKind = "delete"
)

// NeedsNote reports whether the step is written down before it runs
// (Held.Begun): the next look could not tell its result from a change of the
// user's. Both sides agree after a plain move.
func (k StepKind) NeedsNote() bool { return k != Move }

// Step is one operation on one item on one side.
type Step struct {
	Kind StepKind
	Item Key
	Type syncdomain.ItemType
	Side Side
	// Before is what the side must still hold for the step to run.
	Before Held
	// Source is what the other side holds: where content comes from.
	Source Held
	To     Place
	// Version is the content the step leaves on the side.
	Version Version
	// Confirmed says that the user confirmed this delete.
	Confirmed bool
}

// Result is what a step left on its side.
type Result struct {
	Facts Facts
	// Version is the content the side holds now: Step.Version, or NoContent
	// for an item made and not filled yet.
	Version Version
	At      int64
	// NameLeft is a name the file moved here has kept beside its new one.
	NameLeft *Place
}

// After is the item once step has ended with result.
func (i Item) After(step *Step, result *Result) Item { //nolint:gocritic // a copy is the point
	held := i.Sides[step.Side]
	held.Begun, held.Wrote, held.Facts = nil, result.At, result.Facts
	switch step.Kind {
	case Make:
		held.Presence, held.Place, held.Version = Has, step.To, result.Version
	case Move:
		held.Place, held.Aside = step.To, ""
		if result.NameLeft != nil {
			held.Begun = &Begun{Kind: Move, To: *result.NameLeft, At: result.At}
			if step.Before.Aside != "" { // a temporary name stays one
				held.Begun.Kind = SetAside
			}
		}
	case SetAside:
		held.Aside = step.To.Name
	case Write:
		held.Version = result.Version
	case Delete:
		held = Held{Facts: Facts{ID: step.Before.Facts.ID}, Wrote: result.At}
		if other := &i.Sides[step.Side.Other()]; other.Presence == Has { // which goes next
			held.Presence, held.Place = Gone, step.Before.Place
		} else if other.Presence == Gone {
			*other = Held{Facts: Facts{ID: other.Facts.ID}, Wrote: other.Wrote}
		}
	}
	i.Sides[step.Side] = held
	i.agree()

	return i
}
