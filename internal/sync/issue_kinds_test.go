package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/errclass"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// What sync does with every kind of issue, and what its console says of it.
// The golden file holds one paragraph per IssueType constant, then one for a
// value no constant names and one for no condition; what `status` says is
// condition_texts.golden in internal/cli.
//
// Validates: R-6.8.16, R-6.6.30, R-6.6.28, R-2.4.8, R-2.8.10, R-2.10.4, R-2.10.13, R-2.10.71, R-2.12.6, R-2.14.1, R-6.2.14, R-6.2.15
func TestIssueKinds_WhatSyncDoesAndSaysForEachKind(t *testing.T) {
	t.Parallel()

	kinds := syncfixture.IssueTypeConstantsInSource(t)
	slices.Sort(kinds)
	kinds = append(kinds, syncfixture.IssueTypeOutsideTheEnum, "")

	var got strings.Builder
	for _, kind := range kinds {
		fmt.Fprintf(&got, "== %q\n%s\n", kind, issueKindStory(kind))
	}
	fmt.Fprintf(&got, "== display order\n%s\n", strings.Join(conditionKeysInDisplayOrder(t), "\n"))

	golden := filepath.Join("testdata", "issue_kinds.golden")
	if *updateGolden {
		require.NoError(t, os.WriteFile(golden, []byte(got.String()), 0o600))
	}
	want, err := os.ReadFile(golden) //nolint:gosec // a fixed path under testdata
	require.NoError(t, err)
	assert.Equal(t, string(want), got.String())
}

func issueKindStory(kind syncdomain.IssueType) string {
	var story strings.Builder
	say := func(what string, value any) { fmt.Fprintf(&story, "%s: %v\n", what, value) }

	key, hasFamily := syncdomain.ConditionKeyForIssueType(kind)
	say("member", kind.IsMember())
	say("condition", fmt.Sprintf("%q %v", key, hasFamily))
	say("condition under a service scope", syncdomain.ConditionKeyForStoredCondition(kind, syncdomain.SKService()))
	say("label", conditionLabel(key, 1)+" | "+conditionLabel(key, 2))
	say("skipped, one detail", aggregateSkippedText(kind, []syncdomain.SkippedItem{{Detail: "why"}, {Detail: "why"}}))
	say("skipped, two details", aggregateSkippedText(kind, []syncdomain.SkippedItem{{Detail: "why"}, {Detail: "else"}}))

	line, clearsAlone := blockScopeActivationLine(syncdomain.SKPermRemoteWrite("Shared/A"), kind, "1m")
	say("scope line", line)
	say("scope line at Info", clearsAlone)
	say("clears by itself", syncdomain.ConditionClearsAutomatically(key))
	say("a new one makes the watch summary a warning", watchConditionSummaryAddsActionable(
		watchConditionSummary{Counts: []watchConditionCount{{Key: key, Count: 1}}}, "other"))
	say("a refusal awaits the user", failureAwaitsUser(&syncdomain.ResultDecision{
		Class: errclass.ClassActionable, Persistence: syncdomain.PersistRetryWork, ConditionType: kind, ConditionKey: key,
	}, syncexec.CompletionForTest(&syncexec.Completion{})))

	say("leaves a file unsynced", syncdomain.IssueTypeLeavesFileUnsynced(kind))
	say("root read failure", syncdomain.IssueTypeIsRootReadFailure(kind))
	say("probe's scope at a folder", syncdomain.PermissionBoundaryScope(kind, "a/b").String())
	say("first retry on the durable curve", retryDelayForCondition(kind, nil)(0) == durableRecheckDelay)

	plain := syncdomain.ObservationIssueRow{Path: "a", IssueType: kind}
	unreadFolder := plain
	unreadFolder.ScopeKey = syncdomain.SKPermLocalRead("a")
	truth := syncdomain.NewTruthAvailabilityIndex([]syncdomain.ObservationIssueRow{plain})
	say("truth at its path", fmt.Sprintf("%+v", truth.StatusForPath("a")))
	say("truth beneath it", fmt.Sprintf("%+v", truth.StatusForPath("a/b")))
	say("blocks local truth", syncdomain.ObservationIssueBlocksLocalTruth(kind))
	say("hides what is here", fmt.Sprintf("%v, with a read boundary %v", plain.HidesWhatIsHere(), unreadFolder.HidesWhatIsHere()))
	say("cleared by a full local scan", slices.Contains(syncdomain.LocalObservationManagedIssueTypes(), kind))
	say("cleared by a root observation", slices.Contains(newRemoteObservationFindingsBatch().ManagedIssueTypes, kind))

	return story.String()
}

// conditionKeysInDisplayOrder is every declared key, a key no constant
// declares and the empty key, as user-facing output sorts them.
func conditionKeysInDisplayOrder(t *testing.T) []string {
	t.Helper()

	keys := []syncdomain.ConditionKey{"", syncfixture.ConditionKeyOutsideTheSet}
	for _, value := range synctest.StringConstantsOfType(t, "internal/sync/syncdomain/condition_keys.go", "ConditionKey") {
		keys = append(keys, syncdomain.ConditionKey(value))
	}
	slices.SortFunc(keys, func(a, b syncdomain.ConditionKey) int {
		if syncdomain.ConditionKeyLess(a, b) {
			return -1
		}
		return 1
	})

	inOrder := make([]string, 0, len(keys))
	for _, key := range keys {
		inOrder = append(inOrder, fmt.Sprintf("%q", key))
	}

	return inOrder
}
