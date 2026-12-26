package cli

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// What `status` says of every condition key, at a drive's own root and at a
// shared folder's; one paragraph per key, then one for a key outside the
// set and one for none.
//
// Validates: R-2.10.4, R-6.8.16
func TestDescribeStoredStatusCondition_TextOfEveryKey(t *testing.T) {
	t.Parallel()

	var keys []syncdomain.ConditionKey
	for _, value := range synctest.StringConstantsOfType(t, "internal/sync/syncdomain/condition_keys.go", "ConditionKey") {
		keys = append(keys, syncdomain.ConditionKey(value))
	}
	slices.SortFunc(keys, func(a, b syncdomain.ConditionKey) int {
		if syncdomain.ConditionKeyLess(a, b) {
			return -1
		}
		return 1
	})
	keys = append(keys, "not_a_condition_key", "")

	var got strings.Builder
	for _, key := range keys {
		fmt.Fprintf(&got, "== %q\n", key)
		for _, where := range []struct {
			name  string
			root  statusStoreRoot
			scope syncdomain.ScopeKey
		}{
			{name: "drive", root: statusStoreRootDrive, scope: syncdomain.SKPermRemoteRead("")},
			{name: "shared folder", root: statusStoreRootSharedFolder, scope: syncdomain.SKPermRemoteRead("")},
			{name: "in a shared folder", root: statusStoreRootSharedFolder, scope: syncdomain.SKPermRemoteRead("a")},
		} {
			text := describeStoredStatusCondition(&syncstore.StoredConditionGroup{ConditionKey: key, ScopeKey: where.scope}, where.root)
			fmt.Fprintf(&got, "%s: %s\n  %s\n  %s\n", where.name, text.Title, text.Reason, text.Action)
		}
	}

	assertGoldenFile(t, "condition_texts.golden", []byte(got.String()))
}
