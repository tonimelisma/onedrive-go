package syncdomain

// LocalObservationManagedIssueTypes lists the issue types a full local scan
// owns: its findings batch replaces the stored conditions of exactly these
// types, so a condition the scan does not report again is cleared. Every
// type a local scan reports says so in its row (issueTable), because every full
// scan re-reports a finding whose cause is still there; a type left out keeps
// its condition after its cause is gone. Leaving one out on purpose needs its reason
// recorded where TestLocalObservationManagedIssueTypes_ManageEveryTypeALocalScanReports
// checks this list against the types the scanner's source names.
func LocalObservationManagedIssueTypes() []IssueType {
	return issueTypesWhere(func(facts *issueFacts) bool { return facts.localScanClears })
}

// RootObservationManagedIssueTypes lists the issue types one observation of the
// root an engine syncs owns: OneDrive's refusals to read it
// (IssueTypeIsRootReadFailure).
func RootObservationManagedIssueTypes() []IssueType {
	return issueTypesWhere(func(facts *issueFacts) bool { return facts.rootUnreadable })
}

func NewLocalObservationFindingsBatch() ObservationFindingsBatch {
	return ObservationFindingsBatch{
		ManagedIssueTypes: LocalObservationManagedIssueTypes(),
	}
}
