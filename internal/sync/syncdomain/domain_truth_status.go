package syncdomain

// truthAvailabilityIndex is the raw derived view over observation issues used
// to answer current-truth availability questions for one observation snapshot.
type truthAvailabilityIndex struct {
	observationByPath    map[string]ObservationIssueRow
	localReadBoundaries  []readBoundary
	remoteReadBoundaries []readBoundary
}

// readBoundary is an issue that makes one side of a whole subtree unknown.
type readBoundary struct {
	covers    string // the path of the subtree
	issueType IssueType
}

func NewTruthAvailabilityIndex(observationIssues []ObservationIssueRow) truthAvailabilityIndex {
	return truthAvailabilityIndex{
		observationByPath:    truthBlockingObservationByPath(observationIssues),
		localReadBoundaries:  truthReadBoundaryIssues(observationIssues, true),
		remoteReadBoundaries: truthReadBoundaryIssues(observationIssues, false),
	}
}

// StatusForPath returns the raw local/remote truth availability for one path.
func (index truthAvailabilityIndex) StatusForPath(path string) PathTruthStatus {
	return pathTruthStatusForPath(path, index.observationByPath, index.localReadBoundaries, index.remoteReadBoundaries)
}

func truthBlockingObservationByPath(observationIssues []ObservationIssueRow) map[string]ObservationIssueRow {
	observationByPath := make(map[string]ObservationIssueRow, len(observationIssues))
	for i := range observationIssues {
		if !observationIssueBlocksTruth(observationIssues[i].IssueType) {
			continue
		}
		observationByPath[observationIssues[i].Path] = observationIssues[i]
	}

	return observationByPath
}

func pathTruthStatusForPath(
	path string,
	observationByPath map[string]ObservationIssueRow,
	localReadBoundaries []readBoundary,
	remoteReadBoundaries []readBoundary,
) PathTruthStatus {
	observationIssue, hasObservationIssue := observationByPath[path]
	localBoundary, hasLocalBoundary := mostSpecificObservationReadBoundary(path, localReadBoundaries)
	remoteBoundary, hasRemoteBoundary := mostSpecificObservationReadBoundary(path, remoteReadBoundaries)

	var status PathTruthStatus
	switch {
	case hasLocalBoundary:
		status.Local = localBoundary.issueType
	case hasObservationIssue && ObservationIssueBlocksLocalTruth(observationIssue.IssueType):
		status.Local = observationIssue.IssueType
	}

	switch {
	case hasRemoteBoundary:
		status.Remote = remoteBoundary.issueType
	case hasObservationIssue && observationIssueBlocksRemoteTruth(observationIssue.IssueType):
		status.Remote = observationIssue.IssueType
	}

	return status
}

func observationIssueBlocksTruth(issueType IssueType) bool {
	verdict := truthVerdictForIssueType(issueType)
	return verdict.blocksLocal || verdict.blocksRemote
}

// observationIssueTruthVerdict is what an observation issue of one type says
// about the truth of the path it names: which side of the path is unknown
// rather than absent, and whether OneDrive's side of everything beneath the
// path is unknown too.
// A read scope key on the issue can bound a subtree as
// well (truthReadBoundaryIssues); this verdict is what the type alone says.
type observationIssueTruthVerdict struct {
	blocksLocal         bool
	blocksRemote        bool
	boundsRemoteSubtree bool
}

// truthVerdictForIssueType is the truth verdict of an issue type (issueTable).
func truthVerdictForIssueType(issueType IssueType) observationIssueTruthVerdict {
	facts, _ := issueFactsOf(issueType)

	return facts.truth
}

// ObservationIssueBlocksLocalTruth reports whether an observation issue at a
// path makes that path's local truth unavailable, so the decision reads the
// path as unknown rather than absent (truthVerdictForIssueType).
func ObservationIssueBlocksLocalTruth(issueType IssueType) bool {
	return truthVerdictForIssueType(issueType).blocksLocal
}

// HidesWhatIsHere reports whether what is missing elsewhere here may be in the
// issue's path: a folder that the scan did not look into (ScopeKey). A file hides
// nothing, whatever sync cannot do with it: the scan saw which one it is.
func (r *ObservationIssueRow) HidesWhatIsHere() bool {
	return ObservationIssueBlocksLocalTruth(r.IssueType) && !r.ScopeKey.IsZero()
}

// observationIssueBlocksRemoteTruth reports whether an observation issue at a
// path makes that path's OneDrive truth unavailable (truthVerdictForIssueType).
func observationIssueBlocksRemoteTruth(issueType IssueType) bool {
	return truthVerdictForIssueType(issueType).blocksRemote
}

func truthReadBoundaryIssues(observationIssues []ObservationIssueRow, local bool) []readBoundary {
	var boundaries []readBoundary
	for i := range observationIssues {
		issue := &observationIssues[i]
		switch {
		case !local && truthVerdictForIssueType(issue.IssueType).boundsRemoteSubtree:
			// A type that bounds the subtree by itself has no scope key: it
			// covers its own path and everything beneath it.
			boundaries = append(boundaries, readBoundary{covers: issue.Path, issueType: issue.IssueType})
		case local && issue.ScopeKey.IsPermLocalRead(), !local && issue.ScopeKey.IsPermRemoteRead():
			boundaries = append(boundaries, readBoundary{covers: issue.ScopeKey.CoveredPath(), issueType: issue.IssueType})
		}
	}

	return boundaries
}

func mostSpecificObservationReadBoundary(path string, boundaries []readBoundary) (readBoundary, bool) {
	best := readBoundary{}
	bestLen := -1

	for _, boundary := range boundaries {
		if PathInScope(path, boundary.covers) && len(boundary.covers) > bestLen {
			best = boundary
			bestLen = len(boundary.covers)
		}
	}

	return best, bestLen >= 0
}
