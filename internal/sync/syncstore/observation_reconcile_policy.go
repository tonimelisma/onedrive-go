package syncstore

import (
	"fmt"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// observationReconcilePlan is what makes the stored issues of a batch's managed
// types match the batch, besides writing the issues it reports. A path has one
// stored issue of each type, so none says what another said before.
type observationReconcilePlan struct {
	// cleared are the issues that go: each is of a managed type, and the
	// batch does not report it.
	cleared []observationIssueKey
	// changesIssues is true when applying the plan leaves a different
	// persisted issue set: a finding appears, disappears, or changes what it
	// says. Every full scan re-reports every persistent finding, and such
	// a re-report is not news the decision needs to hear (R-2.8.21).
	changesIssues bool
}

// observationIssueKey says which issue one is.
type observationIssueKey struct {
	path      string
	issueType syncdomain.IssueType
}

// buildObservationReconcilePlan compares a batch with the stored issues. It
// refuses a batch that reports an issue of a type it does not manage. A batch
// clears only stored rows of its managed types, so such a row would outlive
// every later batch of the same kind that stops reporting it. The error names
// the issue's type and path, so the batch constructor at fault is found from
// the message.
func buildObservationReconcilePlan(
	batch *syncdomain.ObservationFindingsBatch,
	stored []syncdomain.ObservationIssueRow,
) (observationReconcilePlan, error) {
	reported := make(map[observationIssueKey]syncdomain.ObservationIssueRow, len(batch.Issues))
	for i := range batch.Issues {
		issue := &batch.Issues[i]
		if !slices.Contains(batch.ManagedIssueTypes, issue.IssueType) {
			return observationReconcilePlan{}, fmt.Errorf(
				"syncstore: observation findings batch reports issue type %q at %s without managing that type", issue.IssueType, issue.Path)
		}
		key := observationIssueKey{path: issue.Path, issueType: issue.IssueType}
		reported[key] = syncdomain.ObservationIssueRow{
			Path: key.path, IssueType: key.issueType, ScopeKey: issue.ScopeKey, WaitsFor: issue.WaitsFor,
		}
	}

	var plan observationReconcilePlan
	unchanged := 0
	for i := range stored {
		key := observationIssueKey{path: stored[i].Path, issueType: stored[i].IssueType}
		issue, found := reported[key]
		switch {
		case found && issue == stored[i]:
			unchanged++
		case !found && slices.Contains(batch.ManagedIssueTypes, stored[i].IssueType):
			plan.cleared = append(plan.cleared, key)
		}
	}
	plan.changesIssues = len(plan.cleared) > 0 || unchanged < len(reported)

	return plan, nil
}
