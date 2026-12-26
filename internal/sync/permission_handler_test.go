package sync

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func newTestPermHandler(t *testing.T, checker PermissionChecker) (*permissionHandler, string) {
	t.Helper()

	syncRoot := newTestPermSyncRoot(t)

	return newTestPermHandlerIn(t, checker, syncRoot, nil), syncRoot
}

// newTestPermSyncRoot makes the sync folder of a test's permission handler.
func newTestPermSyncRoot(t *testing.T) string {
	t.Helper()

	syncRoot := filepath.Join(t.TempDir(), "sync")
	require.NoError(t, os.MkdirAll(syncRoot, 0o750))

	return syncRoot
}

// newTestPermHandlerIn builds a permission handler over syncRoot whose
// read-only-filesystem probe is readOnlyDir (engineHooks.readOnlyDir; nil is
// the real probe).
func newTestPermHandlerIn(t *testing.T, checker PermissionChecker, syncRoot string, readOnlyDir func(absDir string) bool) *permissionHandler {
	t.Helper()

	hooks := engineHooks{readOnlyDir: readOnlyDir}

	return &permissionHandler{
		store:       syncstoretest.NewTestStore(t),
		permChecker: checker,
		syncTree:    syncfixture.MustOpenSyncTree(t, syncRoot),
		driveID:     driveid.New("test-drive"),
		logger:      synctest.TestLogger(t),
		readOnlyDir: hooks.readOnlyDirProbe(),
	}
}

// Validates: R-2.14.1
func TestPermHandler_Handle403_NilChecker(t *testing.T) {
	t.Parallel()

	ph, _ := newTestPermHandler(t, nil)

	result, err := ph.handle403(t.Context(), syncfixture.EmptySyncedState(), "some/path.txt")
	require.NoError(t, err)
	assert.Equal(t, permissionEvidenceNone, result.Kind)
}

// Validates: R-2.14.1
func TestPermHandler_Handle403_NoPermissionRoot(t *testing.T) {
	t.Parallel()

	checker := &mockPermChecker{perms: map[string][]graph.Permission{}}
	ph, _ := newTestPermHandler(t, checker)

	result, err := ph.handle403(t.Context(), syncfixture.EmptySyncedState(), "unmatched/path.txt")
	require.NoError(t, err)
	assert.Equal(t, permissionEvidenceNone, result.Kind)
}

// Validates: R-2.14.1, R-6.6.28
//
// A failure to read the persisted block scopes is not Debug-logged and
// answered as "no blocked boundaries", which would re-admit writes under a
// read-only remote subtree. It is a store error and is returned.
func TestPermHandler_Handle403_BlockScopeReadFailureIsReturned(t *testing.T) {
	t.Parallel()

	checker := &mockPermChecker{perms: map[string][]graph.Permission{}}
	ph, _ := newTestPermHandler(t, checker)
	ph.store = closedTestStore(t)

	boundaries, err := ph.ActiveRemoteBlockedBoundaries(t.Context())
	require.Error(t, err)
	assert.Nil(t, boundaries)
	assert.Contains(t, err.Error(), "list remote block scopes")

	result, err := ph.handle403(t.Context(), syncfixture.EmptySyncedState(), "some/path.txt")
	require.Error(t, err, "handle403 surfaces the store failure instead of probing as if nothing were blocked")
	assert.Equal(t, permissionEvidenceNone, result.Kind)
}

func TestPermHandler_HandlePermissionCheckError_NotFound(t *testing.T) {
	t.Parallel()

	ph, _ := newTestPermHandler(t, nil)

	result := ph.handlePermissionCheckError(
		graph.ErrNotFound,
		"failed/file.txt",
		"failed",
	)
	assert.NotEqual(t, permissionEvidenceNone, result.Kind)
	assert.Equal(t, permissionEvidenceBoundaryDenied, result.Kind)
	assert.Equal(t, "failed/file.txt", result.TriggerPath)
	assert.Equal(t, "failed", result.BoundaryPath)
	assert.Equal(t, syncdomain.IssueRemoteWriteDenied, result.IssueType)
}

func TestPermHandler_HandlePermissionCheckError_OtherError(t *testing.T) {
	t.Parallel()

	ph, _ := newTestPermHandler(t, nil)

	result := ph.handlePermissionCheckError(
		errors.New("timeout"),
		"failed/file.txt",
		"failed",
	)
	assert.Equal(t, permissionEvidenceNone, result.Kind)
}

func TestPermHandler_HandleLocalPermission_SyncRootInaccessible(t *testing.T) {
	t.Parallel()

	ph, syncRoot := newTestPermHandler(t, nil)

	require.NoError(t, os.Chmod(syncRoot, 0o000))
	r := &syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: "file.txt"},
		ErrMsg:   "permission denied",
	}

	decision := ph.handleLocalPermission(t.Context(), r)

	require.NotEqual(t, permissionEvidenceNone, decision.Kind)
	assert.Equal(t, permissionEvidenceFileDenied, decision.Kind)
	assert.Equal(t, syncdomain.IssueLocalReadDenied, decision.IssueType)
}

// Validates: R-2.10.13
//
// A folder that cannot be read is observation's to find and to clear. A
// failure under it is the file's own, tried again on its own curve: a block
// under a folder that no block scope covers is one nothing ever tries again.
func TestPermHandler_HandleLocalPermission_AnUnreadableFolderIsTheFilesOwnDenial(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root reads a folder without read permission, so nothing is denied")
	}

	ph, syncRoot := newTestPermHandler(t, nil)

	subDir := filepath.Join(syncRoot, "blocked")
	require.NoError(t, os.MkdirAll(subDir, 0o750))
	require.NoError(t, os.Chmod(subDir, 0o000))

	read := ph.handleLocalPermission(t.Context(), &syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.UploadForTest(0), Path: "blocked/file.txt"},
		ErrMsg:   "permission denied",
	})
	assert.Equal(t, localFilePermissionEvidence("blocked/file.txt", syncdomain.IssueLocalReadDenied), read)

	write := ph.handleLocalPermission(t.Context(), &syncexec.Completion{
		StepWork:          &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: "blocked/file.txt"},
		ErrMsg:            "permission denied",
		FailureCapability: syncdomain.PermissionCapabilityLocalWrite,
	})
	assert.Equal(t,
		localDirectoryPermissionEvidence("blocked", "blocked/file.txt", syncdomain.IssueLocalWriteDenied), write,
		"a write into it is refused for the whole folder, whose block scope tries again")
}

func TestPermHandler_HandleLocalPermission_FileLevel(t *testing.T) {
	t.Parallel()

	ph, syncRoot := newTestPermHandler(t, nil)

	subDir := filepath.Join(syncRoot, "accessible")
	require.NoError(t, os.MkdirAll(subDir, 0o750))

	r := &syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: "accessible/file.txt"},
		ErrMsg:   "permission denied",
	}

	decision := ph.handleLocalPermission(t.Context(), r)

	require.NotEqual(t, permissionEvidenceNone, decision.Kind)
	assert.Equal(t, permissionEvidenceFileDenied, decision.Kind)
	assert.Equal(t, "accessible/file.txt", decision.TriggerPath)
}

// Validates: R-2.10.61
func TestPermHandler_HandleLocalPermission_ReadOnlyMountIsOneBoundary(t *testing.T) {
	t.Parallel()

	syncRoot := newTestPermSyncRoot(t)
	mount := filepath.Join(syncRoot, "media")
	require.NoError(t, os.MkdirAll(filepath.Join(mount, "photos", "2026"), 0o750))
	// Everything at or below media/ is on the read-only filesystem.
	ph := newTestPermHandlerIn(t, nil, syncRoot, func(absDir string) bool {
		return absDir == mount || strings.HasPrefix(absDir, mount+string(filepath.Separator))
	})

	evidence := ph.handleLocalPermission(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: "media/photos/2026/a.jpg"},
		Err:      &os.PathError{Op: "open", Path: "a.jpg", Err: syscall.EROFS},
	}))

	assert.Equal(t, permissionEvidenceBoundaryDenied, evidence.Kind)
	assert.Equal(t, "media", evidence.BoundaryPath)
	assert.Equal(t, syncdomain.IssueLocalReadOnly, evidence.IssueType)
	assert.Equal(t, syncdomain.SKLocalReadOnly("media"), syncdomain.PermissionBoundaryScope(evidence.IssueType, evidence.BoundaryPath))
}

// Validates: R-2.10.61
func TestPermHandler_HandleLocalPermission_ReadOnlySyncRootBlocksWholeTree(t *testing.T) {
	t.Parallel()

	syncRoot := newTestPermSyncRoot(t)
	require.NoError(t, os.MkdirAll(filepath.Join(syncRoot, "docs"), 0o750))
	ph := newTestPermHandlerIn(t, nil, syncRoot, func(string) bool { return true })

	evidence := ph.handleLocalPermission(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: "docs/a.txt"},
		Err:      &os.PathError{Op: "open", Path: "a.txt", Err: syscall.EROFS},
	}))

	assert.Equal(t, permissionEvidenceBoundaryDenied, evidence.Kind)
	assert.Empty(t, evidence.BoundaryPath, "the walk stops at the sync root")
	scope := syncdomain.PermissionBoundaryScope(evidence.IssueType, evidence.BoundaryPath)
	assert.True(t, (&syncexec.StepWork{Step: syncexec.DownloadForTest(1), Path: "docs/a.txt"}).BlockedBy(scope))
	assert.True(t, (&syncexec.StepWork{Step: syncexec.LocalDeleteForTest(1), Path: "other/b.txt"}).BlockedBy(scope))
	assert.False(t, (&syncexec.StepWork{Step: syncexec.UploadForTest(1), Path: "docs/a.txt"}).BlockedBy(scope), "uploads only read and keep running")
	assert.True(t, scope.PersistsInBlockScopes(), "a timed trial revalidates the mount")
	assert.Equal(t, syncdomain.IssueLocalReadOnly, scope.ConditionType())
}

// The boundary scope every issue type names for denied-boundary evidence.
// The table must name every declared member, so a new permission condition
// gets its scope on purpose instead of the zero scope a default handed it.
// The zero scope is "no boundary scope": the store refuses blocked work
// without a scope, so boundary evidence of such a type fails loudly, and a
// trial falls back to its own scope.
// Validates: R-2.10.13, R-2.14.1
func TestPermissionBoundaryScope_EveryMemberIsDecided(t *testing.T) {
	t.Parallel()

	const boundary = "Shared/Docs"
	scopeFor := func(issueType syncdomain.IssueType) syncdomain.ScopeKey {
		return syncdomain.PermissionBoundaryScope(issueType, boundary)
	}

	syncfixture.RequireEveryIssueTypeDecided(t, syncfixture.IssueTypeVerdicts(t,
		syncfixture.IssueTypeVerdictGroup[syncdomain.ScopeKey]{Verdict: syncdomain.SKPermLocalRead(boundary), Members: []syncdomain.IssueType{syncdomain.IssueLocalReadDenied}},
		syncfixture.IssueTypeVerdictGroup[syncdomain.ScopeKey]{Verdict: syncdomain.SKPermLocalWrite(boundary), Members: []syncdomain.IssueType{syncdomain.IssueLocalWriteDenied}},
		syncfixture.IssueTypeVerdictGroup[syncdomain.ScopeKey]{Verdict: syncdomain.SKLocalReadOnly(boundary), Members: []syncdomain.IssueType{syncdomain.IssueLocalReadOnly}},
		syncfixture.IssueTypeVerdictGroup[syncdomain.ScopeKey]{Verdict: syncdomain.SKPermRemoteWrite(boundary), Members: []syncdomain.IssueType{syncdomain.IssueRemoteWriteDenied}},
		syncfixture.IssueTypeVerdictGroup[syncdomain.ScopeKey]{
			// A remote read denial is a boundary observation finds, never probe
			// evidence; every other member is not a permission condition.
			Verdict: syncdomain.ScopeKey{},
			Members: []syncdomain.IssueType{
				syncdomain.IssueInvalidFilename, syncdomain.IssuePathTooLong, syncdomain.IssueFileTooLarge, syncdomain.IssueHashError,
				syncdomain.IssueUnauthorized, syncdomain.IssueRemoteReadDenied, syncdomain.IssueRemoteRootNotFound, syncdomain.IssueQuotaExceeded, syncdomain.IssueRateLimited,
				syncdomain.IssueCaseCollision, syncdomain.IssueRemoteNameTwin, syncdomain.IssueDiskFull, syncdomain.IssueServiceOutage,
				syncdomain.IssueFileTooLargeForSpace, syncdomain.IssueLocalNameTooLong, syncdomain.IssueDeletesHeld, syncdomain.IssueLocalUnsyncableReplacement,
				syncdomain.IssueLocalMountBoundary, syncdomain.IssueLocalMountMissing, syncdomain.IssueLocalInterruptedRemoval,
				syncdomain.IssueRemovedFolderKept, syncdomain.IssueLocalFileTooLarge,
				syncdomain.IssueLocalBusy, syncdomain.IssueLocalCallAbandoned, syncdomain.IssueLocalCrossDevice, syncdomain.IssueUnsupportedOperation, syncdomain.IssueMalwareDetected,
				syncdomain.IssueLocalDatabaseOpen, syncdomain.IssueUploadVerification, syncdomain.IssueDownloadIntegrity, syncdomain.IssueRequestTimeout,
				syncdomain.IssueTransientConflict, syncdomain.IssueTransientNotFound, syncdomain.IssueResourceLocked, syncdomain.IssueTransferURLRejected,
			},
		},
	), scopeFor)

	assert.True(t, scopeFor(syncfixture.IssueTypeOutsideTheEnum).IsZero(), "a value outside the enum names no boundary scope")
}

// Validates: R-2.10.61
func TestPermHandler_HandleLocalPermission_ReadOnlyWithWritableParentStaysPerFile(t *testing.T) {
	t.Parallel()

	ph := newTestPermHandlerIn(t, nil, newTestPermSyncRoot(t), func(string) bool { return false })

	evidence := ph.handleLocalPermission(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: &syncexec.StepWork{Step: syncexec.DownloadForTest(0), Path: "bound.txt"},
		Err:      &os.PathError{Op: "open", Path: "bound.txt", Err: syscall.EROFS},
	}))

	assert.Equal(t, permissionEvidenceFileDenied, evidence.Kind)
	assert.Equal(t, syncdomain.IssueLocalReadOnly, evidence.IssueType)
}
