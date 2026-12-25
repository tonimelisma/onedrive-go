package syncstore

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.47
func TestGroupBlockedRetryWork_GroupsAndNormalizesPaths(t *testing.T) {
	t.Parallel()

	grouped := GroupBlockedRetryWork([]syncdomain.RetryWorkRow{
		{ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs"), Item: syncfixture.ItemAt("Shared/Docs/b.txt"), Path: "Shared/Docs/b.txt"},
		{ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs"), Item: syncfixture.ItemAt("Shared/Docs/a.txt"), Path: "Shared/Docs/a.txt"},
		{ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs"), Item: syncfixture.ItemAt("Shared/Docs/a.txt"), Path: "Shared/Docs/a.txt"},
		{ScopeKey: syncdomain.SKService(), Path: ""},
		{ScopeKey: syncdomain.ScopeKey{}, Item: syncfixture.ItemAt("ignored.txt"), Path: "ignored.txt"},
	})

	assert.Equal(t, map[syncdomain.ScopeKey]blockedRetryGroup{
		syncdomain.SKPermRemoteWrite("Shared/Docs"): {
			Count: 3,
			Paths: []string{"Shared/Docs/a.txt", "Shared/Docs/b.txt"},
		},
		syncdomain.SKService(): {
			Count: 1,
			Paths: nil,
		},
	}, grouped)
}
