package syncdomain

// Private copies of test helpers whose home (syncfixture) these tests
// cannot import, because it imports this package or is another package's
// tests.

// allCrashPoints is every crash point crash_points.go declares, each of which
// crashRecoveryScenario reaches. TestModel_CrashAtSeededPointsRecovers draws
// from it by index, so a new point goes last.
func allCrashPoints() []string {
	return []string{
		CrashPointRemoteMoveDone,
		CrashPointLocalMoveDone,
		CrashPointUploadCreatedUnrecorded,
		CrashPointUploadRemoteDone,
		CrashPointDownloadRenamed,
		CrashPointLocalDeleteDone,
		CrashPointRemoteDeleteDone,
		CrashPointCommitObservation,
		CrashPointCommitOutcome,
	}
}

func countOf(values []string, want string) int {
	n := 0
	for _, v := range values {
		if v == want {
			n++
		}
	}

	return n
}

// issueTypeOutsideTheEnum is a value no IssueType member has. The stores
// refuse one, so in production only a programming error makes it; the tests
// use it to pin what each per-issue-type decision says about one. It is
// untyped: a package-level IssueType constant, even in a test file, is a
// member to the exhaustive linter.
const issueTypeOutsideTheEnum = "not_an_issue_type"
