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

	grouped := GroupBlockedRetryWork([]RetryWorkRow{
		{RetryWork: RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/b.txt"), "make on OneDrive", "Shared/Docs/b.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
		{RetryWork: RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/a.txt"), "make on OneDrive", "Shared/Docs/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
		{RetryWork: RetryWorkForTest(syncfixture.ItemAt("Shared/Docs/a.txt"), "make on OneDrive", "Shared/Docs/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
		{ScopeKey: syncdomain.SKService()},
		{RetryWork: RetryWorkForTest(syncfixture.ItemAt("ignored.txt"), "make on OneDrive", "ignored.txt", ""), ScopeKey: syncdomain.ScopeKey{}},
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
