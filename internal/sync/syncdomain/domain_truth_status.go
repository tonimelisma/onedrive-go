package syncdomain

// truthAvailabilityIndex is the raw derived view over observation issues used
// to answer current-truth availability questions for one observation snapshot.
type truthAvailabilityIndex struct {
	byPath     map[string][]IssueType
	boundaries []readBoundary
}

// readBoundary is an issue that makes one side of a whole subtree unknown.
type readBoundary struct {
	covers    string // the path of the subtree
	issueType IssueType
	isLocal   bool
}

func NewTruthAvailabilityIndex(observationIssues []ObservationIssueRow) truthAvailabilityIndex {
	index := truthAvailabilityIndex{byPath: make(map[string][]IssueType, len(observationIssues))}
	for i := range observationIssues {
		issue := &observationIssues[i]
		isLocal := issue.ScopeKey.IsPermLocalRead()
		switch {
		case truthVerdictForIssueType(issue.IssueType).boundsRemoteSubtree:
			// A type that bounds the subtree by itself has no scope key: it
			// covers its own path and everything beneath it.
			index.boundaries = append(index.boundaries, readBoundary{covers: issue.Path, issueType: issue.IssueType})
		case isLocal, issue.ScopeKey.IsPermRemoteRead():
			index.boundaries = append(index.boundaries,
				readBoundary{covers: issue.ScopeKey.CoveredPath(), issueType: issue.IssueType, isLocal: isLocal})
		default:
			index.byPath[issue.Path] = append(index.byPath[issue.Path], issue.IssueType)
		}
	}

	return index
}

// StatusForPath returns the raw local/remote truth availability for one path: every issue there,
// but for those that cover what is beneath too, and every one of these there or above it.
func (index truthAvailabilityIndex) StatusForPath(path string) (status PathTruthStatus) {
	for _, issueType := range index.byPath[path] {
		if ObservationIssueBlocksLocalTruth(issueType) {
			status.Local = append(status.Local, issueType)
		}
		if observationIssueBlocksRemoteTruth(issueType) {
			status.Remote = append(status.Remote, issueType)
		}
	}
	for _, boundary := range index.boundaries {
		switch {
		case !PathInScope(path, boundary.covers):
		case boundary.isLocal:
			status.Local = append(status.Local, boundary.issueType)
		default:
			status.Remote = append(status.Remote, boundary.issueType)
		}
	}

	return status
}

// observationIssueTruthVerdict is what an observation issue of one type says
// about the truth of the path it names: which side of the path is unknown
// rather than absent, and whether OneDrive's side of everything beneath the
// path is unknown too.
// A read scope key on the issue can bound a subtree as
// well (NewTruthAvailabilityIndex); this verdict is what the type alone says.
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

// HidesWhatIsHere reports whether status says of the issue that deletes wait for it: it is of
// a folder that the scan did not look into (UnreadFolder). A file hides
// nothing, whatever sync cannot do with it: the scan saw which one it is.
func (r *ObservationIssueRow) HidesWhatIsHere() bool {
	return ObservationIssueBlocksLocalTruth(r.IssueType) && !r.ScopeKey.IsZero()
}

// observationIssueBlocksRemoteTruth reports whether an observation issue at a
// path makes that path's OneDrive truth unavailable (truthVerdictForIssueType).
func observationIssueBlocksRemoteTruth(issueType IssueType) bool {
	return truthVerdictForIssueType(issueType).blocksRemote
}
