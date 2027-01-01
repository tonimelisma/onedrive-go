package syncsched

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

func stepAt(makes syncexec.StepMakerForTest, path string) *syncexec.StepWork {
	return &syncexec.StepWork{
		ID:      1,
		Step:    makes(0, "item1"),
		Path:    path,
		DriveID: driveid.New("d"),
	}
}

// Validates: R-2.10.11, R-2.10.15
func TestFindBlockingScope_TargetThrottlePriorityWins(t *testing.T) {
	t.Parallel()

	blocks := []syncdomain.ActiveScope{
		{Key: syncdomain.SKService()},
		{Key: syncdomain.SKThrottleDrive(driveid.New("d"))},
	}

	got := findBlockingScope(blocks, stepAt(syncexec.UploadForTest, "file.txt"), time.Time{})
	assert.Equal(t, syncdomain.SKThrottleDrive(driveid.New("d")), got)
}

// Validates: R-2.10.12
func TestFindBlockingScope_PermDirPrefixMatch(t *testing.T) {
	t.Parallel()

	blocks := []syncdomain.ActiveScope{
		{Key: syncdomain.SKPermLocalWrite("Private")},
	}

	tests := []struct {
		name string
		path string
		want syncdomain.ScopeKey
	}{
		{name: "exact", path: "Private", want: syncdomain.SKPermLocalWrite("Private")},
		{name: "child", path: "Private/sub/file.txt", want: syncdomain.SKPermLocalWrite("Private")},
		{name: "prefix mismatch", path: "PrivateExtra/file.txt", want: syncdomain.ScopeKey{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := findBlockingScope(blocks, stepAt(syncexec.DownloadForTest, tt.path), time.Time{})
			assert.Equal(t, tt.want, got)
		})
	}
}

// Validates: R-2.10.9, R-2.14.2
func TestFindBlockingScope_PermRemote_IsRecursiveDownloadOnly(t *testing.T) {
	t.Parallel()

	scopeKey := syncdomain.SKPermRemoteWrite("Shared/TeamDocs")
	blocks := []syncdomain.ActiveScope{
		{Key: scopeKey},
	}

	tests := []struct {
		name string
		ta   *syncexec.StepWork
		want syncdomain.ScopeKey
	}{
		{
			name: "nested upload blocked",
			ta:   stepAt(syncexec.UploadForTest, "Shared/TeamDocs/nested/file.txt"),
			want: scopeKey,
		},
		{
			name: "nested delete blocked",
			ta:   stepAt(syncexec.RemoteDeleteForTest, "Shared/TeamDocs/nested/file.txt"),
			want: scopeKey,
		},
		{
			name: "download allowed",
			ta:   stepAt(syncexec.DownloadForTest, "Shared/TeamDocs/nested/file.txt"),
			want: syncdomain.ScopeKey{},
		},
		{
			name: "outside subtree allowed",
			ta:   stepAt(syncexec.UploadForTest, "Shared/Other/file.txt"),
			want: syncdomain.ScopeKey{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, findBlockingScope(blocks, tt.ta, time.Time{}))
		})
	}
}

// Validates: R-2.10.17, R-2.10.19
func TestFindBlockingScope_QuotaRouting(t *testing.T) {
	t.Parallel()

	blocks := []syncdomain.ActiveScope{
		{Key: syncdomain.SKQuotaOwn()},
	}

	assert.Equal(t,
		syncdomain.SKQuotaOwn(),
		findBlockingScope(blocks, stepAt(syncexec.UploadForTest, "own.txt"), time.Time{}),
	)
	assert.True(t,
		findBlockingScope(blocks, stepAt(syncexec.DownloadForTest, "own.txt"), time.Time{}).IsZero(),
	)
}

// Validates: R-2.10.9
func TestFindBlockingScope_PrefersMoreSpecificPermissionBoundary(t *testing.T) {
	t.Parallel()

	parent := syncdomain.SKPermRemoteWrite("Shared")
	child := syncdomain.SKPermRemoteWrite("Shared/TeamDocs")
	blocks := []syncdomain.ActiveScope{
		{Key: parent},
		{Key: child},
	}

	got := findBlockingScope(blocks, stepAt(syncexec.UploadForTest, "Shared/TeamDocs/file.txt"), time.Time{})
	assert.Equal(t, child, got, "nested permission scopes should pick the most specific matching boundary")
}

// Validates: R-2.10.9
func TestFindBlockingScope_MoveSourceInsideBlockedSubtreeBlocksMove(t *testing.T) {
	t.Parallel()

	scopeKey := syncdomain.SKPermRemoteWrite("Shared/Blocked")
	step := stepAt(syncexec.RemoteMoveForTest, "Shared/Allowed/destination.txt")
	step.OldPath = "Shared/Blocked/source.txt"

	got := findBlockingScope([]syncdomain.ActiveScope{{Key: scopeKey}}, step, time.Time{})
	assert.Equal(t, scopeKey, got)
}

// Validates: R-2.10
func TestScheduler_AScopeIsReplacedAndEndedByItsKey(t *testing.T) {
	t.Parallel()

	s := newTestScheduler(t, time.Now())
	disk := syncdomain.ActiveScope{Key: syncdomain.SKDiskLocal()}
	service := syncdomain.ActiveScope{Key: syncdomain.SKService()}
	s.PutScope(&service)
	s.PutScope(&disk)
	before := s.Scopes()

	longer := service
	longer.TrialInterval = 30 * time.Second
	s.PutScope(&longer)

	got, ok := s.Scope(syncdomain.SKService())
	require.True(t, ok)
	assert.Equal(t, longer, got)
	assert.Equal(t, []syncdomain.ActiveScope{longer, disk}, s.Scopes())

	s.DropScope(syncdomain.SKService())
	s.DropScope(syncdomain.SKService())
	assert.False(t, s.HasScope(syncdomain.SKService()))
	assert.Equal(t, []syncdomain.ActiveScope{disk}, s.Scopes())
	assert.Equal(t, []syncdomain.ActiveScope{service, disk}, before, "what a caller was given is its own")
}

// Validates: R-2.10.43
func TestFindBlockingScope_DiskLocal_DownloadsOnly(t *testing.T) {
	t.Parallel()

	blocks := []syncdomain.ActiveScope{
		{Key: syncdomain.SKDiskLocal()},
	}

	tests := []struct {
		makes       syncexec.StepMakerForTest
		wantBlocked bool
	}{
		{makes: syncexec.DownloadForTest, wantBlocked: true},
		{makes: syncexec.UploadForTest, wantBlocked: false},
		{makes: syncexec.RemoteDeleteForTest, wantBlocked: false},
		{makes: syncexec.LocalMoveForTest, wantBlocked: false},
	}

	for _, tt := range tests {
		t.Run(stepAt(tt.makes, "").Step.String(), func(t *testing.T) {
			got := findBlockingScope(blocks, stepAt(tt.makes, "file.txt"), time.Time{})
			if tt.wantBlocked {
				assert.Equal(t, syncdomain.SKDiskLocal(), got)
			} else {
				assert.True(t, got.IsZero())
			}
		})
	}
}

// A step that several scopes block waits for the one whose time is the last to
// come, whatever their ranks, and is no trial of a scope while another one has its
// time to come.
//
// Validates: R-2.10.5, R-2.10.7, R-2.10.8
func TestFindBlockingScope_TheLastTimeToComeWins(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 12, 0, 0, 0, time.UTC)
	throttle, service := syncdomain.SKThrottleDrive(driveid.New("d")), syncdomain.SKService()
	at := func(key syncdomain.ScopeKey, in time.Duration, opened bool) syncdomain.ActiveScope {
		return syncdomain.ActiveScope{Key: key, NextTrialAt: now.Add(in), Opened: opened}
	}
	for name, tt := range map[string]struct {
		throttle, service syncdomain.ActiveScope
		trial, want       syncdomain.ScopeKey
	}{
		"the later time":                        {at(throttle, time.Second, false), at(service, time.Minute, false), throttle, service},
		"the later time, the other way round":   {at(throttle, time.Minute, false), at(service, time.Second, false), service, throttle},
		"a time to come before one that came":   {at(throttle, 0, false), at(service, time.Second, false), throttle, service},
		"both came, a trial":                    {at(throttle, -time.Second, false), at(service, 0, false), service, service},
		"both came, no trial":                   {at(throttle, -time.Second, false), at(service, 0, false), syncdomain.ScopeKey{}, throttle},
		"an opened scope has no time to come":   {at(throttle, time.Second, false), at(service, time.Minute, true), service, throttle},
		"a member of one opened beside another": {at(throttle, time.Minute, true), at(service, time.Second, true), service, service},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			work := stepAt(syncexec.UploadForTest, "file.txt")
			work.Trial = tt.trial
			assert.Equal(t, tt.want, findBlockingScope([]syncdomain.ActiveScope{tt.throttle, tt.service}, work, now))
			assert.Equal(t, tt.want, findBlockingScope([]syncdomain.ActiveScope{tt.service, tt.throttle}, work, now))
		})
	}
}
