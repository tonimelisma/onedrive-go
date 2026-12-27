package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncdecide"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-2.4.10, R-2.4.19
//
// What OneDrive has at the name where a shared folder's folder is waits: for the next
// pass where this sync moves that folder, and for the user where it does not.
func TestGapsOf(t *testing.T) {
	t.Parallel()

	missed := map[syncdecide.Read]bool{{Ref: "item"}: true}
	look := &syncdecide.Look{}
	look[syncdecide.OneDrive].Entries = []syncdecide.Entry{
		{Ref: "docs", Name: "docs", Facts: syncdecide.Facts{ID: "docs"}},
		{Ref: "pics", Parent: "docs", Name: "pics", Facts: syncdecide.Facts{ID: "pics"}},
	}
	for name, tc := range map[string]struct {
		at   string
		kept syncstore.ProtectedPath
		want lookGaps
	}{
		"a folder this sync moves":            {"docs/pics", syncstore.ProtectedPath{There: true}, lookGaps{missed: missed, covered: true}},
		"a folder this sync does not move":    {"docs/pics", syncstore.ProtectedPath{There: true, Fixed: true}, lookGaps{missed: missed, blocked: true}},
		"a name kept for a folder not there":  {"docs/pics", syncstore.ProtectedPath{}, lookGaps{missed: missed}},
		"a folder at a name OneDrive has not": {"docs/other", syncstore.ProtectedPath{There: true, Fixed: true}, lookGaps{missed: missed}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, gapsOf(missed, map[string]syncstore.ProtectedPath{tc.at: tc.kept}, look))
		})
	}
	assert.True(t, lookGaps{blocked: true}.any(), "a name that waits for the user is work left")
}
