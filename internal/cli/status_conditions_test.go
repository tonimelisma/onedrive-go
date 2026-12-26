package cli

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func TestDescribeStatusCondition_CoversFamiliesAndFallback(t *testing.T) {
	t.Parallel()

	authPresentation := authReasonTextFor(authstate.ReasonSyncAuthRejected)
	cases := append(descriptorAuthAndRemoteCases(authPresentation), descriptorFilesystemCases()...)
	cases = append(cases, descriptorLocalRuntimeCases()...)
	cases = append(cases, descriptorFallbackCase())

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			got := describeStatusCondition(tc.key)
			assert.Equal(t, tc.wantTitle, got.Title)
			assert.Equal(t, tc.wantReason, got.Reason)
			assert.Equal(t, tc.wantAction, got.Action)
		})
	}
}

func TestBuildSyncStateInfo_DefaultsSamplingAndSorting(t *testing.T) {
	t.Parallel()

	snapshot := &syncstore.DriveStatusSnapshot{
		SyncedFileCount:  11,
		RemoteDriftItems: 2,
		DriveConditions: syncstore.DriveConditions{
			RetryingItems: 3,
			ObservationIssues: []syncdomain.ObservationIssueRow{
				{
					Path:      "/z.txt",
					IssueType: syncdomain.IssueInvalidFilename,
				},
				{
					Path:      "/y.txt",
					IssueType: syncdomain.IssueInvalidFilename,
				},
			},
			BlockScopes: []*syncdomain.BlockScope{
				{
					Key:           syncdomain.SKPermRemoteWrite("Shared/A"),
					TrialInterval: time.Minute,
					NextTrialAt:   time.Unix(0, 0).UTC().Add(time.Minute),
				},
				{
					Key:           syncdomain.SKPermRemoteWrite("Shared/B"),
					TrialInterval: time.Minute,
					NextTrialAt:   time.Unix(0, 0).UTC().Add(time.Minute),
				},
			},
			BlockedRetryWork: []syncstore.RetryWorkRow{
				{RetryWork: syncstore.RetryWorkForTest(1, "make on OneDrive", "Shared/A/d.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/A")},
				{RetryWork: syncstore.RetryWorkForTest(2, "make on OneDrive", "Shared/A/c.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/A")},
				{RetryWork: syncstore.RetryWorkForTest(3, "make on OneDrive", "Shared/A/b.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/A")},
				{RetryWork: syncstore.RetryWorkForTest(4, "make on OneDrive", "Shared/A/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/A")},
				{RetryWork: syncstore.RetryWorkForTest(5, "make on OneDrive", "Shared/B/d.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/B")},
				{RetryWork: syncstore.RetryWorkForTest(6, "make on OneDrive", "Shared/B/c.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/B")},
				{RetryWork: syncstore.RetryWorkForTest(7, "make on OneDrive", "Shared/B/b.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/B")},
				{RetryWork: syncstore.RetryWorkForTest(8, "make on OneDrive", "Shared/B/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/B")},
			},
		},
	}

	info := buildSyncStateInfo(snapshot, statusStoreRootDrive, false, 1)
	require.Len(t, info.Conditions, 3)
	assert.Equal(t, 11, info.FileCount)
	assert.Equal(t, 2, info.RemoteDrift)
	assert.Equal(t, 3, info.Retrying)
	assert.Equal(t, 10, info.ConditionCount)
	assert.Equal(t, 1, info.ExamplesLimit)
	assert.False(t, info.Verbose)

	assert.Equal(t, "Shared folder writes blocked", info.Conditions[0].Title)
	assert.Equal(t, "Shared/A", info.Conditions[0].Scope)
	assert.Equal(t, statusScopeDirectory, info.Conditions[0].ScopeKind)
	assert.Equal(t, []string{"Shared/A/a.txt"}, info.Conditions[0].Paths)

	assert.Equal(t, "Shared folder writes blocked", info.Conditions[1].Title)
	assert.Equal(t, "Shared/B", info.Conditions[1].Scope)
	assert.Equal(t, []string{"Shared/B/a.txt"}, info.Conditions[1].Paths)

	assert.Equal(t, "Invalid filename", info.Conditions[2].Title)
	assert.Equal(t, []string{"/y.txt"}, info.Conditions[2].Paths)
}

// Validates: R-2.4.8, R-2.10.47
//
// What a removed shared folder's release kept is a condition of the shared
// folder's own status: it says the folder was removed from OneDrive, how many
// items were kept and which, and what the user can do.
func TestBuildSyncStateInfo_NamesWhatARemovedSharedFolderKept(t *testing.T) {
	t.Parallel()

	kept := syncdomain.IssueType("removed_folder_kept")
	info := buildSyncStateInfo(&syncstore.DriveStatusSnapshot{DriveConditions: syncstore.DriveConditions{
		ObservationIssues: []syncdomain.ObservationIssueRow{
			{Path: "Docs/link", IssueType: kept},
			{Path: "Docs/pipe", IssueType: kept},
		},
	}}, statusStoreRootSharedFolder, false, defaultVisiblePaths)

	require.Len(t, info.Conditions, 1)
	condition := info.Conditions[0]
	assert.Equal(t, string(syncdomain.ConditionRemovedFolderKept), condition.ConditionKey)
	assert.Equal(t, "Kept in a removed shared folder", condition.Title)
	assert.Contains(t, condition.Reason, "This shared folder was removed from your OneDrive")
	assert.Contains(t, condition.Reason, "folders that cannot be written to", "it names every kind the release keeps")
	assert.Contains(t, condition.Reason, "could not be deleted")
	assert.Equal(t, 2, condition.Count)
	assert.Equal(t, []string{"Docs/link", "Docs/pipe"}, condition.Paths)
	assert.Contains(t, condition.Action, "the next sync then removes the folder")
}

// Validates: R-2.10.47
func TestBuildStatusConditionJSON_UsesCliOwnedPresentationBoundary(t *testing.T) {
	t.Parallel()

	groups := buildStatusConditionJSON(&syncstore.DriveStatusSnapshot{DriveConditions: syncstore.DriveConditions{
		ObservationIssues: []syncdomain.ObservationIssueRow{
			{Path: "/bad:name.txt", IssueType: syncdomain.IssueInvalidFilename},
		},
		BlockScopes: []*syncdomain.BlockScope{
			{
				Key:           syncdomain.SKPermRemoteWrite("Shared/Docs"),
				TrialInterval: time.Minute,
				NextTrialAt:   time.Unix(0, 0).UTC().Add(time.Minute),
			},
		},
		BlockedRetryWork: []syncstore.RetryWorkRow{
			{RetryWork: syncstore.RetryWorkForTest(9, "make on OneDrive", "Shared/Docs/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
			{RetryWork: syncstore.RetryWorkForTest(10, "make on OneDrive", "Shared/Docs/b.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
			{RetryWork: syncstore.RetryWorkForTest(11, "make on OneDrive", "Shared/Docs/c.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
		},
	}}, statusStoreRootDrive, false, 2)

	require.Len(t, groups, 2)
	assert.Equal(t, "Shared folder writes blocked", groups[0].Title)
	assert.Equal(t, "Shared/Docs", groups[0].Scope)
	assert.Equal(t, statusScopeDirectory, groups[0].ScopeKind)
	assert.Equal(t, []string{"Shared/Docs/a.txt", "Shared/Docs/b.txt"}, groups[0].Paths)

	assert.Equal(t, "Invalid filename", groups[1].Title)
	assert.Empty(t, groups[1].Scope)
	assert.Empty(t, groups[1].ScopeKind)
	assert.Equal(t, []string{"/bad:name.txt"}, groups[1].Paths)
}

func TestStatusScopeKindFromScopeKey_CoversKinds(t *testing.T) {
	t.Parallel()

	assert.Empty(t, statusScopeKindFromScopeKey(syncdomain.ScopeKey{}))
	assert.Equal(t, statusScopeDrive, statusScopeKindFromScopeKey(syncdomain.SKThrottleDrive(driveid.New("drive-123"))))
	assert.Equal(t, statusScopeService, statusScopeKindFromScopeKey(syncdomain.SKService()))
	assert.Equal(t, statusScopeDrive, statusScopeKindFromScopeKey(syncdomain.SKQuotaOwn()))
	assert.Equal(t, statusScopeDirectory, statusScopeKindFromScopeKey(syncdomain.SKPermRemoteWrite("Shared/Docs")))
	assert.Equal(t, statusScopeDirectory, statusScopeKindFromScopeKey(syncdomain.SKPermLocalWrite("/tmp")))
	assert.Equal(t, statusScopeDisk, statusScopeKindFromScopeKey(syncdomain.SKDiskLocal()))
	assert.Equal(t, statusScopeFile, statusScopeKindFromScopeKey(syncdomain.ScopeKey{Kind: syncdomain.ScopeKeyKind(99)}))
}

// Validates: R-2.3.7
func TestStatus_AnIssueGroupShowsFivePathsAndCountsTheRest(t *testing.T) {
	t.Parallel()

	const paths = 7
	snapshot := &syncstore.DriveStatusSnapshot{}
	for i := range paths {
		snapshot.ObservationIssues = append(snapshot.ObservationIssues, syncdomain.ObservationIssueRow{
			Path: fmt.Sprintf("/bad:%d.txt", i), IssueType: syncdomain.IssueInvalidFilename,
		})
	}

	for _, tc := range []struct {
		name    string
		verbose bool
		shown   int
		more    string
	}{
		{name: "sampled", shown: 5, more: "... and 2 more (use --verbose to see all)"},
		{name: "verbose", verbose: true, shown: paths},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			info := buildSyncStateInfo(snapshot, statusStoreRootDrive, tc.verbose, defaultVisiblePaths)
			require.Len(t, info.Conditions, 1, "one heading")
			assert.Equal(t, paths, info.Conditions[0].Count)
			assert.Len(t, info.Conditions[0].Paths, tc.shown, "the JSON sample")

			var text bytes.Buffer
			require.NoError(t, printSyncStateText(&text, "", &info))
			assert.Equal(t, tc.shown, strings.Count(text.String(), "/bad:"), "the text sample")
			assert.Equal(t, tc.more != "", strings.Contains(text.String(), "more (use --verbose"))
			assert.Contains(t, text.String(), tc.more)
		})
	}
}

func TestSampleStrings_CoversVerboseAndTruncation(t *testing.T) {
	t.Parallel()

	values := []string{"a", "b", "c"}

	assert.Nil(t, sampleStrings(nil, false, 2))
	assert.Equal(t, values, sampleStrings(values, true, 1))
	assert.Equal(t, values[:2], sampleStrings(values, false, 2))
	assert.Equal(t, values, sampleStrings(values, false, 3))
}

// Validates: R-2.10.47
func TestSortStatusConditions_OrdersByCountThenConditionKeyThenScope(t *testing.T) {
	t.Parallel()

	groups := []statusConditionJSON{
		{ConditionKey: string(syncdomain.ConditionInvalidFilename), Title: "Invalid filename", Count: 1, Scope: "z"},
		{ConditionKey: string(syncdomain.ConditionRemoteWriteDenied), Title: "Shared folder writes blocked", Count: 2, Scope: "z"},
		{ConditionKey: string(syncdomain.ConditionRemoteWriteDenied), Title: "Shared folder writes blocked", Count: 2, Scope: "a"},
		{ConditionKey: string(syncdomain.ConditionAuthenticationRequired), Title: "Sign-in required", Count: 2, Scope: ""},
	}

	sortStatusConditions(groups)
	assert.Equal(t, []statusConditionJSON{
		{ConditionKey: string(syncdomain.ConditionAuthenticationRequired), Title: "Sign-in required", Count: 2, Scope: ""},
		{ConditionKey: string(syncdomain.ConditionRemoteWriteDenied), Title: "Shared folder writes blocked", Count: 2, Scope: "a"},
		{ConditionKey: string(syncdomain.ConditionRemoteWriteDenied), Title: "Shared folder writes blocked", Count: 2, Scope: "z"},
		{ConditionKey: string(syncdomain.ConditionInvalidFilename), Title: "Invalid filename", Count: 1, Scope: "z"},
	}, groups)
}

func TestProjectStoredConditionGroups_MergesScopeFamiliesAndDedupesPaths(t *testing.T) {
	t.Parallel()

	snapshot := &syncstore.DriveStatusSnapshot{DriveConditions: syncstore.DriveConditions{
		ObservationIssues: []syncdomain.ObservationIssueRow{
			{Path: "/bad:name.txt", IssueType: syncdomain.IssueInvalidFilename},
		},
		BlockScopes: []*syncdomain.BlockScope{
			{
				Key:           syncdomain.SKPermRemoteWrite("Shared/Docs"),
				TrialInterval: time.Minute,
				NextTrialAt:   time.Unix(0, 0).UTC().Add(time.Minute),
			},
		},
		BlockedRetryWork: []syncstore.RetryWorkRow{
			{RetryWork: syncstore.RetryWorkForTest(10, "make on OneDrive", "Shared/Docs/b.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
			{RetryWork: syncstore.RetryWorkForTest(9, "make on OneDrive", "Shared/Docs/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
			{RetryWork: syncstore.RetryWorkForTest(9, "make on OneDrive", "Shared/Docs/a.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
			{RetryWork: syncstore.RetryWorkForTest(11, "make on OneDrive", "Shared/Docs/c.txt", ""), ScopeKey: syncdomain.SKPermRemoteWrite("Shared/Docs")},
		},
	}}

	groups := syncstore.ProjectStoredConditionGroups(&snapshot.DriveConditions)
	require.Len(t, groups, 2)

	assert.Equal(t, syncdomain.ConditionRemoteWriteDenied, groups[0].ConditionKey)
	assert.Equal(t, syncdomain.IssueRemoteWriteDenied, groups[0].ConditionType)
	assert.Equal(t, syncdomain.SKPermRemoteWrite("Shared/Docs"), groups[0].ScopeKey)
	assert.Equal(t, 4, groups[0].Count)
	assert.Equal(t, []string{"Shared/Docs/a.txt", "Shared/Docs/b.txt", "Shared/Docs/c.txt"}, groups[0].Paths)

	assert.Equal(t, syncdomain.ConditionInvalidFilename, groups[1].ConditionKey)
	assert.Equal(t, syncdomain.IssueInvalidFilename, groups[1].ConditionType)
	assert.Equal(t, 1, groups[1].Count)
	assert.Equal(t, []string{"/bad:name.txt"}, groups[1].Paths)
}

func TestPrintIssueSection_NoActiveConditions(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printIssueSection(&buf, "    ", nil))
	assert.Empty(t, buf.String())
}

func TestPrintIssueSection_RendersScopePathsAndNext(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	err := printIssueSection(&buf, "    ", []statusConditionJSON{
		{
			Title:  "Rate limited",
			Reason: "OneDrive asked this remote location to slow down.",
			Action: "Wait for the retry window to expire (automatic retry in progress).",
			Scope:  "Drive A",
			Count:  3,
			Paths:  []string{"a", "b"},
		},
	})
	require.NoError(t, err)

	assert.Equal(t, ""+
		"    Rate limited: 3 items\n"+
		"      OneDrive asked this remote location to slow down.\n"+
		"      Action: Wait for the retry window to expire (automatic retry in progress).\n"+
		"      Scope: Drive A\n"+
		"\n"+
		"      a\n"+
		"      b\n"+
		"      ... and 1 more (use --verbose to see all)\n"+
		"",
		buf.String(),
	)
}

// Validates: R-2.10.4
func TestPrintIssueSection_SaysHowManyDeletesWait(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printIssueSection(&buf, "", []statusConditionJSON{
		{Title: "Local read blocked", Count: 1, Paths: []string{"docs"}, WaitingDeletes: 2},
	}))
	assert.Equal(t, ""+
		"Local read blocked: 1 item\n"+
		"  Missing here and kept on OneDrive until this is fixed: 2 items that may have been moved there\n"+
		"\n"+
		"  docs\n",
		buf.String(),
	)
}

// Validates: R-2.10.4
func TestBuildStatusConditionJSON_OnlyWhatHidesSomethingHasWaitingDeletes(t *testing.T) {
	t.Parallel()

	waiting := map[string]int{}
	for _, condition := range buildStatusConditionJSON(&syncstore.DriveStatusSnapshot{
		WaitingDeletes: 2,
		DriveConditions: syncstore.DriveConditions{
			ObservationIssues: []syncdomain.ObservationIssueRow{
				{Path: "docs", IssueType: syncdomain.IssueLocalReadDenied, ScopeKey: syncdomain.SKPermLocalRead("docs")},
			},
			HeldDeletes: []syncstore.HeldDeleteRow{{Path: "a", Side: "remote", ItemType: syncdomain.ItemTypeFile, ItemID: "id-1"}},
		},
	}, statusStoreRootDrive, false, defaultVisiblePaths) {
		waiting[condition.ConditionType] = condition.WaitingDeletes
	}
	assert.Equal(t, map[string]int{
		string(syncdomain.IssueLocalReadDenied): 2, string(syncdomain.IssueDeletesHeld): 0,
	}, waiting)
}

func TestPrintDriveSyncSections_WritesHeadingAndConditions(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	err := printDriveSyncSections(&buf, "    ", &syncStateInfo{
		Conditions: []statusConditionJSON{
			{
				Title:  "Invalid filename",
				Reason: "OneDrive does not allow these names: they contain a forbidden character, are reserved, or end in a space or period.",
				Action: "Rename the files so OneDrive accepts their names.",
				Count:  1,
				Paths:  []string{"/bad:name.txt"},
			},
		},
	})
	require.NoError(t, err)

	assert.Equal(t, ""+
		"\n"+
		"    Issues:\n"+
		"      Invalid filename: 1 item\n"+
		"        OneDrive does not allow these names: they contain a forbidden character, are reserved, or end in a space or period.\n"+
		"        Action: Rename the files so OneDrive accepts their names.\n"+
		"\n"+
		"        /bad:name.txt\n",
		buf.String(),
	)
}

func TestPrintDriveSyncSections_NoConditionsUsesEmptyStateMessage(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printDriveSyncSections(&buf, "    ", &syncStateInfo{}))
	assert.Empty(t, buf.String())
}

func TestPrintIssuePaths_NoEllipsisAndNoPaths(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printIssuePaths(&buf, "      ", nil, 0))
	assert.Empty(t, buf.String())

	require.NoError(t, printIssuePaths(&buf, "      ", []string{"a", "b"}, 2))
	assert.Equal(t, "\n      a\n      b\n", buf.String())
}

func TestPrintAccountStatus_LeadingBlank(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printAccountStatus(&buf, &statusAccount{
		Email:     "blank@example.com",
		DriveType: "personal",
	}, true))
	assert.Equal(t, "\nAccount: blank@example.com\n", buf.String())
}

func TestPrintDriveStatus_WithoutSyncStateUsesSyncDirFallback(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printDriveStatus(&buf, asBuiltStatusDrive(&statusDrive{
		InternalID: "personal:blank-example-com",
		Kind:       statusDriveKindPersonalOneDrive,
		Name:       "Personal OneDrive",
		State:      driveStatePaused,
	}), 0))

	assert.Equal(t, ""+
		"  Personal OneDrive\n"+
		"    Folder: (not set)\n"+
		"    Status: Paused\n",
		buf.String(),
	)
}

// Validates: R-6.6.25
func TestPrintDriveStatus_UpToDateIsNamedAndWatchIsShown(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printDriveStatus(&buf, asBuiltStatusDrive(&statusDrive{
		InternalID: "personal:user-example-com",
		Kind:       statusDriveKindPersonalOneDrive,
		Name:       "Personal OneDrive",
		Folder:     "~/OneDrive",
		State:      driveStateReady,
	}), 0))
	assert.Equal(t, ""+
		"  Personal OneDrive\n"+
		"    Folder: ~/OneDrive\n"+
		"    Status: Up to date\n",
		buf.String(),
		"a single synced drive must still say it is up to date",
	)

	buf.Reset()
	require.NoError(t, printDriveStatus(&buf, asBuiltStatusDrive(&statusDrive{
		InternalID:   "personal:user-example-com",
		Kind:         statusDriveKindPersonalOneDrive,
		Name:         "Personal OneDrive",
		Folder:       "~/OneDrive",
		State:        driveStateReady,
		RuntimeOwner: "watch",
		RuntimeState: statusRuntimeStateActive,
	}), 0))
	assert.Contains(t, buf.String(), "    Status: Up to date, watching for changes\n")
}

func TestPrintSyncStateText_PerfOnlyOutput(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printSyncStateText(&buf, "    ", &syncStateInfo{
		PerfUnavailableReason: statusPerfUnavailableNoOwner,
	}))

	assert.Equal(t, ""+
		"\n"+
		"    PERF\n"+
		"    Live performance unavailable: "+statusPerfUnavailableNoOwner+"\n",
		buf.String(),
	)
}

func TestPrintAccountStatus_RendersOptionalFieldsAndLiveDrive(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	err := printAccountStatus(&buf, asBuiltStatusAccount(&statusAccount{
		Email:          "alice@example.com",
		DriveType:      "business",
		SignInRequired: signInRequired(authstate.ReasonInvalidSavedLogin),
		DisplayName:    "Alice Example",
		OrgName:        "Contoso",
		Drives: []statusDrive{
			{
				InternalID: "business:alice-example-com",
				Kind:       statusDriveKindBusinessOneDrive,
				Name:       "Documents",
				State:      driveStateReady,
				SyncState: &syncStateInfo{
					FileCount:      7,
					ConditionCount: 1,
					RemoteDrift:    2,
					Retrying:       1,
					Conditions: []statusConditionJSON{
						{
							Title:  "Invalid filename",
							Reason: "OneDrive does not allow these names: they contain a forbidden character, are reserved, or end in a space or period.",
							Action: "Rename the files so OneDrive accepts their names.",
							Count:  1,
							Paths:  []string{"/bad:name.txt"},
						},
					},
				},
			},
		},
	}), false)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, "Account: Alice Example <alice@example.com>")
	assert.Contains(t, output, "  Organization: Contoso")
	assert.Contains(t, output, "  Sign-in required: The saved login for this account is invalid or unreadable.")
	assert.Contains(t, output, "  Action: Run 'onedrive-go login' to sign in.")
	assert.Contains(t, output, "  Documents")
	assert.Contains(t, output, "    Folder: (not set)")
	assert.Contains(t, output, "    Files: 7")
	assert.Contains(t, output, "    Remote changes: 2 items")
	assert.Contains(t, output, "    Retrying: 1 item")
	assert.Contains(t, output, "    Issues:")
	assert.NotContains(t, output, "User ID")
	assert.NotContains(t, output, "Live drives")
	assert.NotContains(t, output, "Quota")
}

func TestPrintStatusText_NoAccountsPrintsSummaryOnly(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printStatusText(&buf, nil))
	assert.Empty(t, buf.String())
}

func TestPrintStatusText_RendersMultiAccountSummary(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printStatusText(&buf, asBuiltStatusAccounts([]statusAccount{
		{
			Email:     "ready@example.com",
			DriveType: "personal",
			Drives: []statusDrive{
				{
					InternalID: "personal:ready-example-com",
					Kind:       statusDriveKindPersonalOneDrive,
					Name:       "Personal OneDrive",
					State:      driveStateReady,
					Folder:     "/sync/ready",
					SyncState: &syncStateInfo{
						FileCount:      5,
						ConditionCount: 2,
						RemoteDrift:    1,
						Retrying:       1,
					},
				},
			},
		},
		{
			Email:          "needs-auth@example.com",
			DriveType:      "business",
			SignInRequired: signInRequired(authstate.ReasonMissingLogin),
			Drives: []statusDrive{
				{
					InternalID: "business:needs-auth-example-com",
					Kind:       statusDriveKindBusinessOneDrive,
					Name:       "Work OneDrive",
					State:      driveStatePaused,
					Folder:     "/sync/paused",
				},
			},
		},
	})))

	output := buf.String()
	assert.Contains(t, output, "Status: 2 drives: 1 paused, 1 with issues, 1 account needs sign-in")
	assert.Contains(t, output, "Account: ready@example.com")
	assert.Contains(t, output, "  Personal OneDrive")
	assert.Contains(t, output, "    Folder: /sync/ready")
	assert.Contains(t, output, "Account: needs-auth@example.com")
	assert.Contains(t, output, "  Sign-in required: No saved login was found for this account.")
	assert.Contains(t, output, "  Action: Run 'onedrive-go login' to sign in.")
	assert.Contains(t, output, "  Work OneDrive")
	assert.Contains(t, output, "    Status: Paused")
	parts := bytes.Split([]byte(output), []byte("Account: "))
	require.GreaterOrEqual(t, len(parts), 3)
}

type descriptorCase struct {
	name       string
	key        syncdomain.ConditionKey
	wantTitle  string
	wantReason string
	wantAction string
}

func descriptorAuthAndRemoteCases(authPresentation authReasonText) []descriptorCase {
	return []descriptorCase{
		{
			name:       "authentication required",
			key:        syncdomain.ConditionAuthenticationRequired,
			wantTitle:  "Sign-in required",
			wantReason: authPresentation.Reason,
			wantAction: authPresentation.Action,
		},
		{
			name:       "quota exceeded",
			key:        syncdomain.ConditionQuotaExceeded,
			wantTitle:  "Storage full",
			wantReason: "The OneDrive storage quota for this sync scope is full.",
			wantAction: "Free up space in the owning drive, or ask the shared-folder owner to do so.",
		},
		{
			name:       "service outage",
			key:        syncdomain.ConditionServiceOutage,
			wantTitle:  "Service outage",
			wantReason: "OneDrive service is temporarily unavailable.",
			wantAction: "Wait for the service to recover (automatic retry in progress).",
		},
		{
			name:       "rate limited",
			key:        syncdomain.ConditionRateLimited,
			wantTitle:  "Rate limited",
			wantReason: "OneDrive asked this remote location to slow down.",
			wantAction: "Wait for the retry window to expire (automatic retry in progress).",
		},
		{
			name:       "remote write denied",
			key:        syncdomain.ConditionRemoteWriteDenied,
			wantTitle:  "Shared folder writes blocked",
			wantReason: "This shared folder is read-only for your current write attempts. Downloads continue normally.",
			wantAction: "Remove or ignore local write changes here, or ask the owner for edit permissions if the write was intended.",
		},
		{
			name:       "remote read denied",
			key:        syncdomain.ConditionRemoteReadDenied,
			wantTitle:  "Remote read blocked",
			wantReason: "This remote content can no longer be downloaded with your current permissions.",
			wantAction: "Restore access to the shared item, or remove the blocked content from this sync scope.",
		},
		{
			// By key alone it is a drive's own root; a shared folder's root is
			// told apart by TestBuildSyncStateInfo_RootReadFailureSaysWhatTheRootIs.
			name:       "remote root not found",
			key:        syncdomain.ConditionRemoteRootNotFound,
			wantTitle:  "Synced folder not found",
			wantReason: "OneDrive answered that the folder this drive syncs was not found.",
			wantAction: "Check on the OneDrive website that the folder still exists. If it is gone, " +
				"remove the drive with 'onedrive-go drive remove --drive <drive>'.",
		},
	}
}

func descriptorFilesystemCases() []descriptorCase {
	return []descriptorCase{
		{
			name:       "local read denied",
			key:        syncdomain.ConditionLocalReadDenied,
			wantTitle:  "Local read blocked",
			wantReason: "The local file or directory can't be read.",
			wantAction: "Restore read access (for example with chmod) so it can be uploaded.",
		},
		{
			name:       "local write denied",
			key:        syncdomain.ConditionLocalWriteDenied,
			wantTitle:  "Local write blocked",
			wantReason: "The local destination path can no longer be created, renamed, or updated.",
			wantAction: "Restore local write access so downloads and local filesystem updates can complete.",
		},
		{
			name:       "invalid filename",
			key:        syncdomain.ConditionInvalidFilename,
			wantTitle:  "Invalid filename",
			wantReason: "OneDrive does not allow these names: they contain a forbidden character, are reserved, or end in a space or period.",
			wantAction: "Rename the files so OneDrive accepts their names.",
		},
		{
			name:       "path too long",
			key:        syncdomain.ConditionPathTooLong,
			wantTitle:  "Path too long",
			wantReason: "The full path is longer than OneDrive allows: 400 characters, and in practice a few dozen fewer.",
			wantAction: "Shorten the path by renaming files or folders.",
		},
		{
			name:       "file too large",
			key:        syncdomain.ConditionFileTooLarge,
			wantTitle:  "File too large",
			wantReason: "The file exceeds the maximum upload size.",
			wantAction: "Reduce the file size or move it out of the sync dir.",
		},
		{
			name:       "case collision",
			key:        syncdomain.ConditionCaseCollision,
			wantTitle:  "Case collision",
			wantReason: "Two files have names OneDrive treats as the same (they differ only in letter case, in how accents are composed, or in emoji).",
			wantAction: "Rename one of the conflicting files.",
		},
		{
			name:       "remote name twin",
			key:        syncdomain.ConditionRemoteNameTwin,
			wantTitle:  "Two OneDrive items, one name here",
			wantReason: "OneDrive has two items that this computer would store under one name (they differ only in how their characters are composed). Neither syncs.",
			wantAction: "Rename one of them on OneDrive.",
		},
	}
}

func descriptorLocalRuntimeCases() []descriptorCase {
	return []descriptorCase{
		{
			name:       "disk full",
			key:        syncdomain.ConditionDiskFull,
			wantTitle:  "Disk full",
			wantReason: "The local disk is full, out of inodes or quota, or below the min_free_space reserve (1 GB unless configured).",
			wantAction: "Free up local disk space (or delete files if inodes ran out), or lower min_free_space in the config file.",
		},
		{
			name:       "local read-only",
			key:        syncdomain.ConditionLocalReadOnly,
			wantTitle:  "Local folder read-only",
			wantReason: "The local filesystem holding this folder is mounted read-only, so downloads and local changes cannot be written.",
			wantAction: "Remount the filesystem read-write; syncing resumes automatically.",
		},
		{
			name:       "hash error",
			key:        syncdomain.ConditionHashError,
			wantTitle:  "Hash error",
			wantReason: "File hashing failed unexpectedly.",
			wantAction: "Check file integrity and retry.",
		},
		{
			name:       "file too large for space",
			key:        syncdomain.ConditionFileTooLargeForSpace,
			wantTitle:  "File too large for available space",
			wantReason: "The file is larger than available local disk space.",
			wantAction: "Free up local disk space to fit this file.",
		},
		{
			// Validates: R-6.8.32
			name:      "local call abandoned",
			key:       syncdomain.ConditionLocalCallAbandoned,
			wantTitle: "Local file stopped responding",
			wantReason: "Reading the file for an upload, or writing it for a download, hung for 2 minutes " +
				"(a network mount or FUSE folder that stopped answering); the transfer gave up on that call and left it behind.",
			wantAction: "Check the disk, mount or network share that holds the sync folder (automatic retry in progress).",
		},
	}
}

func descriptorFallbackCase() descriptorCase {
	return descriptorCase{
		name:       "unexpected fallback",
		key:        syncdomain.ConditionKey("custom_condition"),
		wantTitle:  "Sync issue",
		wantReason: "An unexpected sync issue needs attention.",
		wantAction: "Check logs for details or rerun status after the next sync pass.",
	}
}

// Validates: R-6.6.25
func TestRetryingPaths_OneAttemptIsSingular(t *testing.T) {
	t.Parallel()

	assert.Equal(t, []string{"docs/a.txt (make on OneDrive, 1 attempt)"}, retryingPaths([]syncstore.RetryWorkRow{
		{RetryWork: syncstore.RetryWorkForTest(12, "make on OneDrive", "docs/a.txt", ""), AttemptCount: 1},
	}, false, 1))
}

// Validates: R-6.6.25
func TestBuildSyncStateInfo_ListsRetryingWork(t *testing.T) {
	t.Parallel()

	snapshot := &syncstore.DriveStatusSnapshot{DriveConditions: syncstore.DriveConditions{
		RetryingItems: 3,
		RetryingWork: []syncstore.RetryWorkRow{
			{RetryWork: syncstore.RetryWorkForTest(12, "make on OneDrive", "docs/a.txt", ""), AttemptCount: 9},
			{RetryWork: syncstore.RetryWorkForTest(13, "move on OneDrive", "docs/new.txt", "docs/old.txt"), AttemptCount: 4},
			{RetryWork: syncstore.RetryWorkForTest(14, "make here", "docs/c.txt", ""), AttemptCount: 3},
		},
	}}

	info := buildSyncStateInfo(snapshot, statusStoreRootDrive, false, 2)
	assert.Equal(t, []string{
		"docs/a.txt (make on OneDrive, 9 attempts)",
		"docs/old.txt -> docs/new.txt (move on OneDrive, 4 attempts)",
	}, info.RetryingPaths)

	var buf bytes.Buffer
	require.NoError(t, printDriveSyncSections(&buf, "    ", &info))
	assert.Equal(t, "\n"+
		"    Retrying:\n"+
		"      Sync keeps retrying these; the sync log has each error.\n"+
		"\n"+
		"      docs/a.txt (make on OneDrive, 9 attempts)\n"+
		"      docs/old.txt -> docs/new.txt (move on OneDrive, 4 attempts)\n"+
		"      ... and 1 more (use --verbose to see all)\n",
		buf.String())

	assert.Len(t, buildSyncStateInfo(snapshot, statusStoreRootDrive, true, 2).RetryingPaths, 3, "--verbose lists every item")
}
