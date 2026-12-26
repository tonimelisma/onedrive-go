package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// Validates: R-2.14.3, R-6.8.16
func TestConditionKeyForStoredCondition_RepresentativeMappings(t *testing.T) {
	t.Parallel()

	assert.Equal(t, ConditionInvalidFilename,
		ConditionKeyForStoredCondition(IssueInvalidFilename, ScopeKey{}))
	assert.Equal(t, ConditionRemoteWriteDenied,
		ConditionKeyForStoredCondition(IssueRemoteWriteDenied, ScopeKey{}))
	assert.Equal(t, ConditionServiceOutage,
		ConditionKeyForStoredCondition("", SKService()))
	assert.Equal(t, ConditionQuotaExceeded,
		ConditionKeyForStoredCondition("", SKQuotaOwn()))
	assert.Equal(t, ConditionRateLimited,
		ConditionKeyForStoredCondition("", SKThrottleDrive(driveid.New("0000000000000001"))))
	assert.Equal(t, ConditionUnexpectedCondition,
		ConditionKeyForStoredCondition("", ScopeKey{Kind: ScopeKeyKind(99)}))
	assert.Empty(t, ConditionKeyForStoredCondition("", ScopeKey{}))
}

// A condition no IssueType member names is a defect the stores refuse, so it
// is the unexpected condition even under a scope that has a condition of its
// own: taking the scope's would file the defect under a condition it is not.
// Validates: R-6.8.16
func TestConditionKeyForStoredCondition_ValueOutsideTheEnumIsUnexpectedUnderAnyScope(t *testing.T) {
	t.Parallel()

	require.False(t, IssueType(issueTypeOutsideTheEnum).IsMember())

	for _, scopeKey := range []ScopeKey{{}, SKQuotaOwn(), SKService(), {Kind: ScopeKeyKind(99)}} {
		assert.Equal(t, ConditionUnexpectedCondition, ConditionKeyForStoredCondition(issueTypeOutsideTheEnum, scopeKey),
			"under scope %q", scopeKey.String())
	}
}

// Validates: R-2.10.4, R-6.8.16
func TestConditionKeyLess_UsesCanonicalDisplayOrder(t *testing.T) {
	t.Parallel()

	assert.True(t, ConditionKeyLess(ConditionAuthenticationRequired, ConditionRemoteWriteDenied))
	assert.True(t, ConditionKeyLess(ConditionRemoteWriteDenied, ConditionInvalidFilename))
	assert.True(t, ConditionKeyLess(ConditionUnexpectedCondition, ConditionKey("zzz_custom")))
	assert.True(t, ConditionKeyLess(ConditionKey("aaa_custom"), ConditionKey("zzz_custom")))
	assert.False(t, ConditionKeyLess(ConditionKey("zzz_custom"), ConditionUnexpectedCondition))
}
