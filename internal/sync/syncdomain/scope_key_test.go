package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// Validates: R-2.10.34, R-2.10.61
func TestScopeKey_StringRoundTrip(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		key  ScopeKey
		wire string
	}{
		{"throttle:target:drive", SKThrottleDrive(driveid.New("0000000000000001")), "throttle:target:drive:0000000000000001"},
		{"service", SKService(), "service"},
		{"quota:own", SKQuotaOwn(), "quota:own"},
		{"disk:local", SKDiskLocal(), "disk:local"},
		{"perm:dir:write", SKPermLocalWrite("Documents/Private"), "perm:dir:write:Documents/Private"},
		{"perm:remote:write", SKPermRemoteWrite("Shared/TeamDocs"), "perm:remote:write:Shared/TeamDocs"},
		{"perm:remote:write of the root", SKPermRemoteWrite(""), "perm:remote:write:"},
		{"local read-only", SKLocalReadOnly("media"), SKLocalReadOnly("media").String()},
		{"local read-only root", SKLocalReadOnly(""), SKLocalReadOnly("").String()},
	}

	for _, tt := range tests {
		// String() produces the expected wire format.
		assert.Equal(t, tt.wire, tt.key.String(), "%s String()", tt.name)

		// ParseScopeKey round-trips back to the original key.
		parsed := ParseScopeKey(tt.wire)
		assert.Equal(t, tt.key, parsed, "%s ParseScopeKey round-trip", tt.name)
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

// Validates: R-2.10
func TestScopeKey_IsZero(t *testing.T) {
	t.Parallel()

	assert.True(t, ScopeKey{}.IsZero())
	assert.False(t, SKThrottleDrive(driveid.New("0000000000000001")).IsZero())
	assert.False(t, SKPermLocalWrite("x").IsZero())
}

// Validates: R-2.10
func TestScopeKey_IsGlobal(t *testing.T) {
	t.Parallel()

	assert.False(t, SKThrottleDrive(driveid.New("0000000000000001")).IsGlobal())
	assert.True(t, SKService().IsGlobal())
	assert.False(t, SKQuotaOwn().IsGlobal())
	assert.False(t, SKPermLocalWrite("x").IsGlobal())
	assert.False(t, SKPermRemoteWrite("x").IsGlobal())
	assert.False(t, SKDiskLocal().IsGlobal())
}

// Validates: R-2.10
func TestScopeKey_IssueType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		key  ScopeKey
		want IssueType
	}{
		{SKThrottleDrive(driveid.New("0000000000000001")), IssueRateLimited},
		{SKService(), IssueServiceOutage},
		{SKQuotaOwn(), IssueQuotaExceeded},
		{SKPermLocalRead("x"), IssueLocalReadDenied},
		{SKPermLocalWrite("x"), IssueLocalWriteDenied},
		{SKPermRemoteRead("Shared/TeamDocs"), IssueRemoteReadDenied},
		{SKPermRemoteWrite("Shared/TeamDocs"), IssueRemoteWriteDenied},
		{SKDiskLocal(), IssueDiskFull},
		{ScopeKey{}, ""}, // zero value
	}

	for _, tt := range tests {
		assert.Equal(t, tt.want, tt.key.ConditionType(), "IssueType for %s", tt.key)
	}
}

// Validates: R-2.10
func TestScopeKey_Humanize(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "this drive (rate limited)", SKThrottleDrive(driveid.New("0000000000000001")).Humanize())
	assert.Equal(t, "OneDrive service", SKService().Humanize())
	assert.Equal(t, "this drive storage", SKQuotaOwn().Humanize())
	assert.Equal(t, "local disk", SKDiskLocal().Humanize())
	assert.Equal(t, "Documents/Private", SKPermLocalWrite("Documents/Private").Humanize())
	assert.Equal(t, "Documents/Private", SKPermLocalRead("Documents/Private").Humanize())
	assert.Equal(t, "Shared/TeamDocs", SKPermRemoteWrite("Shared/TeamDocs").Humanize())
	assert.Equal(t, "Shared/TeamDocs", SKPermRemoteRead("Shared/TeamDocs").Humanize())
}

// Validates: R-2.10, R-2.14.1
//
// A folder made on one side is a write on that side alone, so a folder that
// cannot be written on the other holds nothing up.
func TestScopeKey_Blocks(t *testing.T) {
	t.Parallel()

	type does struct{ onOneDrive, content bool }
	upload, download := does{onOneDrive: true, content: true}, does{content: true}
	// A delete, a move or a folder made.
	there, here := does{onOneDrive: true}, does{}
	driveOne := SKThrottleDrive(driveid.New("0000000000000001"))
	for _, tt := range []struct {
		name   string
		key    ScopeKey
		path   string
		target string
		does   does
		want   bool
	}{
		// Global scopes block everything.
		{"drive throttle blocks matching drive", driveOne, "/a.txt", "drive:0000000000000001", upload, true},
		{"drive throttle passes other drive", driveOne, "/a.txt", "drive:0000000000000002", upload, false},
		{"service blocks all", SKService(), "/a.txt", "", upload, true},
		{"service blocks what only this computer does", SKService(), "/a.txt", "", here, true},

		{"disk blocks download", SKDiskLocal(), "/a.txt", "", download, true},
		{"disk passes upload", SKDiskLocal(), "/a.txt", "", upload, false},
		{"disk passes a write without content", SKDiskLocal(), "/a", "", here, false},

		{"quota blocks upload", SKQuotaOwn(), "/a.txt", "", upload, true},
		{"quota passes download", SKQuotaOwn(), "/a.txt", "", download, false},
		{"quota passes a write without content", SKQuotaOwn(), "/a", "", there, false},

		// Observation-owned read boundaries do not participate in runtime scope admission.
		{"perm local read boundary does not block exact dir", SKPermLocalRead("Private"), "Private", "", upload, false},
		{"perm local read boundary does not block subpath", SKPermLocalRead("Private"), "Private/secret.txt", "", download, false},
		{"perm remote read boundary does not block upload", SKPermRemoteRead("Team"), "Team/file.txt", "", upload, false},
		{"perm remote read boundary does not block download", SKPermRemoteRead("Team"), "Team/file.txt", "", download, false},

		{"perm local write blocks download", SKPermLocalWrite("Private"), "Private", "", download, true},
		{"perm local write blocks a write without content", SKPermLocalWrite("Private"), "Private/secret.txt", "", here, true},
		{"perm local write passes upload", SKPermLocalWrite("Private"), "Private/secret.txt", "", upload, false},
		{"perm local write passes a write on OneDrive", SKPermLocalWrite("Private"), "Private/new", "", there, false},
		{"perm local write passes outside", SKPermLocalWrite("Private"), "Public/readme.txt", "", download, false},

		{"perm remote write blocks upload", SKPermRemoteWrite("Team"), "Team/file.txt", "", upload, true},
		{"perm remote write blocks a nested write without content", SKPermRemoteWrite("Team"), "Team/nested/new", "", there, true},
		{"perm remote write passes download", SKPermRemoteWrite("Team"), "Team/file.txt", "", download, false},
		{"perm remote write passes a write here", SKPermRemoteWrite("Team"), "Team/new", "", here, false},
		{"perm remote write passes outside", SKPermRemoteWrite("Team"), "Other/file.txt", "", upload, false},
	} {
		got := tt.key.Blocks(&Touch{Target: tt.target, OneDrive: tt.does.onOneDrive, Content: tt.does.content, Paths: []string{tt.path}})
		assert.Equal(t, tt.want, got, tt.name)
	}
}
