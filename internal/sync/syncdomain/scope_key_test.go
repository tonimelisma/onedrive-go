package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// Validates: R-2.10.34, R-2.10.61
func TestScopeKey_StringParseRoundTrip(t *testing.T) {
	t.Parallel()

	keys := []ScopeKey{
		SKThrottleDrive(driveid.New("0000000000000001")),
		SKService(),
		SKQuotaOwn(),
		SKPermLocalWrite("/docs"),
		SKPermRemoteWrite(""),
		SKDiskLocal(),
		SKLocalReadOnly("media"),
		SKLocalReadOnly(""),
	}

	for _, key := range keys {
		t.Run(key.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, key, ParseScopeKey(key.String()))
		})
	}
}

func TestParseScopeKey_UnknownReturnsZero(t *testing.T) {
	t.Parallel()

	assert.True(t, ParseScopeKey("not-a-scope").IsZero())
}

// Validates: R-6.8.4
func TestScopeKey_ThrottleTargetAccessors(t *testing.T) {
	t.Parallel()

	driveID := driveid.New("0000000000000001")
	driveKey := SKThrottleDrive(driveID)

	assert.True(t, driveKey.IsThrottleTarget())
	assert.Equal(t, throttleDriveParam(driveID), driveKey.ThrottleTargetKey())

	assert.False(t, SKQuotaOwn().IsThrottleTarget())
}

// Validates: R-6.8.4
func TestScopeKey_ThrottleTargetKeyPanicsForNonTarget(t *testing.T) {
	t.Parallel()

	require.Panics(t, func() {
		_ = SKQuotaOwn().ThrottleTargetKey()
	})
}

// Validates: R-2.10.33
func TestScopeKey_CoveredPath(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "/docs", SKPermLocalWrite("/docs").CoveredPath())
	assert.Equal(t, "/readonly", SKPermRemoteRead("/readonly").CoveredPath())
	assert.Equal(t, "/readonly", SKPermRemoteWrite("/readonly").CoveredPath())
	assert.Empty(t, SKService().CoveredPath())
}

func TestScopeKey_PersistsInBlockScopes(t *testing.T) {
	t.Parallel()

	assert.True(t, SKService().PersistsInBlockScopes())
	assert.True(t, SKQuotaOwn().PersistsInBlockScopes())
	assert.True(t, SKPermLocalWrite("/docs").PersistsInBlockScopes())
	assert.True(t, SKPermRemoteWrite("/readonly").PersistsInBlockScopes())
	assert.False(t, SKPermLocalRead("/docs").PersistsInBlockScopes())
	assert.False(t, SKPermRemoteRead("/readonly").PersistsInBlockScopes())
	assert.False(t, ScopeKey{}.PersistsInBlockScopes())
}

func TestDescribeScopeKey_PermRemoteWrite(t *testing.T) {
	t.Parallel()

	descriptor := DescribeScopeKey(SKPermRemoteWrite("/readonly"))
	assert.Equal(t, scopeFamilyPermRemote, descriptor.Family)
	assert.Equal(t, scopeAccessWrite, descriptor.Access)
	assert.Equal(t, scopeSubjectKindPath, descriptor.SubjectKind)
	assert.Equal(t, "/readonly", descriptor.SubjectValue)
	assert.Equal(t, IssueRemoteWriteDenied, descriptor.DefaultConditionType)
	assert.Equal(t, "/readonly", descriptor.Humanize())
}

func TestDescribeScopeKey_Service(t *testing.T) {
	t.Parallel()

	descriptor := DescribeScopeKey(SKService())
	assert.Equal(t, scopeFamilyService, descriptor.Family)
	assert.Equal(t, scopeAccessNone, descriptor.Access)
	assert.Equal(t, scopeSubjectKindNone, descriptor.SubjectKind)
	assert.Empty(t, descriptor.SubjectValue)
	assert.Equal(t, IssueServiceOutage, descriptor.DefaultConditionType)
	assert.Equal(t, "OneDrive service", descriptor.Humanize())
}
