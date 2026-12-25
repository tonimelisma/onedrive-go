package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// Validates: R-3.3.1, R-6.8.16
func TestDegradedDiscoveryHelpers(t *testing.T) {
	t.Parallel()

	assert.Empty(t, degradedReasonText("unknown"))
	assert.Empty(t, degradedAction("unknown"))
	assert.NotContains(t, degradedReasonText(driveCatalogUnavailableReason), "temporarily unavailable")
	assert.NotContains(t, degradedAction(driveCatalogUnavailableReason), "few seconds")
	assert.Contains(t, degradedAction(driveCatalogUnavailableReason), "No action is needed")
	assert.Contains(t, degradedAction(driveCatalogUnavailableReason), "again later")
	assert.Contains(t, degradedAction(sharedDiscoveryUnavailableReason), "known")

	alice := *testAccountView("personal:a-example-com")
	alice.DisplayName = "Alice"
	alice.add(accountFinding{Degraded: driveCatalogUnavailableReason})
	alice.add(accountFinding{})
	alice.add(accountFinding{Degraded: sharedDiscoveryUnavailableReason})
	notices := accountViewDegradedNotices([]accountView{alice, *testAccountView("business:b-example-com")})
	require.Len(t, notices, 2, "one notice per source that did not answer")

	var out bytes.Buffer
	err := printAccountDegradedText(&out, "Degraded accounts:", notices)
	require.NoError(t, err)
	assert.Contains(t, out.String(), "Degraded accounts:")
	assert.Contains(t, out.String(), "Alice (a@example.com)")
	assert.Contains(t, out.String(), degradedReasonText(sharedDiscoveryUnavailableReason))
	assert.Contains(t, out.String(), degradedAction(driveCatalogUnavailableReason))

	out.Reset()
	require.NoError(t, printAccountDegradedText(&out, "Ignored", nil))
	assert.Empty(t, out.String())
}

// What a discovery learns changes the notices of its own account alone, also
// when two accounts share an address, and a sign-in requirement already known
// keeps its reason.
//
// Validates: R-3.3.2, R-3.3.12, R-3.5.2
func TestAccountViewAdd_ChangesItsOwnAccountsNotices(t *testing.T) {
	t.Parallel()

	stored := accountView{
		AccountCanonicalID: driveid.MustCanonicalID("business:work-user-example-com"), Email: "user@example.com",
		DriveType: driveid.DriveTypeBusiness, StateDBCount: 2, AuthHealth: requiredAuthHealth(authstate.ReasonSyncAuthRejected),
	}
	ready := accountView{
		AccountCanonicalID: driveid.MustCanonicalID("personal:user-example-com"), Email: "user@example.com",
		DriveType: driveid.DriveTypePersonal, AuthHealth: readyAuthHealth(),
	}
	views := []accountView{stored, ready}

	views[0].add(accountFinding{SignIn: authstate.ReasonMissingLogin})
	views[1].add(accountFinding{Degraded: driveCatalogUnavailableReason})
	required := accountViewAuthRequirements(views, everyAccount)
	require.Len(t, required, 1)
	assert.Equal(t, authstate.ReasonSyncAuthRejected, required[0].Reason)
	assert.Equal(t, 2, required[0].StateDBs)
	degraded := accountViewDegradedNotices(views)
	require.Len(t, degraded, 1)
	assert.Equal(t, driveid.DriveTypePersonal, degraded[0].DriveType)

	views[1].add(accountFinding{SignIn: authstate.ReasonSavedLoginExpired})
	required = accountViewAuthRequirements(views, everyAccount)
	require.Len(t, required, 2)
	assert.Equal(t, authstate.ReasonSavedLoginExpired, required[1].Reason)
	assert.Zero(t, required[1].StateDBs, "it counts its own account's state databases")
}
