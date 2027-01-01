package syncdomain

import "github.com/tonimelisma/onedrive-go/internal/namekey"

// PlaceChange says what one side did to the place of an item or a shared folder since
// both sides last agreed on it. The greater one is the more the user meant by it.
type PlaceChange int

const (
	PlaceStays PlaceChange = iota
	// PlaceRespelled: another spelling of a name that OneDrive takes for the same.
	PlaceRespelled
	PlaceMoved
)

// ChangeOfPlace is the change that name is to the name agreed on, in the folder agreed on
// or not. Two Unicode forms of one name are one spelling (R-2.13.1).
func ChangeOfPlace(inAgreedFolder bool, name, agreed string) PlaceChange {
	is, was := namekey.Stored(name), namekey.Stored(agreed)
	switch {
	case !inAgreedFolder:
		return PlaceMoved
	case is == was:
		return PlaceStays
	case namekey.Of(is) == namekey.Of(was):
		return PlaceRespelled
	default:
		return PlaceMoved
	}
}

// WinsOverOneDrive reports whether what was done here is what counts, online being what was
// done on OneDrive: OneDrive's does unless it is less (R-2.17.6).
func (here PlaceChange) WinsOverOneDrive(online PlaceChange) bool { return here > online }
