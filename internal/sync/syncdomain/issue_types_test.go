package syncdomain

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.5.6
func TestIssueType_EveryDeclaredConstantIsAMemberAndParses(t *testing.T) {
	t.Parallel()

	seen := make(map[IssueType]struct{})
	for _, value := range synctest.StringConstantsOfType(t, "internal/sync/syncdomain/issue_types.go", "IssueType") {
		member := IssueType(value)
		_, duplicate := seen[member]
		assert.False(t, duplicate, "two IssueType constants share the value %q", member)
		seen[member] = struct{}{}

		assert.True(t, member.IsMember(), "%q is declared but IsMember does not name it", member)
		parsed, err := ParseIssueType(string(member))
		require.NoError(t, err)
		assert.Equal(t, member, parsed)
	}
}

// Validates: R-2.5.6
func TestParseIssueType_RefusesAValueNoMemberHas(t *testing.T) {
	t.Parallel()

	for _, stored := range []string{"", "invalid_name", "Invalid_Filename", "hash_failed"} {
		parsed, err := ParseIssueType(stored)
		require.ErrorContains(t, err, "unknown issue type "+strconv.Quote(stored))
		assert.Empty(t, parsed)
		assert.False(t, IssueType(stored).IsMember(), "%q", stored)
	}
}
