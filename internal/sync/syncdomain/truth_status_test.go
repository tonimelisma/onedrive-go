package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-2.1.3, R-2.10.4
func TestTruthAvailabilityIndex_StatusByPath_ReturnsAvailableStatusForUnblockedPaths(t *testing.T) {
	t.Parallel()

	statuses := NewTruthAvailabilityIndex(nil).StatusByPath([]string{"docs/readme.txt"})
	require.Len(t, statuses, 1)

	status, ok := statuses["docs/readme.txt"]
	require.True(t, ok)
	assert.Empty(t, status.Local)
	assert.Empty(t, status.Remote)
}

// Validates: R-2.1.3, R-2.10.4
func TestTruthAvailabilityIndex_StatusByPath_ReadBoundariesApplyToDescendants(t *testing.T) {
	t.Parallel()

	statuses := NewTruthAvailabilityIndex(
		[]ObservationIssueRow{
			{Path: "Private", IssueType: IssueLocalReadDenied, ScopeKey: SKPermLocalRead("Private")},
			{Path: "Shared", IssueType: IssueRemoteReadDenied, ScopeKey: SKPermRemoteRead("Shared")},
		},
	).StatusByPath(
		[]string{"Private/sub/file.txt", "Shared/Docs/file.txt"},
	)

	localStatus, ok := statuses["Private/sub/file.txt"]
	require.True(t, ok)
	assert.NotEmpty(t, localStatus.Local)
	assert.Empty(t, localStatus.Remote)

	remoteStatus, ok := statuses["Shared/Docs/file.txt"]
	require.True(t, ok)
	assert.NotEmpty(t, remoteStatus.Remote)
	assert.Empty(t, remoteStatus.Local)
}

// Validates: R-2.1.3, R-2.10.4
func TestTruthAvailabilityIndex_StatusForPath_UsesObservationEvidence(t *testing.T) {
	t.Parallel()

	index := NewTruthAvailabilityIndex(
		[]ObservationIssueRow{
			{Path: "blocked-local.txt", IssueType: IssueInvalidFilename},
			{Path: "Shared", IssueType: IssueRemoteReadDenied, ScopeKey: SKPermRemoteRead("Shared")},
		},
	)

	localStatus := index.StatusForPath("blocked-local.txt")
	assert.NotEmpty(t, localStatus.Local)
	assert.Equal(t, IssueInvalidFilename, localStatus.Local)
	assert.Empty(t, localStatus.Remote)

	remoteStatus := index.StatusForPath("Shared/Docs/file.txt")
	assert.NotEmpty(t, remoteStatus.Remote)
	assert.Empty(t, remoteStatus.Local)
}

// The verdict of every issue type on the truth of the path its observation
// issue names, and on OneDrive's truth beneath it. The groups must name every
// declared member, so a new member gets a deliberate verdict here as well as
// in the exhaustive switch.
// Validates: R-6.2.14, R-6.2.15, R-2.12.6
func TestObservationIssueBlocksTruth_VerdictForEveryIssueType(t *testing.T) {
	t.Parallel()

	requireEveryIssueTypeDecided(t, issueTypeVerdicts(t,
		issueTypeVerdictGroup[observationIssueTruthVerdict]{
			// The scan found the path but cannot represent it: unknown, not absent.
			verdict: observationIssueTruthVerdict{blocksLocal: true},
			members: []IssueType{
				IssueInvalidFilename, IssuePathTooLong, IssueFileTooLarge, IssueCaseCollision,
				IssueLocalUnsyncableReplacement, IssueLocalMountBoundary,
			},
		},
		issueTypeVerdictGroup[observationIssueTruthVerdict]{
			// The scan could not read what is there: it may be anything.
			verdict: observationIssueTruthVerdict{blocksLocal: true, unreadHere: true},
			members: []IssueType{IssueHashError, IssueLocalReadDenied, IssueLocalMountMissing},
		},
		issueTypeVerdictGroup[observationIssueTruthVerdict]{
			// OneDrive's side of the path is the unknown one; a folder's subtree
			// is covered by the issue's read scope key, not by its type.
			verdict: observationIssueTruthVerdict{blocksRemote: true},
			members: []IssueType{IssueRemoteReadDenied, IssueRemoteRootNotFound},
		},
		issueTypeVerdictGroup[observationIssueTruthVerdict]{
			// OneDrive keeps two items under the path, so its side of the path
			// and of everything beneath it is unknown; a twin has no scope key.
			verdict: observationIssueTruthVerdict{blocksRemote: true, boundsRemoteSubtree: true},
			members: []IssueType{IssueRemoteNameTwin},
		},
		issueTypeVerdictGroup[observationIssueTruthVerdict]{
			// An internal name the content filter hides from planning on both
			// sides, and runtime conditions that retry_work or a block scope
			// carries and observation never stores.
			verdict: observationIssueTruthVerdict{},
			members: []IssueType{
				IssueLocalInterruptedRemoval, IssueRemovedFolderKept, IssueUnauthorized, IssueRemoteWriteDenied, IssueQuotaExceeded,
				IssueRateLimited, IssueLocalWriteDenied, IssueDiskFull, IssueServiceOutage,
				IssueFileTooLargeForSpace, IssueLocalNameTooLong, IssueLocalReadOnly, IssueDeletesHeld,
				IssueRemoteFolderUnverifiable, IssueLocalFileTooLarge, IssueLocalBusy, IssueLocalCallAbandoned, IssueLocalCrossDevice,
				IssueUnsupportedOperation, IssueMalwareDetected, IssueLocalDatabaseOpen, IssueUploadVerification,
				IssueDownloadIntegrity, IssueRequestTimeout, IssueTransientConflict, IssueTransientNotFound,
				IssueResourceLocked, IssueTransferURLRejected,
			},
		},
	), func(member IssueType) observationIssueTruthVerdict {
		verdict := truthVerdictForIssueType(member)
		assert.Equal(t, verdict.blocksLocal, ObservationIssueBlocksLocalTruth(member), "local truth under %q", member)
		assert.Equal(t, verdict.unreadHere, ObservationIssueIsUnread(member), "unread under %q", member)
		assert.Equal(t, verdict.blocksRemote, observationIssueBlocksRemoteTruth(member), "remote truth under %q", member)

		return verdict
	})

	assert.Equal(t, observationIssueTruthVerdict{blocksLocal: true, unreadHere: true, blocksRemote: true},
		truthVerdictForIssueType(issueTypeOutsideTheEnum),
		"a value outside the enum is unknown on both sides of its path; no read scope key says what subtree it covers")
}

// A remote twin bounds OneDrive's truth of its path and everything beneath
// it by its type, with no scope key; an issue whose type does not bound a
// subtree blocks only its own path.
// Validates: R-2.12.6, R-6.2.14
func TestTruthAvailabilityIndex_OnlyASubtreeBoundingTypeBlocksDescendants(t *testing.T) {
	t.Parallel()

	index := NewTruthAvailabilityIndex([]ObservationIssueRow{
		{Path: "Twins", IssueType: IssueRemoteNameTwin},
		{Path: "Odd", IssueType: issueTypeOutsideTheEnum},
	})

	twinChild := index.StatusForPath("Twins/inner/file.txt")
	assert.NotEmpty(t, twinChild.Remote)
	assert.Equal(t, IssueRemoteNameTwin, twinChild.Remote)
	assert.Empty(t, twinChild.Local)

	oddChild := index.StatusForPath("Odd/file.txt")
	assert.Empty(t, oddChild.Remote)
	assert.Empty(t, oddChild.Local)
}

// A value outside the enum (the store refuses one, so only a programming
// error makes it) leaves the path's local truth unavailable rather than
// readable as absent. Before the type, the switch's default said "not
// blocking" for any string it did not list.
// Validates: R-6.2.14
func TestObservationIssueBlocksLocalTruth_ValueOutsideTheEnumIsUnavailable(t *testing.T) {
	t.Parallel()

	const outsideTheEnum IssueType = issueTypeOutsideTheEnum
	require.False(t, outsideTheEnum.IsMember())
	assert.True(t, ObservationIssueBlocksLocalTruth(outsideTheEnum))
	assert.True(t, ObservationIssueIsUnread(outsideTheEnum))

	status := NewTruthAvailabilityIndex([]ObservationIssueRow{
		{Path: "docs/report.txt", IssueType: outsideTheEnum},
	}).StatusForPath("docs/report.txt")
	assert.NotEmpty(t, status.Local)
	assert.Equal(t, outsideTheEnum, status.Local)
}

// The same value leaves the path's OneDrive truth unavailable too. Remote
// truth blocked by two equality tests would read any value they did not
// name as "not blocking": a remote side that might be absent for a
// reason no member names would be planned from as if it were known.
// Validates: R-6.2.14
func TestObservationIssueBlocksRemoteTruth_ValueOutsideTheEnumIsUnavailable(t *testing.T) {
	t.Parallel()

	const outsideTheEnum IssueType = issueTypeOutsideTheEnum
	require.False(t, outsideTheEnum.IsMember())
	assert.True(t, observationIssueBlocksRemoteTruth(outsideTheEnum))

	index := NewTruthAvailabilityIndex([]ObservationIssueRow{
		{Path: "docs/report.txt", IssueType: outsideTheEnum},
	})
	status := index.StatusForPath("docs/report.txt")
	assert.NotEmpty(t, status.Remote)
	assert.Equal(t, outsideTheEnum, status.Remote)
	assert.NotEmpty(t, status.Local)

	sibling := index.StatusForPath("docs/other.txt")
	assert.Empty(t, sibling.Local, "the value blocks the path it names, not its neighbors")
	assert.Empty(t, sibling.Remote)
}
