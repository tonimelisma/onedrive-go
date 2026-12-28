package syncstore

import (
	"fmt"
	"slices"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// observationReconcilePlan is what makes the stored issues of a batch's managed
// types match the batch, besides writing the issues it reports. A path has one
// stored issue, so what is written replaces the one before, whatever its type.
type observationReconcilePlan struct {
	// cleared are the paths whose issue goes: it is of a managed type, and the
	// batch reports nothing there.
	cleared []string
	// changesIssues is true when applying the plan leaves a different
	// persisted issue set: a finding appears, disappears, or changes type or
	// scope. Every full scan re-reports every persistent finding, and such
	// a re-report is not news the decision needs to hear (R-2.8.21).
	changesIssues bool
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
	reported := make(map[string]syncdomain.ObservationIssueRow, len(batch.Issues))
	for i := range batch.Issues {
		issue := &batch.Issues[i]
		if !slices.Contains(batch.ManagedIssueTypes, issue.IssueType) {
			return observationReconcilePlan{}, fmt.Errorf(
				"syncstore: observation findings batch reports issue type %q at %s without managing that type", issue.IssueType, issue.Path)
		}
		reported[issue.Path] = syncdomain.ObservationIssueRow{Path: issue.Path, IssueType: issue.IssueType, ScopeKey: issue.ScopeKey}
	}

	var plan observationReconcilePlan
	unchanged := 0
	for i := range stored {
		issue, found := reported[stored[i].Path]
		switch {
		case found && issue == stored[i]:
			unchanged++
		case !found && slices.Contains(batch.ManagedIssueTypes, stored[i].IssueType):
			plan.cleared = append(plan.cleared, stored[i].Path)
		}
	}
	plan.changesIssues = len(plan.cleared) > 0 || unchanged < len(reported)

	return plan, nil
}
