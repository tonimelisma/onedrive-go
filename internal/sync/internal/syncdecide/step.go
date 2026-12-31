package syncdecide

import (
	"fmt"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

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

// Step is one operation on one item on one side. It is written down before it
// changes the side (Held.Begun): the next look could not tell its result from a
// change of the user's.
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

// MovesContent reports whether the step brings the side the content of a file.
func (s *Step) MovesContent() bool {
	return s.Type == syncdomain.ItemTypeFile && (s.Kind == Make || s.Kind == Write)
}

// IsConflictCopy tells a conflict copy from a move: what OneDrive does not have
// moves here only to get out of the way.
func (s *Step) IsConflictCopy() bool {
	return s.Kind == Move && s.Side == Here && s.Source.Presence != Has
}

// Task is what a step does, to which item, wherever the item is by now. Two
// steps of one task are two tries at the same thing.
type Task struct {
	Item Key
	Side Side
	Kind StepKind
}

// Task is what the step is a try at.
func (s *Step) Task() Task { return Task{Item: s.Item, Side: s.Side, Kind: s.Kind} }

// Sends reports whether the task sends OneDrive something new: a file, its
// content, or a folder.
func (t Task) Sends() bool { return t.Side == OneDrive && (t.Kind == Make || t.Kind == Write) }

// String is what is done and where.
func (t Task) String() string { return string(t.Kind) + " " + t.Side.String() }

// String is what the step does and where, for a log.
func (s *Step) String() string { return s.Task().String() }

// Result is what a step left on its side.
type Result struct {
	Facts Facts
	// Version is the content the side holds now: Step.Version, or NoContent
	// for an item made and not filled yet.
	Version Version
	At      int64
	// NameLeft is a name the file moved here has kept beside its new one.
	NameLeft *Place
	// BesideNone says of an item made here in the synced folder that nothing stood there any more of
	// what sync knew there.
	BesideNone bool
}

// WentWell is the result of the step when nothing goes wrong, as far as it can be told
// beforehand.
func (s *Step) WentWell() *Result {
	result := &Result{Facts: s.Before.Facts, Version: s.Version}
	switch s.Kind {
	case Delete:
		result.Facts = Facts{}
	case Make, Write:
		result.Facts = s.Source.Facts
		result.Facts.ID = s.Before.Facts.ID
	case Move, SetAside:
		result.Version = s.Before.Version
	}
	if s.Side == OneDrive && result.Facts.ID == "" {
		result.Facts.ID = fmt.Sprintf("new:%d", s.Item)
	}

	return result
}

// After is the item once step has ended with result.
func (i Item) After(step *Step, result *Result) Item { //nolint:gocritic // a copy is the point
	held := i.Sides[step.Side]
	held.Begun, held.Wrote, held.Facts = nil, result.At, result.Facts
	switch step.Kind {
	case Make:
		held.Presence, held.Place, held.Aside, held.Version = Has, step.To, "", result.Version
		held.Unproven = step.To.Parent == Root && (step.Side == OneDrive || result.BesideNone)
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
		held = *i.empty(step.Side)
		held.Facts.ID, held.Wrote = step.Before.Facts.ID, result.At
		// A folder that gave way goes from the other side next, and the decision knew where.
		if other := &i.Sides[step.Side.Other()]; other.Presence == Has {
			held.Presence, held.Place = Gone, other.Place
		}
	}
	i.Sides[step.Side] = held
	i.agree()

	return i
}
