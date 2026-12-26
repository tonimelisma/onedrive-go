package syncfixture

import (
	"slices"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// IssueTypeConstantsInSource returns the value of every IssueType constant
// issue_types.go declares, read from the source, so a table that must name
// every member is checked against the declarations rather than against a
// second hand-kept list.
func IssueTypeConstantsInSource(t *testing.T) []syncdomain.IssueType {
	t.Helper()

	byName := IssueTypeConstantsByName(t)
	members := make([]syncdomain.IssueType, 0, len(byName))
	for _, member := range byName {
		members = append(members, member)
	}
	slices.Sort(members)

	return members
}

// IssueTypeConstantsByName maps the name of every IssueType constant
// issue_types.go declares to its value, read from the source, so a check
// that looks for the constants by name in other source files names exactly
// the declared ones.
func IssueTypeConstantsByName(t *testing.T) map[string]syncdomain.IssueType {
	t.Helper()

	members := make(map[string]syncdomain.IssueType)
	for name, value := range synctest.StringConstantsOfType(t, "internal/sync/syncdomain/issue_types.go", "IssueType") {
		members[name] = syncdomain.IssueType(value)
	}

	return members
}

// IssueTypeOutsideTheEnum is a value no IssueType member has. The stores
// refuse one, so in production only a programming error makes it; the tests
// use it to pin what each per-issue-type decision says about one. It is
// untyped: a package-level IssueType constant, even in a test file, is a
// member to the exhaustive linter.
const IssueTypeOutsideTheEnum = "not_an_issue_type"

// ConditionKeyOutsideTheSet is a value no ConditionKey constant has, untyped
// for the same reason.
const ConditionKeyOutsideTheSet = "not_a_condition_key"
