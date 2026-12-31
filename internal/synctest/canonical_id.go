package synctest

import "github.com/tonimelisma/onedrive-go/internal/driveid"

// CanonicalID is the canonical ID raw spells. It panics when raw spells none, so
// that a table of cases, made before a test runs, can use it too.
func CanonicalID(raw string) driveid.CanonicalID {
	id, err := driveid.NewCanonicalID(raw)
	if err != nil {
		panic(err)
	}

	return id
}
