package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-2.1.3, R-2.10.4
func TestTruthAvailabilityIndex_ReadBoundariesApplyToDescendants(t *testing.T) {
	t.Parallel()

	assert.Zero(t, NewTruthAvailabilityIndex(nil).StatusForPath("docs/readme.txt"), "nothing is out of sight")
	index := NewTruthAvailabilityIndex([]ObservationIssueRow{
		{Path: "Private", IssueType: IssueLocalReadDenied, ScopeKey: SKPermLocalRead("Private")},
		{Path: "Shared", IssueType: IssueRemoteReadDenied, ScopeKey: SKPermRemoteRead("Shared")},
	})

	here := index.StatusForPath("Private/sub/file.txt")
	assert.NotEmpty(t, here.Local)
	assert.Empty(t, here.Remote)
	there := index.StatusForPath("Shared/Docs/file.txt")
	assert.NotEmpty(t, there.Remote)
	assert.Empty(t, there.Local)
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
	assert.Equal(t, []IssueType{IssueInvalidFilename}, localStatus.Local)
	assert.Empty(t, localStatus.Remote)

	remoteStatus := index.StatusForPath("Shared/Docs/file.txt")
	assert.NotEmpty(t, remoteStatus.Remote)
	assert.Empty(t, remoteStatus.Local)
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
	assert.Equal(t, []IssueType{IssueRemoteNameTwin}, twinChild.Remote)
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

	status := NewTruthAvailabilityIndex([]ObservationIssueRow{
		{Path: "docs/report.txt", IssueType: outsideTheEnum},
	}).StatusForPath("docs/report.txt")
	assert.NotEmpty(t, status.Local)
	assert.Equal(t, []IssueType{outsideTheEnum}, status.Local)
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
	assert.Equal(t, []IssueType{outsideTheEnum}, status.Remote)
	assert.NotEmpty(t, status.Local)

	sibling := index.StatusForPath("docs/other.txt")
	assert.Empty(t, sibling.Local, "the value blocks the path it names, not its neighbors")
	assert.Empty(t, sibling.Remote)
}
