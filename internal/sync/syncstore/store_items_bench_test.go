package syncstore

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// BenchmarkSaveDecision writes what a first look at a drive takes in.
func BenchmarkSaveDecision(b *testing.B) {
	const items = 5_000
	decision := &syncdecide.Decision{}
	for i := range items {
		item := &syncdecide.Item{Key: syncdecide.Key(i + 1), Type: syncdomain.ItemTypeFile}
		item.Sides[syncdecide.OneDrive] = syncdecide.Held{
			Presence: syncdecide.Has, Place: syncdecide.Place{Name: fmt.Sprintf("file-%05d.txt", i)}, Version: 1,
			Facts: syncdecide.Facts{ID: fmt.Sprintf("item-%05d", i), ETag: "etag", Hash: "hash", Size: 1},
		}
		decision.Items = append(decision.Items, item)
	}
	store := newTestStore(b)
	for b.Loop() {
		require.NoError(b, store.SaveDecision(b.Context(), decision, nil))
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*items), "ns/item")
}
