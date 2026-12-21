package syncplan

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// planNewRemoteFiles plans the downloads of count files new on OneDrive in
// mode and returns what the planner logged.
func planNewRemoteFiles(
	t *testing.T, count int, mode syncdomain.SyncMode, issues []syncdomain.ObservationIssueRow,
) []synctest.CapturedRecord {
	t.Helper()

	driveID := driveid.New(syncfixture.EngineTestDriveID)
	comparisons := make([]DecidedComparison, count)
	reconciliations := make([]ReconciliationRow, count)
	remote := make([]syncdomain.RemoteStateRow, count)
	for i := range count {
		name := fmt.Sprintf("f%04d.txt", i)
		comparisons[i] = DecidedComparison{
			ComparisonRow: syncdomain.ComparisonRow{
				Path: name, RemoteType: syncdomain.SideFile,
			},
			ComparisonKind: ComparisonRemoteOnlyCreate,
		}
		reconciliations[i] = ReconciliationRow{
			Path: name, ItemType: syncdomain.ItemTypeFile,
			ComparisonKind: ComparisonRemoteOnlyCreate, ReconciliationKind: ReconcileDownload,
		}
		remote[i] = syncdomain.RemoteStateRow{DriveID: driveID, ItemID: "item-" + name, Path: name, ItemType: syncdomain.ItemTypeFile}
	}
	capture, logger := synctest.NewLogCapture()
	_, err := NewPlanner(logger).PlanCurrentState(
		comparisons, reconciliations, nil, remote, issues, syncfixture.EmptyBaseline(), PlannerMountContext{DriveID: driveID}, mode)
	require.NoError(t, err)

	return capture.Records()
}

func plannerRecordsNamed(records []synctest.CapturedRecord, message string) []synctest.CapturedRecord {
	var out []synctest.CapturedRecord
	for _, record := range records {
		if record.Message == message {
			out = append(out, record)
		}
	}

	return out
}

// Validates: R-6.6.42
func TestPlannerLogsEachActionWithItsDecision(t *testing.T) {
	t.Parallel()

	records := planNewRemoteFiles(t, 1, syncdomain.SyncBidirectional, nil)

	decided := plannerRecordsNamed(records, "planner decided every path")
	require.Len(t, decided, 1)
	assert.Equal(t, map[string]string{"download": "1"}, decided[0].Attrs)
	planned := plannerRecordsNamed(records, "planned action")
	require.Len(t, planned, 1)
	assert.Equal(t, slog.LevelDebug, planned[0].Level)
	assert.Equal(t, map[string]string{
		"index": "0", "action": "download", "path": "f0000.txt", "item_id": "item-f0000.txt",
		"comparison": "remote_only_create", "reconciliation": "download",
	}, planned[0].Attrs)
}

// Validates: R-6.6.42
func TestPlannerLogsWhyAPathGotNoAction(t *testing.T) {
	t.Parallel()

	unreadable := []syncdomain.ObservationIssueRow{{Path: "f0000.txt", IssueType: syncdomain.IssueRemoteReadDenied}}
	tests := []struct {
		name    string
		mode    syncdomain.SyncMode
		issues  []syncdomain.ObservationIssueRow
		message string
		attrs   map[string]string
	}{
		{
			name: "mode does not run it", mode: syncdomain.SyncUploadOnly,
			message: "action left out of the plan",
			attrs: map[string]string{
				"action": "download", "path": "f0000.txt", "because": "sync mode " + syncdomain.SyncUploadOnly.String() + " does not run it",
			},
		},
		{
			name: "side unreadable", mode: syncdomain.SyncBidirectional, issues: unreadable,
			message: "no action planned while a side of the path cannot be read",
			attrs: map[string]string{
				"path": "f0000.txt", "reconciliation": "download", "remote_issue": string(syncdomain.IssueRemoteReadDenied),
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			records := planNewRemoteFiles(t, 1, tt.mode, tt.issues)

			assert.Empty(t, plannerRecordsNamed(records, "planned action"))
			reasons := plannerRecordsNamed(records, tt.message)
			require.Len(t, reasons, 1)
			for key, want := range tt.attrs {
				assert.Equal(t, want, reasons[0].Attrs[key], key)
			}
		})
	}
}

// Validates: R-6.6.42
func TestPlannerBoundsTheActionsItLogs(t *testing.T) {
	t.Parallel()

	planned := planNewRemoteFiles(t, plannedLogLimit+1, syncdomain.SyncBidirectional, nil)
	assert.Len(t, plannerRecordsNamed(planned, "planned action"), plannedLogLimit)
	leftOut := planNewRemoteFiles(t, leftOutLogLimit+1, syncdomain.SyncUploadOnly, nil)
	assert.Len(t, plannerRecordsNamed(leftOut, "action left out of the plan"), leftOutLogLimit)

	for _, records := range [][]synctest.CapturedRecord{planned, leftOut} {
		rest := plannerRecordsNamed(records, "more of these are not logged one by one")
		require.Len(t, rest, 1)
		assert.NotEmpty(t, rest[0].Attrs["total"])
	}
}

// Validates: R-6.6.42
func TestRemovedFromNamesWhatAStepTookOut(t *testing.T) {
	t.Parallel()

	a := syncdomain.Action{Type: syncdomain.ActionUpload, Path: "a"}
	b := syncdomain.Action{Type: syncdomain.ActionDownload, Path: "b"}
	c := syncdomain.Action{Type: syncdomain.ActionUpload, Path: "c"}
	before := []syncdomain.Action{a, b, c}

	assert.Empty(t, removedFrom(before, before))
	assert.Equal(t, []syncdomain.Action{b}, removedFrom(before, []syncdomain.Action{a, c}))
	assert.Equal(t, []syncdomain.Action{b, c}, removedFrom(before, []syncdomain.Action{a}))
	assert.Equal(t, before, removedFrom(before, nil))
}
