package syncdecide

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// What one side can hold at the matrix's path: nothing, a file with one of
// three contents, or a folder.
const (
	holdsNothing = "-"
	holdsFolder  = "dir"
	matrixName   = "doc"
	// matrixStart is there on both sides, so neither looks empty.
	matrixStart = "keep"
)

// turnInto are the edits that make what a side holds at the matrix's path into
// want. A file saved over a file stays the file; anything else is replaced.
func turnInto(holds, want string) []string {
	var edits []string
	if holds == want {
		return nil
	}
	isFile := func(s string) bool { return s != holdsNothing && s != holdsFolder }
	if holds != holdsNothing && (!isFile(holds) || !isFile(want)) {
		edits = append(edits, "rm "+matrixName)
	}
	switch want {
	case holdsNothing:
	case holdsFolder:
		edits = append(edits, "mkdir "+matrixName)
	default:
		edits = append(edits, "put "+matrixName+" ="+want)
	}

	return edits
}

func matrixEntry(holds string) string {
	switch holds {
	case holdsNothing:
		return ""
	case holdsFolder:
		return matrixName + "/"
	default:
		return matrixName + "=" + holds
	}
}

// matrixEnd is the end the rules give: what one side alone changed, the other
// gets; a change beats a delete; of two changes OneDrive's keeps the name and
// what is here becomes a conflict copy.
func matrixEnd(was, here, there string) string {
	switch {
	case here == was || here == there:
		return matrixEntry(there)
	case there == was || there == holdsNothing:
		return matrixEntry(here)
	case here == holdsNothing:
		return matrixEntry(there)
	case here == holdsFolder:
		return matrixEntry(there) + " " + matrixName + ".conflict-*/"
	default:
		return matrixEntry(there) + " " + matrixName + ".conflict-*=" + here
	}
}

// Validates: R-2.1.1, R-2.1.3, R-2.1.4, R-2.2.6, R-2.2.7, R-2.3.1, R-2.3.6, R-2.4.1, R-2.17.4, R-6.2.1
//
// Every combination of what the last sync, this computer and OneDrive hold at
// one path: 5 times 5 times 3. Where the sides already agree nothing is done
// at all, and an item of OneDrive's that stays is the item it was.
func TestDecide_EveryStateOfOnePath(t *testing.T) {
	t.Parallel()

	all := []string{holdsNothing, "A", "B", "C", holdsFolder}
	for _, was := range []string{holdsNothing, "A", holdsFolder} {
		for _, here := range all {
			for _, there := range all {
				t.Run(fmt.Sprintf("was %s, here %s, there %s", was, here, there), func(t *testing.T) {
					t.Parallel()

					for seed := range int64(caseSeeds) {
						p := newPlay(t, seed, matrixStart+" "+matrixEntry(was))
						p.sync.stable = true
						for side, holds := range map[string]string{"here": here, "onedrive": there} {
							if edits := turnInto(was, holds); len(edits) > 0 {
								p.step(side + ": " + strings.Join(edits, "; "))
							}
						}
						onOneDrive := p.itemAt(matrixName)
						if here == there {
							require.Zero(t, p.syncOnce(), "both sides hold the same")
						}
						p.settle()
						want := matrixEnd(was, here, there)
						p.requireEnd(matrixStart+" "+want, "")
						if there != holdsNothing && strings.HasPrefix(want, matrixName) && (here != holdsNothing || there != was) &&
							strings.HasPrefix(want, matrixEntry(there)) {
							require.Equal(t, onOneDrive, p.itemAt(matrixName), "OneDrive's item stays")
						}
					}
				})
			}
		}
	}
}

// fileState is what a side did to the file "doc" of content "A": where the
// file is then and what is in it.
type fileState struct {
	edits          string
	place, content string
}

func fileStates(to, content string) map[string]fileState {
	return map[string]fileState{
		"left it":          {"", matrixName, "A"},
		"moved it":         {"mv doc doc2", "doc2", "A"},
		"moved it to":      {"mv doc " + to, to, "A"},
		"edited it":        {"put doc =" + content, matrixName, content},
		"moved and edited": {"mv doc " + to + "; put " + to + " =" + content, to, content},
		"deleted it":       {"rm doc", "", ""},
	}
}

// fileEnd is the end the rules give the file, and where OneDrive's item is
// then: OneDrive's move over the one here, a move and an edit both, a change
// over a delete, and of two edits OneDrive's in the item and the one here in a
// file of its own, where it is.
func fileEnd(here, there fileState) (want, item string) {
	was := fileState{place: matrixName, content: "A"}
	unchanged := func(s fileState) bool { return s.place == was.place && s.content == was.content }
	switch {
	case here.place == "" && (there.place == "" || unchanged(there)), there.place == "" && unchanged(here):
		return "", ""
	case here.place == "":
		return there.place + "=" + there.content, there.place
	case there.place == "":
		return here.place + "=" + here.content, ""
	}
	item = here.place
	if there.place != was.place {
		item = there.place
	}
	switch {
	case there.content == was.content:
		return item + "=" + here.content, item
	case here.content == was.content:
		return item + "=" + there.content, item
	case here.place == item:
		return item + "=" + there.content + " " + item + ".conflict-*=" + here.content, item
	default:
		return item + "=" + there.content + " " + here.place + "=" + here.content, item
	}
}

// Validates: R-2.3.1, R-2.17.1, R-2.17.3, R-2.17.6, R-2.17.7
//
// Everything each side can do to one file, against everything the other can.
// Where the filesystem keeps no birth times, a file moved and edited here is a
// deleted one and a new one: nothing proves more.
func TestDecide_EveryMoveAndEditOfOneFile(t *testing.T) {
	t.Parallel()

	for _, births := range []bool{true, false} {
		for didHere, here := range fileStates("doc2", "L") {
			for didThere, there := range fileStates("doc3", "R") {
				if !births && didHere == "moved and edited" && didThere == "moved it" {
					// The engine proves this one, on a file whose identity says who it is:
					// TestRunOnce_AFileMovedAndEditedHereThatOneDriveMovedAlikeStaysOneItem.
					continue
				}
				t.Run(fmt.Sprintf("birth times %v, here %s, there %s", births, didHere, didThere), func(t *testing.T) {
					t.Parallel()

					want, item := fileEnd(here, there)
					if !births && here.place != matrixName && here.content == "L" {
						want, item = fileEnd(fileState{}, there)
						want += " " + here.place + "=" + here.content
					}
					for seed := range int64(caseSeeds) {
						w := newFakeWorld(seed)
						w.noBirthTimes = !births
						p := newPlayOn(t, w, matrixStart+" doc=A")
						p.sync.stable = true
						for side, did := range map[string]string{"here": here.edits, "onedrive": there.edits} {
							if did != "" {
								p.step(side + ": " + did)
							}
						}
						p.settle()
						same := ""
						if item != "" {
							same = "doc>" + item
						}
						p.requireEnd(matrixStart+" "+want, same)
					}
				})
			}
		}
	}
}
