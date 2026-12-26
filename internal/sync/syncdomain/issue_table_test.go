package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Every IssueType constant and every ConditionKey constant has exactly one row,
// no row is of anything else but the last, and whatever the user is told of has
// all its words. A new kind fails here until it has its row.
//
// Validates: R-6.8.16, R-6.6.30, R-2.10.4
func TestIssueTable_OneRowPerKind(t *testing.T) {
	t.Parallel()

	rowsOfType := make(map[IssueType]int)
	rowsOfKey := make(map[ConditionKey]int)
	var last issueFacts
	for _, facts := range issueTable {
		rowsOfType[facts.issueType]++
		if facts.family != "" {
			rowsOfKey[facts.family]++
			assert.NotEmpty(t, facts.words.Label, "%q has no label", facts.family)
			assert.NotEmpty(t, facts.words.Status.Title, "%q has no title", facts.family)
			assert.NotEmpty(t, facts.words.Status.Reason, "%q has no reason", facts.family)
			assert.NotEmpty(t, facts.words.Status.Action, "%q has no next step", facts.family)
		}
		last = facts
	}

	wantTypes := map[IssueType]int{"": 1}
	for name, value := range synctest.StringConstantsOfType(t, "internal/sync/syncdomain/issue_types.go", "IssueType") {
		wantTypes[IssueType(value)] = 1
		assert.Equal(t, 1, rowsOfType[IssueType(value)], "rows of %s", name)
	}
	assert.Equal(t, wantTypes, rowsOfType)

	wantKeys := make(map[ConditionKey]int)
	for name, value := range synctest.StringConstantsOfType(t, "internal/sync/syncdomain/condition_keys.go", "ConditionKey") {
		wantKeys[ConditionKey(value)] = 1
		assert.Equal(t, 1, rowsOfKey[ConditionKey(value)], "rows of %s", name)
	}
	assert.Equal(t, wantKeys, rowsOfKey)

	assert.Empty(t, last.issueType, "the last row is the one of every value no constant names")
	assert.Equal(t, ConditionUnexpectedCondition, last.family)
}
