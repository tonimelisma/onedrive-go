package cli

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/authstate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/tokenfile"
)

const (
	authTestUserID1          = "u1"
	authTestDisplayNameAlice = "Alice"
)

func TestAccountView_SelectableForLogout(t *testing.T) {
	tests := []struct {
		name       string
		entry      accountView
		known      bool
		selectable bool
	}{
		{name: "no address", entry: accountView{}},
		{name: "usable login", entry: accountView{Email: "ready@example.com"}, known: true, selectable: true},
		{
			name:  "missing login",
			entry: accountView{Email: "missing@example.com", SavedLoginReason: authstate.ReasonMissingLogin},
			known: true,
		},
		{
			name:  "invalid login",
			entry: accountView{Email: "invalid@example.com", SavedLoginReason: authstate.ReasonInvalidSavedLogin},
			known: true,
		},
		{
			name:  "login rejected by a sync",
			entry: accountView{Email: "rejected@example.com", AuthRequirementReason: authstate.ReasonSyncAuthRejected},
			known: true, selectable: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.known, tt.entry.known())
			assert.Equal(t, tt.selectable, tt.entry.selectableForLogout())
		})
	}
}

func TestCanonicalIDForToken(t *testing.T) {
	tests := []struct {
		name     string
		account  string
		driveIDs []driveid.CanonicalID
		want     string
	}{
		{
			"personal drive",
			"alice@example.com",
			[]driveid.CanonicalID{driveid.MustCanonicalID("personal:alice@example.com")},
			"personal:alice@example.com",
		},
		{
			"business preferred over sharepoint",
			"alice@contoso.com",
			[]driveid.CanonicalID{
				driveid.MustCanonicalID("sharepoint:alice@contoso.com:site:lib"),
				driveid.MustCanonicalID("business:alice@contoso.com"),
			},
			"business:alice@contoso.com",
		},
		{
			"all sharepoint falls back to business prefix",
			"alice@contoso.com",
			[]driveid.CanonicalID{driveid.MustCanonicalID("sharepoint:alice@contoso.com:site:lib")},
			"business:alice@contoso.com",
		},
		{
			"empty returns zero",
			"nobody@example.com",
			nil,
			"",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := canonicalIDForToken(tt.account, tt.driveIDs)
			assert.Equal(t, tt.want, got.String())
		})
	}
}

func TestDrivesForAccount(t *testing.T) {
	cfg := &config.Config{
		Drives: map[driveid.CanonicalID]config.Drive{
			driveid.MustCanonicalID("personal:alice@example.com"):                  {},
			driveid.MustCanonicalID("business:alice@example.com"):                  {},
			driveid.MustCanonicalID("sharepoint:alice@example.com:marketing:Docs"): {},
			driveid.MustCanonicalID("personal:bob@example.com"):                    {},
		},
	}

	drives := drivesForAccount(cfg, "alice@example.com")

	assert.Len(t, drives, 3)
	assert.Contains(t, drives, driveid.MustCanonicalID("personal:alice@example.com"))
	assert.Contains(t, drives, driveid.MustCanonicalID("business:alice@example.com"))
	assert.Contains(t, drives, driveid.MustCanonicalID("sharepoint:alice@example.com:marketing:Docs"))
}

func TestFindTokenFallback(t *testing.T) {
	// findTokenFallback probes the data directory for existing token files,
	// so the test gives it an empty one of its own.
	setTestDriveHome(t)

	// With no token files on disk, should default to personal.
	got, err := findTokenFallback("nobody@example.com", slog.Default())
	require.NoError(t, err)
	assert.Equal(t, driveid.MustCanonicalID("personal:nobody@example.com"), got)
}

func writeTokenFallbackFixture(t *testing.T, tokenID driveid.CanonicalID) {
	t.Helper()

	tokenPath := config.DriveTokenPath(tokenID)
	if tokenPath == "" {
		t.Skip("cannot determine token path on this platform")
	}

	require.NoError(t, os.MkdirAll(filepath.Dir(tokenPath), 0o700))
	require.NoError(t, os.WriteFile(tokenPath, []byte("{}"), 0o600))
	t.Cleanup(func() { removeTestPath(t, tokenPath) })
}

func TestFindTokenFallback_ExistingToken(t *testing.T) {
	// The fixture writes a token file, so it must land in the test's own data
	// directory and never in the one the shell's environment names.
	setTestDriveHome(t)

	tests := []struct {
		name    string
		account string
		tokenID driveid.CanonicalID
	}{
		{
			name:    "PersonalExists",
			account: "test-fallback@example.com",
			tokenID: driveid.MustCanonicalID("personal:test-fallback@example.com"),
		},
		{
			name:    "BusinessExists",
			account: "test-fallback-biz@example.com",
			tokenID: driveid.MustCanonicalID("business:test-fallback-biz@example.com"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			writeTokenFallbackFixture(t, tt.tokenID)

			got, err := findTokenFallback(tt.account, slog.Default())
			require.NoError(t, err)
			assert.Equal(t, tt.tokenID, got)
		})
	}
}

func TestPrintLoginSuccess_DoesNotPanic(t *testing.T) {
	// Verify the print functions don't panic with various inputs.
	var buf bytes.Buffer
	require.NoError(t, printLoginSuccess(&buf, "personal", "user@outlook.com", "", "~/OneDrive"))
	require.NoError(t, printLoginSuccess(&buf, "business", "alice@contoso.com", "Contoso Ltd", "~/OneDrive - Contoso"))
	require.NoError(t, printLoginSuccess(&buf, "business", "bob@example.com", "", "~/OneDrive - Business"))
	require.NoError(t, printLoginSuccess(&buf, "documentLibrary", "carol@example.com", "", "~/SP"))
}

// Validates: R-6.6.24
func TestPrintLoginSuccess_SaysWhereFilesGoAndWhatToRunNext(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printLoginSuccess(&buf, "personal", "user@example.com", "", "~/OneDrive"))

	out := buf.String()
	assert.Contains(t, out, "Signed in as user@example.com (personal account).")
	assert.Contains(t, out, "Your files will sync to ~/OneDrive.")
	assert.Contains(t, out, "onedrive-go sync")
	assert.NotContains(t, out, "personal:user@example.com", "canonical IDs are internal identifiers")
}

// Validates: R-6.6.24
func TestDeviceLoginInstructions_ExplainCodeExpiryAndWaiting(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 23, 22, 0, 0, 0, time.Local)
	text := deviceLoginInstructions(graph.DeviceAuth{
		UserCode:        "ABCD1234E",
		VerificationURI: "https://login.microsoft.com/device",
		Expiry:          now.Add(15 * time.Minute),
	}, "user@example.com", now)

	assert.Contains(t, text, "https://login.microsoft.com/device")
	assert.Contains(t, text, "    ABCD1234E\n")
	assert.Contains(t, text, "Sign in as user@example.com.")
	assert.Contains(t, text, "expires at 22:15 (in 15 min)")
	assert.Contains(t, text, "Other ways to sign in")
	assert.Contains(t, text, "Waiting for you to finish signing in")
}

// The wait is rounded to the minute, as the clock time is, and said in
// human units.
//
// Validates: R-6.6.24, R-6.6.38
func TestDeviceLoginInstructions_TheWaitIsSaidToTheMinute(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 10, 23, 22, 0, 0, 0, time.Local)
	text := deviceLoginInstructions(graph.DeviceAuth{
		UserCode:        "ABCD1234E",
		VerificationURI: "https://login.microsoft.com/device",
		Expiry:          now.Add(time.Minute + 20*time.Second),
	}, "", now)

	assert.Contains(t, text, "\n\nThe code expires at 22:01 (in 1 min).\n")
}

// Validates: R-6.8.30
//
// Login installs its sign-in under the sign-in file's lock: while another
// process holds it (a refresh of the same account), the install waits and
// writes nothing; once it is released the final file holds the sign-in and
// the pending file is gone. The undo of a failed enrollment takes the lock
// as well.
func TestLogin_InstallsTokenUnderLock(t *testing.T) {
	dir := t.TempDir()
	pending := filepath.Join(dir, "pending.json")
	final := filepath.Join(dir, "nested", "token_personal_installed@example.com.json")
	require.NoError(t, tokenfile.Save(pending, &oauth2.Token{AccessToken: "made-up-access", RefreshToken: "made-up-refresh"}))

	release, err := tokenfile.AcquireLock(t.Context(), final)
	require.NoError(t, err)
	waitEnds, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = installLoginToken(waitEnds, pending, final)
	require.ErrorIs(t, err, tokenfile.ErrLockWaitEnded)
	_, statErr := os.Stat(final)
	require.ErrorIs(t, statErr, fs.ErrNotExist, "nothing is written while another process holds the lock")

	require.NoError(t, release())
	undo, err := installLoginToken(t.Context(), pending, final)
	require.NoError(t, err)
	installed, err := tokenfile.Load(final)
	require.NoError(t, err)
	assert.Equal(t, "made-up-refresh", installed.RefreshToken)
	_, statErr = os.Stat(pending)
	require.ErrorIs(t, statErr, fs.ErrNotExist)

	require.NoError(t, undo())
	_, statErr = os.Stat(final)
	require.ErrorIs(t, statErr, fs.ErrNotExist, "the undo removes a sign-in that was not there before")
}

// Validates: R-6.8.30
//
// The undo of a failed enrollment puts back the sign-in the install
// replaced, read under the install's lock: a refresh another process saved
// while the install waited for the lock is what comes back, not the copy the
// file held before, whose refresh token that refresh replaced.
func TestLogin_UndoRestoresTheSignInTheInstallReplaced(t *testing.T) {
	dir := t.TempDir()
	pending := filepath.Join(dir, "pending.json")
	final := filepath.Join(dir, "token_personal_relogin@example.com.json")
	require.NoError(t, tokenfile.Save(final, madeUpSignIn("old")))
	require.NoError(t, tokenfile.Save(pending, madeUpSignIn("new")))

	// Another process refreshes under the lock while the login waits for it.
	release, err := tokenfile.AcquireLock(t.Context(), final)
	require.NoError(t, err)
	type installResult struct {
		undo func() error
		err  error
	}
	installed := make(chan installResult, 1)
	go func() {
		undo, installErr := installLoginToken(t.Context(), pending, final)
		installed <- installResult{undo: undo, err: installErr}
	}()
	require.NoError(t, tokenfile.Save(final, madeUpSignIn("refreshed")))
	require.NoError(t, release())

	result := <-installed
	require.NoError(t, result.err)
	require.NoError(t, result.undo())
	restored, err := tokenfile.Load(final)
	require.NoError(t, err)
	assert.Equal(t, madeUpSignIn("refreshed").RefreshToken, restored.RefreshToken)
}

// madeUpSignIn is a sign-in of made-up tokens named after name.
func madeUpSignIn(name string) *oauth2.Token {
	return &oauth2.Token{AccessToken: "made-up-access-" + name, RefreshToken: "made-up-refresh-" + name}
}

func TestValidateBrowserAuthURL(t *testing.T) {
	tests := []struct {
		name    string
		rawURL  string
		wantErr string
	}{
		{
			name:   "microsoft login host allowed",
			rawURL: "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=test",
		},
		{
			name:   "loopback allowed for tests",
			rawURL: "http://127.0.0.1:8080/callback",
		},
		{
			name:   "localhost https allowed",
			rawURL: "https://localhost:8443/callback",
		},
		{
			name:    "rejects insecure remote host",
			rawURL:  "http://login.microsoftonline.com/common/oauth2/v2.0/authorize",
			wantErr: "must use https",
		},
		{
			name:    "rejects userinfo",
			rawURL:  "https://user@login.microsoftonline.com/common/oauth2/v2.0/authorize",
			wantErr: "must not contain userinfo",
		},
		{
			name:    "rejects empty host",
			rawURL:  "https:///callback",
			wantErr: "host is empty",
		},
		{
			name:    "rejects loopback with non-http scheme",
			rawURL:  "ftp://127.0.0.1:8080/callback",
			wantErr: "loopback host must use http or https",
		},
		{
			name:    "rejects untrusted host",
			rawURL:  "https://evil.example.com/callback",
			wantErr: "is not allowed",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := validateBrowserAuthURL(tt.rawURL)
			if tt.wantErr == "" {
				require.NoError(t, err)
				assert.Equal(t, tt.rawURL, got)

				return
			}

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestPendingTokenPath(t *testing.T) {
	t.Setenv("XDG_DATA_HOME", t.TempDir())

	assert.Equal(t, filepath.Join(config.DefaultDataDir(), pendingTokenFile), pendingTokenPath())
}

func TestBrowserHostAllowed(t *testing.T) {
	assert.True(t, browserHostAllowed("login.microsoftonline.com"))
	assert.True(t, browserHostAllowed("tenant.login.microsoftonline.com"))
	assert.True(t, browserHostAllowed("tenant.login.live.com"))
	assert.False(t, browserHostAllowed("example.com"))
}

func TestIsLoopbackBrowserHost(t *testing.T) {
	assert.True(t, isLoopbackBrowserHost("localhost"))
	assert.True(t, isLoopbackBrowserHost("127.0.0.1"))
	assert.True(t, isLoopbackBrowserHost("::1"))
	assert.False(t, isLoopbackBrowserHost("192.168.1.10"))
}

func TestBrowserOpenCommand(t *testing.T) {
	command, err := browserOpenCommand("darwin")
	require.NoError(t, err)
	assert.Equal(t, "open", command)

	command, err = browserOpenCommand("linux")
	require.NoError(t, err)
	assert.Equal(t, "xdg-open", command)

	_, err = browserOpenCommand("windows")
	require.Error(t, err)
}

func TestOpenBrowser_RejectsUntrustedURL(t *testing.T) {
	err := openBrowser(context.Background(), "https://evil.example.com/callback?access_token=secret-token")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not allowed")
	assert.NotContains(t, err.Error(), "secret-token")
}

func TestOpenBrowser_StartsValidatedCommand(t *testing.T) {
	command, err := browserOpenCommand(runtime.GOOS)
	if err != nil {
		t.Skipf("unsupported platform for browser launch test: %v", err)
	}

	const executablePerms = 0o755
	const authURL = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=test"

	tempDir := t.TempDir()
	outputPath := filepath.Join(tempDir, "browser-url.txt")
	scriptPath := filepath.Join(tempDir, command)
	script := "#!/bin/sh\nprintf '%s' \"$1\" > \"$ONEDRIVE_GO_TEST_BROWSER_OUT\"\n"
	require.NoError(t, os.WriteFile(scriptPath, []byte(script), executablePerms))

	t.Setenv("PATH", tempDir)
	t.Setenv("ONEDRIVE_GO_TEST_BROWSER_OUT", outputPath)

	require.NoError(t, openBrowser(t.Context(), authURL))

	require.Eventually(t, func() bool {
		data, readErr := localpath.ReadFile(outputPath)
		return readErr == nil && string(data) == authURL
	}, eventWait, 25*time.Millisecond, "the browser command did not receive the URL")
}

// The launcher can start and then fail, with no display for one, which the
// login never sees: the address is printed whatever the launch did, under
// --quiet too.
//
// Validates: R-3.1.2
func TestOpenSignInPage_AlwaysPrintsTheAddress(t *testing.T) {
	command, err := browserOpenCommand(runtime.GOOS)
	if err != nil {
		t.Skipf("unsupported platform for browser launch test: %v", err)
	}

	const executablePerms = 0o755
	const authURL = "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=test"

	failing := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(failing, command), []byte("#!/bin/sh\nexit 3\n"), executablePerms))

	for name, path := range map[string]string{"the launcher fails": failing, "no launcher": t.TempDir()} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("PATH", path)

			var status bytes.Buffer
			cc := &CLIContext{Flags: CLIFlags{Quiet: true}, StatusWriter: &status, Logger: slog.New(slog.DiscardHandler)}
			openErr := cc.openSignInPage(t.Context(), authURL)

			assert.Equal(t, path != failing, openErr != nil)
			assert.Contains(t, status.String(), authURL)
		})
	}
}

func TestOpenBrowser_CommandStartFailure(t *testing.T) {
	_, err := browserOpenCommand(runtime.GOOS)
	if err != nil {
		t.Skipf("unsupported platform for browser launch test: %v", err)
	}

	t.Setenv("PATH", t.TempDir())

	err = openBrowser(t.Context(), "https://login.microsoftonline.com/common/oauth2/v2.0/authorize?client_id=test&nonce=secret-token")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "start browser command")
	assert.NotContains(t, err.Error(), "secret-token")
}

// resolveLogoutAccount is logout's account choice without --account, from the
// catalog on disk.
func resolveLogoutAccount(ctx context.Context, cfg *config.Config, purge bool, logger *slog.Logger) (string, error) {
	stored, err := config.LoadCatalog()
	if err != nil {
		return "", fmt.Errorf("loading catalog: %w", err)
	}

	return resolveLogoutAccountWithCatalog(ctx, cfg, stored, "", purge, logger)
}

// Validates: R-3.1.4
func TestResolveLogoutAccount_PurgeAutoSelectsSingleKnownAccountWithoutSavedLogin(t *testing.T) {
	setTestDriveHome(t)

	dataDir := config.DefaultDataDir()
	require.NoError(t, os.MkdirAll(dataDir, 0o700))

	seedCatalogAccount(t, driveid.MustCanonicalID("personal:alice@outlook.com"), func(account *config.CatalogAccount) {
		account.UserID = authTestUserID1
		account.DisplayName = authTestDisplayNameAlice
	})

	cfg := config.DefaultConfig()
	logger := slog.Default()

	email, err := resolveLogoutAccount(t.Context(), cfg, true, logger)
	require.NoError(t, err)
	assert.Equal(t, "alice@outlook.com", email)
}

// Validates: R-3.1.3
func TestResolveLogoutAccount_PlainLogoutRequiresUsableSavedLogin(t *testing.T) {
	setTestDriveHome(t)

	dataDir := config.DefaultDataDir()
	require.NoError(t, os.MkdirAll(dataDir, 0o700))

	seedCatalogAccount(t, driveid.MustCanonicalID("personal:alice@outlook.com"), func(account *config.CatalogAccount) {
		account.UserID = authTestUserID1
	})

	cfg := config.DefaultConfig()
	logger := slog.Default()

	_, err := resolveLogoutAccount(t.Context(), cfg, false, logger)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no accounts with saved logins are available for plain logout")
	assert.Contains(t, err.Error(), "alice@outlook.com")
}

// Validates: R-3.1.3
func TestResolveLogoutAccount_AutoSelectsSingleKnownAccountWithUsableSavedLogin(t *testing.T) {
	setTestDriveHome(t)

	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_alice@outlook.com.json")

	cfg := config.DefaultConfig()
	logger := slog.Default()

	email, err := resolveLogoutAccount(t.Context(), cfg, false, logger)
	require.NoError(t, err)
	assert.Equal(t, "alice@outlook.com", email)
}

// Validates: R-3.1.3
func TestResolveLogoutAccount_MultipleUsableSavedLoginsRequireAccount(t *testing.T) {
	setTestDriveHome(t)

	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_alice@outlook.com.json")
	writeTestTokenFile(t, config.DefaultDataDir(), "token_business_bob@contoso.com.json")

	cfg := config.DefaultConfig()
	logger := slog.Default()

	_, err := resolveLogoutAccount(t.Context(), cfg, false, logger)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "multiple accounts with saved logins")
	assert.Contains(t, err.Error(), "alice@outlook.com")
	assert.Contains(t, err.Error(), "bob@contoso.com")
}

// Validates: R-3.1.5
func TestCatalogAuthRequirements_FindsOfflineAuthRequiredAccounts(t *testing.T) {
	setTestDriveHome(t)

	dataDir := config.DefaultDataDir()
	require.NoError(t, os.MkdirAll(dataDir, 0o700))

	// Catalog account without token -> auth required.
	seedCatalogAccount(t, driveid.MustCanonicalID("personal:alice@outlook.com"), func(account *config.CatalogAccount) {
		account.UserID = authTestUserID1
		account.DisplayName = snapshotTestDisplayNameAliceSmith
	})

	// Catalog account WITH token -> still authenticated.
	seedCatalogAccount(t, driveid.MustCanonicalID("business:bob@contoso.com"), func(account *config.CatalogAccount) {
		account.UserID = "u2"
		account.DisplayName = "Bob Jones"
	})
	writeTestTokenFile(t, dataDir, "token_business_bob@contoso.com.json")

	// Also create a state DB for alice to verify the count.
	require.NoError(t, os.WriteFile(
		filepath.Join(dataDir, "state_personal_alice@outlook.com.db"),
		[]byte{}, 0o600,
	))

	cfg := config.DefaultConfig()
	logger := slog.Default()
	stored, err := config.LoadCatalog()
	require.NoError(t, err)

	views, err := buildAccountViews(t.Context(), cfg, stored, logger)
	require.NoError(t, err)
	authRequired := accountViewAuthRequirements(views, func(accountView) bool {
		return true
	})
	require.Len(t, authRequired, 1)
	assert.Equal(t, "alice@outlook.com", authRequired[0].Email)
	assert.Equal(t, "personal", authRequired[0].DriveType)
	assert.Equal(t, "Alice Smith", authRequired[0].DisplayName)
	assert.Equal(t, 1, authRequired[0].StateDBs)
	assert.Equal(t, authstate.ReasonMissingLogin, authRequired[0].Reason)
}

// Validates: R-3.1.4
func TestPurgeOrphanedFiles(t *testing.T) {
	setTestDriveHome(t)

	dataDir := config.DefaultDataDir()
	require.NoError(t, os.MkdirAll(dataDir, 0o700))

	// Create an orphaned state DB for alice. Catalog-backed metadata is not a
	// filesystem artifact anymore, so purge cleanup only removes retained state.
	aliceState := "state_personal_alice@outlook.com.db"
	require.NoError(t, os.WriteFile(filepath.Join(dataDir, aliceState), []byte(`{}`), 0o600))

	// Also create a file for bob — should NOT be removed.
	require.NoError(t, os.WriteFile(
		filepath.Join(dataDir, "state_personal_bob@outlook.com.db"),
		[]byte{}, 0o600,
	))

	logger := slog.Default()
	err := purgeOrphanedFiles(t.Context(), io.Discard, purgeScope{email: "alice@outlook.com"}, nil, logger)
	require.NoError(t, err)

	// Alice's retained state should be gone.
	_, statErr := os.Stat(filepath.Join(dataDir, aliceState))
	assert.True(t, os.IsNotExist(statErr), "expected %s to be deleted", aliceState)

	// Bob's file should remain.
	_, statErr = os.Stat(filepath.Join(dataDir, "state_personal_bob@outlook.com.db"))
	assert.NoError(t, statErr, "bob's state DB should remain")
}

// Validates: R-2.10.47
func TestRunStatusCommand_ClearsPersistedAuthScopeAfterSuccessfulAuthenticatedProof(t *testing.T) {
	setTestDriveHome(t)

	const primaryDrivePath = "/me/drive"

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:user@example.com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/OneDrive"))
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_user@example.com.json")
	seedAuthScope(t, cid)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")

		switch r.URL.Path {
		case testGraphMePath:
			writeTestResponse(t, w, `{
				"id": "user-123",
				"displayName": "Test User",
				"mail": "user@example.com",
				"userPrincipalName": "user@example.com"
			}`)
		case primaryDrivePath:
			writeTestResponse(t, w, `{"id":"drive-123","name":"OneDrive","driveType":"personal","quota":{"used":1,"total":2}}`)
		default:
			assert.Fail(t, "unexpected graph path", "path=%s", r.URL.Path)
			http.Error(w, "unexpected graph path", http.StatusInternalServerError)
		}
	}))
	defer srv.Close()

	var out bytes.Buffer
	cc := &CLIContext{
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      cfgPath,
		GraphBaseURL: srv.URL,
	}

	require.NoError(t, runStatusCommand(t.Context(), cc, false))
	assert.False(t, hasPersistedAccountAuthRequirement(t, cid))
	assert.NotContains(t, out.String(), "Sign-in required")
	assert.Contains(t, out.String(), "Storage: 1 B of 2 B used")
}
