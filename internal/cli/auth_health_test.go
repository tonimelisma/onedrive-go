package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

func seedAuthScope(t *testing.T, cid driveid.CanonicalID) {
	t.Helper()

	seedCatalogDrive(t, cid, func(drive *config.CatalogDrive) {
		if drive.RemoteDriveID == "" {
			drive.RemoteDriveID = "drive-auth"
		}
	})
	store, err := syncstore.NewSyncStore(t.Context(), config.DriveStatePath(cid), testDriveLogger(t))
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))

	accountCID := cid
	if cid.IsSharePoint() {
		accountCID = driveid.MustCanonicalID("business:" + cid.AccountID())
	}
	require.NoError(t, config.UpdateCatalog(t.Context(), func(catalog *config.Catalog) error {
		account := config.CatalogAccount{
			CanonicalID:           accountCID.String(),
			Email:                 emailForTest(accountCID),
			DriveType:             accountCID.DriveType(),
			AuthRequirementReason: authstate.ReasonSyncAuthRejected,
		}
		if existing, found := catalog.AccountByCanonicalID(accountCID); found {
			account = existing
			account.AuthRequirementReason = authstate.ReasonSyncAuthRejected
		}
		catalog.UpsertAccount(&account)
		return nil
	}))
}

// A personal and a work or school account at one address, both needing a
// sign-in: a clear ends the requirement of the account it names, whichever of
// the two sorts first, and leaves the other's standing.
//
// Validates: R-2.10.47
func TestClearAccountAuthScopes_ClearsPersistedAuthScope(t *testing.T) {
	personal := driveid.MustCanonicalID("personal:user-example-com")
	business := driveid.MustCanonicalID("business:work-user-example-com")

	for _, pair := range [][2]driveid.CanonicalID{{personal, business}, {business, personal}} {
		proved, other := pair[0], pair[1]
		t.Run(proved.DriveType(), func(t *testing.T) {
			setTestDriveHome(t)
			seedAuthScope(t, proved)
			seedAuthScope(t, other)

			require.NoError(t, clearAccountAuthRequirement(t.Context(), proved, config.AuthClearSourceCLIProof, testDriveLogger(t)))
			assert.False(t, hasPersistedAccountAuthRequirement(t, proved))
			assert.True(t, hasPersistedAccountAuthRequirement(t, other), "the other account at the address still needs its sign-in")

			catalogPath := config.CatalogPathForDataDir(config.DefaultDataDir())
			before, err := os.Stat(catalogPath)
			require.NoError(t, err)
			require.NoError(t, clearAccountAuthRequirement(t.Context(), proved, config.AuthClearSourceCLIProof, testDriveLogger(t)))
			after, err := os.Stat(catalogPath)
			require.NoError(t, err)
			assert.True(t, os.SameFile(before, after), "a second proof finds nothing to end and rewrites nothing")
		})
	}
}

// hasPersistedAccountAuthRequirement reports whether the catalog under the
// test's data directory records that account must sign in again.
func hasPersistedAccountAuthRequirement(t *testing.T, account driveid.CanonicalID) bool {
	t.Helper()

	required, err := config.LoadHasPersistedAccountAuthRequirement(config.DefaultDataDir(), account)
	require.NoError(t, err)

	return required
}

// Validates: R-2.10.47
func TestAttachAccountAuthProof_ClearsOnAuthenticatedSuccess(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:user-example-com")
	seedAuthScope(t, cid)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/me", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, err := w.Write([]byte(`{
			"id": "user-123",
			"displayName": "Test User",
			"mail": "user@example.com",
			"userPrincipalName": "user@example.com"
		}`))
		assert.NoError(t, err)
	}))
	defer srv.Close()

	client := newTestGraphClient(t, srv.URL)
	attachAccountAuthProof(client, newAuthProofRecorder(testDriveLogger(t)), cid, "test")

	_, err := client.Me(t.Context())
	require.NoError(t, err)
	assert.False(t, hasPersistedAccountAuthRequirement(t, cid))
}

// Validates: R-2.10.47
func TestAttachAccountAuthProof_DoesNotClearOnUnauthorized(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:user-example-com")
	seedAuthScope(t, cid)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, err := w.Write([]byte(`{"error":{"code":"InvalidAuthenticationToken","message":"unauthorized"}}`))
		assert.NoError(t, err)
	}))
	defer srv.Close()

	client := newTestGraphClient(t, srv.URL)
	attachAccountAuthProof(client, newAuthProofRecorder(testDriveLogger(t)), cid, "test")

	_, err := client.Me(t.Context())
	require.ErrorIs(t, err, graph.ErrUnauthorized)
	assert.True(t, hasPersistedAccountAuthRequirement(t, cid))
}

// Validates: R-2.10.45, R-2.10.47
func TestStatusCommand_JSONSurfacesSyncAuthRejectedOffline(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:user-example-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")
	seedAuthScope(t, cid)

	var out bytes.Buffer
	cc := &CLIContext{
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		CfgPath:      cfgPath,
		Flags:        CLIFlags{JSON: true},
		seams:        cliSeams{statusLiveOverlay: noStatusLiveOverlay},
	}

	require.NoError(t, runStatusCommand(t.Context(), cc, false))

	var decoded statusOutput
	require.NoError(t, json.Unmarshal(out.Bytes(), &decoded))
	require.Len(t, decoded.Accounts, 1)
	require.NotNil(t, decoded.Accounts[0].SignInRequired)
	assert.Contains(t, decoded.Accounts[0].SignInRequired.Reason, "OneDrive rejected the saved login")
	assert.Equal(t, 1, decoded.Summary.AccountsRequiringAuth)
}

// Validates: R-2.10.47
func TestStatusCommand_DoesNotClearPersistedAuthScope(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:user-example-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")
	seedAuthScope(t, cid)

	var out bytes.Buffer
	cc := &CLIContext{
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      cfgPath,
		seams:        cliSeams{statusLiveOverlay: noStatusLiveOverlay},
	}

	require.NoError(t, runStatusCommand(t.Context(), cc, false))
	assert.True(t, hasPersistedAccountAuthRequirement(t, cid))
}

// Validates: R-2.10.45
func TestAuthErrorMessage_UsesUnifiedAuthenticationRequiredWording(t *testing.T) {
	notLoggedIn := authErrorMessage(graph.ErrNotLoggedIn)
	assert.Contains(t, notLoggedIn, "Authentication required:")
	assert.Contains(t, notLoggedIn, "onedrive-go login")

	unauthorized := authErrorMessage(graph.ErrUnauthorized)
	assert.Contains(t, unauthorized, "Authentication required:")
	assert.Contains(t, unauthorized, "OneDrive rejected the saved login")
}

// Validates: R-6.6.34
func TestAuthErrorMessage_AADOutcomesArePlain(t *testing.T) {
	t.Parallel()

	mfa := authErrorMessage(fmt.Errorf("refreshing access token: %w: %w", graph.ErrLoginInteractionRequired, graph.ErrUnauthorized))
	assert.Equal(t, "Authentication required: Microsoft requires you to sign in again (multi-factor authentication or a "+
		"sign-in policy asks for it). Run 'onedrive-go login'.", mfa)
	assert.Equal(t, exitSignInRequired, commandExitCode(
		fmt.Errorf("x: %w: %w", graph.ErrLoginInteractionRequired, graph.ErrUnauthorized), false))

	assert.Contains(t, authErrorMessage(graph.ErrLoginAppNotAllowed), "has not allowed onedrive-go")
	assert.Contains(t, authErrorMessage(graph.ErrLoginConsumerNotEnabled), "accepts only work or school accounts")
	assert.Empty(t, authErrorMessage(graph.ErrAuthTransient), "a transient auth fault is not a sign-in message")

	// What the token bridge returns for these outcomes at refresh: status must
	// report the saved login as no longer accepted, not "rejected with a
	// still-valid login".
	for _, outcome := range []error{graph.ErrLoginInteractionRequired, graph.ErrLoginAppNotAllowed, graph.ErrLoginConsumerNotEnabled} {
		refreshErr := fmt.Errorf("refreshing access token: %w: %w: %w", outcome, graph.ErrLoginExpired, graph.ErrUnauthorized)
		assert.Equal(t, authstate.ReasonSavedLoginExpired, signInFailureReason(refreshErr), outcome.Error())
	}
}

// Validates: R-6.6.23
func TestPrintAccountAuthRequirementsText_CountsStateDatabases(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	require.NoError(t, printAccountAuthRequirementsText(&out, []accountAuthRequirement{
		{Email: "a@example.com", DriveType: "personal"},
		{Email: "b@example.com", DriveType: "personal", StateDBs: 1},
		{Email: "c@example.com", DriveType: "business", StateDBs: 2},
	}))

	assert.Contains(t, out.String(), "\n  a@example.com — personal, no state databases\n")
	assert.Contains(t, out.String(), "\n  b@example.com — personal, 1 state database\n")
	assert.Contains(t, out.String(), "\n  c@example.com — business, 2 state databases\n")
}

func TestMergeAuthRequirements_PrefersExistingFieldsAndSorts(t *testing.T) {
	t.Parallel()

	merged := mergeAuthRequirements(
		[]accountAuthRequirement{
			authRequirement(&accountView{
				AccountCanonicalID: driveid.MustCanonicalID("business:b-example-com"), Email: "b@example.com", DriveType: "business",
			}, authHealth{
				Reason: authstate.ReasonMissingLogin,
				Action: authReasonTextFor(authstate.ReasonMissingLogin).Action,
			}),
			authRequirement(&accountView{
				AccountCanonicalID: driveid.MustCanonicalID("personal:a-example-com"), Email: "a@example.com", DisplayName: "Alpha", DriveType: "personal", StateDBCount: 1,
			}, authHealth{
				Reason: authstate.ReasonSyncAuthRejected,
				Action: authReasonTextFor(authstate.ReasonSyncAuthRejected).Action,
			}),
		},
		[]accountAuthRequirement{
			authRequirement(&accountView{
				AccountCanonicalID: driveid.MustCanonicalID("business:b-example-com"), Email: "b@example.com", DisplayName: "Bravo", DriveType: "business", StateDBCount: 2,
			}, authHealth{
				Reason: authstate.ReasonInvalidSavedLogin,
				Action: authReasonTextFor(authstate.ReasonInvalidSavedLogin).Action,
			}),
			{},
		},
	)

	require.Len(t, merged, 2)
	assert.Equal(t, "a@example.com", merged[0].Email)
	assert.Equal(t, "b@example.com", merged[1].Email)
	assert.Equal(t, "Bravo", merged[1].DisplayName)
	assert.Equal(t, "business", merged[1].DriveType)
	assert.Equal(t, 2, merged[1].StateDBs)
	assert.Equal(t, authstate.ReasonMissingLogin, merged[1].Reason)
	assert.Equal(t, authReasonTextFor(authstate.ReasonMissingLogin).Action, merged[1].Action)
}

// Two accounts at one address are two requirements: they merge by account,
// never by address (R-3.5.2).
//
// Validates: R-3.5.2
func TestMergeAuthRequirements_KeepsTwoAccountsAtOneAddressApart(t *testing.T) {
	t.Parallel()

	merged := mergeAuthRequirements(
		[]accountAuthRequirement{
			authRequirement(&accountView{
				AccountCanonicalID: driveid.MustCanonicalID("personal:b-example-com"), Email: "b@example.com", DriveType: "personal",
			}, authHealth{
				Reason: authstate.ReasonMissingLogin,
				Action: authReasonTextFor(authstate.ReasonMissingLogin).Action,
			}),
		},
		[]accountAuthRequirement{
			authRequirement(&accountView{
				AccountCanonicalID: driveid.MustCanonicalID("business:b-example-com"), Email: "b@example.com", DisplayName: "Bravo", DriveType: "business", StateDBCount: 1,
			}, authHealth{
				Reason: authstate.ReasonInvalidSavedLogin,
				Action: authReasonTextFor(authstate.ReasonInvalidSavedLogin).Action,
			}),
		},
	)

	require.Len(t, merged, 2)
	assert.ElementsMatch(t, []string{"personal", "business"}, []string{merged[0].DriveType, merged[1].DriveType})
}

func TestAuthReasonTextAndAction_ReturnExpectedStrings(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "No saved login was found for this account.", authReasonTextFor(authstate.ReasonMissingLogin).Reason)
	assert.Equal(t, "The saved login for this account is invalid or unreadable.", authReasonTextFor(authstate.ReasonInvalidSavedLogin).Reason)
	assert.Equal(t, "OneDrive rejected the saved login for this account.", authReasonTextFor(authstate.ReasonSyncAuthRejected).Reason)
	assert.Empty(t, authReasonTextFor("unknown").Reason)

	assert.Equal(t, "Run 'onedrive-go login' to sign in.", authReasonTextFor(authstate.ReasonMissingLogin).Action)
	assert.Equal(t, "Run 'onedrive-go login' to sign in.", authReasonTextFor(authstate.ReasonInvalidSavedLogin).Action)
	assert.Equal(t, "Run 'onedrive-go status' to re-check access, or 'onedrive-go login' to sign in again.", authReasonTextFor(authstate.ReasonSyncAuthRejected).Action)
	assert.Empty(t, authReasonTextFor("unknown").Action)
}

// Checking a saved login is not loading it: the health check behind status
// and drive list only reads the file, so a command that then loads the token
// for real logs "loaded saved token" once per run, not twice.
func TestInspectSavedLogin_DoesNotLogATokenLoad(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:user-example-com")
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user-example-com.json")

	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))

	assert.Empty(t, inspectSavedLogin(cid, logger))
	assert.NotContains(t, logs.String(), "loaded saved token")
}
