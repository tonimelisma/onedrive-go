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

// Validates: R-2.10
func TestScopeKey_BlocksAction(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		key            ScopeKey
		path           string
		throttleTarget string
		actionType     ActionType
		want           bool
	}{
		// Global scopes block everything.
		{"drive throttle blocks matching drive", SKThrottleDrive(driveid.New("0000000000000001")), "/a.txt", "drive:0000000000000001", ActionUpload, true},
		{"drive throttle passes other drive", SKThrottleDrive(driveid.New("0000000000000001")), "/a.txt", "drive:0000000000000002", ActionUpload, false},
		{"service blocks all", SKService(), "/a.txt", "", ActionUpload, true},

		// Disk:local blocks downloads only.
		{"disk blocks download", SKDiskLocal(), "/a.txt", "", ActionDownload, true},
		{"disk passes upload", SKDiskLocal(), "/a.txt", "", ActionUpload, false},

		// Quota blocks uploads regardless of the configured remote root.
		{"quota blocks upload", SKQuotaOwn(), "/a.txt", "", ActionUpload, true},
		{"quota passes download", SKQuotaOwn(), "/a.txt", "", ActionDownload, false},

		// Observation-owned read boundaries do not participate in runtime scope admission.
		{"perm local read boundary does not block exact dir", SKPermLocalRead("Private"), "Private", "", ActionUpload, false},
		{"perm local read boundary does not block subpath", SKPermLocalRead("Private"), "Private/secret.txt", "", ActionDownload, false},
		{"perm local read boundary passes outside", SKPermLocalRead("Private"), "Public/readme.txt", "", ActionUpload, false},

		// Local write blocks local mutations only.
		{"perm local write blocks download", SKPermLocalWrite("Private"), "Private", "", ActionDownload, true},
		{"perm local write blocks local delete", SKPermLocalWrite("Private"), "Private/secret.txt", "", ActionLocalDelete, true},
		{"perm local write passes upload", SKPermLocalWrite("Private"), "Private/secret.txt", "", ActionUpload, false},
		{"perm local write passes outside", SKPermLocalWrite("Private"), "Public/readme.txt", "", ActionUpload, false},

		// Perm:remote blocks remote mutations recursively, but still allows downloads/local-only work.
		{"perm remote write blocks upload", SKPermRemoteWrite("Shared/TeamDocs"), "Shared/TeamDocs/file.txt", "", ActionUpload, true},
		{"perm remote write blocks nested remote delete", SKPermRemoteWrite("Shared/TeamDocs"), "Shared/TeamDocs/nested/file.txt", "", ActionRemoteDelete, true},
		{"perm remote write blocks folder create", SKPermRemoteWrite("Shared/TeamDocs"), "Shared/TeamDocs/newdir", "", ActionFolderCreate, true},
		{"perm remote write passes download", SKPermRemoteWrite("Shared/TeamDocs"), "Shared/TeamDocs/file.txt", "", ActionDownload, false},
		{"perm remote write passes local delete", SKPermRemoteWrite("Shared/TeamDocs"), "Shared/TeamDocs/file.txt", "", ActionLocalDelete, false},
		{"perm remote write passes outside", SKPermRemoteWrite("Shared/TeamDocs"), "Shared/Other/file.txt", "", ActionUpload, false},

		// Observation-owned remote read boundaries do not participate in runtime scope admission.
		{"perm remote read boundary does not block upload", SKPermRemoteRead("Shared/TeamDocs"), "Shared/TeamDocs/file.txt", "", ActionUpload, false},
		{"perm remote read boundary does not block download", SKPermRemoteRead("Shared/TeamDocs"), "Shared/TeamDocs/file.txt", "", ActionDownload, false},
		{"perm remote read boundary passes outside", SKPermRemoteRead("Shared/TeamDocs"), "Shared/Other/file.txt", "", ActionUpload, false},
	}

	for _, tt := range tests {
		got := tt.key.BlocksAction(tt.path, tt.throttleTarget, tt.actionType)
		assert.Equal(t, tt.want, got, tt.name)
	}
}
