package sync

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-6.6.30
func TestFormatWatchConditionBreakdown_UsesUserWords(t *testing.T) {
	t.Parallel()

	summary := watchConditionSummary{
		Counts: []watchConditionCount{
			{Key: syncdomain.ConditionAuthenticationRequired, Count: 1},
			{Key: syncdomain.ConditionRemoteWriteDenied, Count: 2},
		},
		ConditionTotal: 3,
	}

	assert.Equal(t,
		"1 file waiting for sign-in, 2 files in read-only shared folders",
		formatWatchConditionBreakdown(summary),
	)
}

// Validates: R-6.6.30
func TestWatchConditionSummaryFingerprint_IsTheSetOfConditionKinds(t *testing.T) {
	t.Parallel()

	summary := watchConditionSummary{
		Counts: []watchConditionCount{
			{Key: syncdomain.ConditionInvalidFilename, Count: 4},
		},
		ConditionTotal: 4,
	}

	assert.Equal(t, "invalid_filename", watchConditionSummaryFingerprint(summary),
		"counts are left out so a count change alone does not re-report")
}

// Skipped mount points are counted as the folders they are whether or not they
// share one detail, which a mount boundary's always do.
//
// Validates: R-6.6.30
func TestAggregateSkippedText_AMountPointIsCountedAsAFolder(t *testing.T) {
	t.Parallel()

	skipped := []syncdomain.SkippedItem{{Detail: "this folder is a mount point"}, {Detail: "this folder is a mount point"}}
	assert.Equal(t, "2 folders: this folder is a mount point", aggregateSkippedText(syncdomain.IssueLocalMountBoundary, skipped))
	assert.Equal(t, "2 files: this folder is a mount point", aggregateSkippedText(syncdomain.IssueInvalidFilename, skipped))
}

// A key no constant declares is labeled by its own name; what every declared
// key is called is in testdata/issue_kinds.golden.
//
// Validates: R-6.6.30
func TestConditionLabel_AKeyOutsideTheSetIsLabeledByItsName(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "files with not a condition key", conditionLabel(syncfixture.ConditionKeyOutsideTheSet, 2))
}
