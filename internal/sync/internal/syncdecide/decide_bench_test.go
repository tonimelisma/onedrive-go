package syncdecide

import (
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

const benchFilesPerFolder = 100

// BenchmarkRecognizeAndDecide decides on a whole drive of 100,000 items:
// nothing changed, and a folder of half the items renamed on one side or the other.
//
// go test ./internal/sync/internal/syncdecide -run '^$' -bench BenchmarkRecognizeAndDecide
func BenchmarkRecognizeAndDecide(b *testing.B) {
	const items = 100_000
	for _, shape := range []string{"steady", "remote-rename", "local-rename"} {
		b.Run(fmt.Sprintf("items=%d/%s", items, shape), func(b *testing.B) {
			known, look := benchDrive(items)
			for side, renamed := range [sides]string{"local-rename", "remote-rename"} {
				if shape == renamed {
					look[side].Entries[0].Name = otherName
				}
			}
			policy := &Policy{Now: time.Unix(1_700_000_000, 0)}
			b.ResetTimer()
			for b.Loop() {
				seen, reads, err := Recognize(known, look)
				require.NoError(b, err)
				require.Empty(b, reads)
				decision, err := Decide(seen, policy)
				require.NoError(b, err)
				require.LessOrEqual(b, len(decision.Items), 1)
			}
		})
	}
}

// benchDrive is a drive that is in sync: folders of benchFilesPerFolder files
// under two top folders.
func benchDrive(items int) (Known, *Look) {
	const at = int64(1_700_000_000_000_000_000)
	known, look := Known{NextKey: 1}, &Look{{Began: at + 2}, {Began: at + 2}}
	add := func(parent Key, name string, kind syncdomain.ItemType, hash string) Key {
		key := known.NextKey
		known.NextKey++
		id := strconv.FormatInt(int64(key), 10)
		up := ""
		if parent != Root {
			up = strconv.FormatInt(int64(parent), 10)
		}
		here := Facts{Hash: hash, Size: 100, ModTime: at, ChangeTime: at, HasIdentity: true}
		here.Identity = synctree.FileIdentity{Device: 1, Inode: uint64(key), BirthTime: at}
		facts := [sides]Facts{here, {ID: id, ETag: "etag-" + id, Hash: hash, Size: 100, ModTime: at}}
		item := Item{Key: key, Type: kind, Agreed: &Agreement{Place: Place{Parent: parent, Name: name}}}
		if kind == syncdomain.ItemTypeFile {
			item.Agreed.Version = 1
		}
		for side := range facts {
			item.Sides[side] = Held{Presence: Has, Place: item.Agreed.Place, Version: item.Agreed.Version, Facts: facts[side]}
			look[side].Entries = append(look[side].Entries, Entry{Ref: id, Parent: up, Name: name, Type: kind, Facts: facts[side]})
		}
		known.Items = append(known.Items, item)

		return key
	}
	for _, top := range []string{"moved", "still"} {
		in := add(Root, top, syncdomain.ItemTypeFolder, "")
		for f := range items / benchFilesPerFolder / 2 {
			folder := add(in, fmt.Sprintf("folder-%05d", f), syncdomain.ItemTypeFolder, "")
			for i := range benchFilesPerFolder {
				add(folder, fmt.Sprintf("file-%03d.txt", i), syncdomain.ItemTypeFile, fmt.Sprintf("hash-%s-%d-%d", top, f, i))
			}
		}
	}

	return known, look
}

// BenchmarkForesee asks beforehand about one name of a drive of 10,000 items: a folder
// of half the items renamed, and every item new on the other side.
//
// go test ./internal/sync/internal/syncdecide -run '^$' -bench BenchmarkForesee
func BenchmarkForesee(b *testing.B) {
	const items = 10_000
	for _, shape := range []string{"rename", "all-new"} {
		b.Run(fmt.Sprintf("items=%d/%s", items, shape), func(b *testing.B) {
			known, look := benchDrive(items)
			look[OneDrive].Entries[0].Name = otherName
			if shape == "all-new" {
				known, look[Here].Entries = Known{NextKey: 1}, nil
			}
			seen, _, err := Recognize(known, look)
			require.NoError(b, err)
			decision, err := Decide(seen, &Policy{Now: time.Unix(1_700_000_000, 0)})
			require.NoError(b, err)
			b.ResetTimer()
			for b.Loop() {
				require.NotEqual(b, Running, Foresee(decision, nil).KeepsHere("moved"))
			}
		})
	}
}
