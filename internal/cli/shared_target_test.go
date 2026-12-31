package cli

import (
	"bytes"
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// sharedTargetForTest is the target a selector names, reached with the
// personal account its ID names.
func sharedTargetForTest(t *testing.T, selector string) *sharedTarget {
	t.Helper()

	id := synctest.CanonicalID(selector)

	return &sharedTarget{ID: id, Account: synctest.CanonicalID("personal:" + id.AccountID()), Email: "user@example.com"}
}

// A personal and a work account can share an address. The ID of a shared item
// says which of them reaches it, and a sharing link is opened with the one
// --account names, which the address alone does not.
//
// Validates: R-1.6.2, R-3.2.7, R-3.5.2
func TestSharedTarget_TwoAccountsAtOneAddress(t *testing.T) {
	setTestDriveHome(t)
	const address = "both@example.com"
	personal := canonicalIDOfUser(t, driveid.DriveTypePersonal, identityTestUserID)
	business := canonicalIDOfUser(t, driveid.DriveTypeBusiness, identityTestUserID)
	for _, account := range []driveid.CanonicalID{personal, business} {
		seedCatalogAccount(t, account, func(record *config.CatalogAccount) { record.Email = address })
		writeAccessTokenFile(t, account, "token")
	}

	byID := func(account, flag string) (*sharedTarget, error) {
		cc := &CLIContext{Flags: CLIFlags{Account: flag}, Logger: testDriveLogger(t)}
		target, _, err := resolveSharedTargetBootstrap(t.Context(), newStatCmd(), []string{"shared:" + account + ":drv:item"}, cc)

		return target, err
	}
	for _, account := range []driveid.CanonicalID{personal, business} {
		for _, flag := range []string{"", account.String()} {
			target, err := byID(account.AccountID(), flag)
			require.NoError(t, err)
			assert.Equal(t, account, target.Account)
			assert.Equal(t, address, target.Email)
		}

		linked, err := sharedLinkAccount(account.String(), testDriveLogger(t))
		require.NoError(t, err)
		assert.Equal(t, account, linked)
	}

	_, err := byID(personal.AccountID(), business.String())
	require.ErrorContains(t, err, "is not the account of the shared item, "+personal.String())
	for _, flag := range []string{address, "Both@Example.com"} {
		_, err = byID(personal.AccountID(), flag)
		require.ErrorContains(t, err, "--account "+personal.String())
		_, err = sharedLinkAccount(flag, testDriveLogger(t))
		require.ErrorContains(t, err, "--account "+business.String())
	}
	_, err = sharedLinkAccount("", testDriveLogger(t))
	require.ErrorContains(t, err, "use --account")
}

// Validates: R-1.6.2
func TestSharedTarget_AnUnknownAccountAsksForASignIn(t *testing.T) {
	setTestDriveHome(t)

	_, err := signedInAccount("nobody@example.com")
	require.ErrorContains(t, err, "no account nobody@example.com is signed in")

	cc := &CLIContext{Logger: testDriveLogger(t)}
	_, _, err = resolveSharedTargetBootstrap(t.Context(), newStatCmd(), []string{"shared:aaaabbbbcccc:drv:item"}, cc)
	require.ErrorContains(t, err, "no account aaaabbbbcccc is signed in")
}

func TestResolveSharedTargetBootstrap_SelectorSkipsConfig(t *testing.T) {
	setTestDriveHome(t)
	seedCatalogAccount(t, synctest.CanonicalID("personal:alice-example-com"), nil)

	cc := &CLIContext{
		Flags:        CLIFlags{},
		Logger:       testDriveLogger(t),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
	}

	target, found, err := resolveSharedTargetBootstrap(
		context.Background(),
		newStatCmd(),
		[]string{"shared:alice-example-com:b!drive1234567890:01DEF456"},
		cc,
	)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, target)

	assert.Equal(t, "shared:alice-example-com:b!drive1234567890:01DEF456", target.ID.String())
	assert.Equal(t, synctest.CanonicalID("personal:alice-example-com"), target.Account)
	assert.Equal(t, "alice@example.com", target.Email)
}

func TestResolveSharedTargetBootstrap_RawURLRequiresAccountWithMultipleLogins(t *testing.T) {
	setTestDriveHome(t)
	dataDir := config.DefaultDataDir()
	writeTestTokenFile(t, dataDir, "token_personal_a-example-com.json")
	writeTestTokenFile(t, dataDir, "token_personal_b-example-com.json")

	cc := &CLIContext{
		Flags:        CLIFlags{},
		Logger:       testDriveLogger(t),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
	}

	target, found, err := resolveSharedTargetBootstrap(
		context.Background(),
		newStatCmd(),
		[]string{"https://1drv.ms/t/c/example/abcdef"},
		cc,
	)
	require.Error(t, err)
	assert.False(t, found)
	assert.Nil(t, target)
	assert.Contains(t, err.Error(), "use --account")
}

// Validates: R-1.2.5, R-1.3.5, R-1.6.2
func TestResolveSharedTargetBootstrap_RawURLResolvesToSelector(t *testing.T) {
	setTestDriveHome(t)
	dataDir := config.DefaultDataDir()
	writeTestTokenFile(t, dataDir, "token_personal_user-example-com.json")

	rawURL := "https://1drv.ms/t/c/example/abcdef?e=xyz"
	expectedToken := "u!" + base64.RawURLEncoding.EncodeToString([]byte(rawURL))

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/shares/"+expectedToken+"/driveItem", r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		writeTestResponse(t, w, `{
			"id": "owner-item-123",
			"name": "Shared Document.docx",
			"size": 42,
			"createdDateTime": "2026-04-03T00:00:00Z",
			"lastModifiedDateTime": "2026-04-03T00:00:00Z",
			"parentReference": {"id": "parent", "driveId": "b!drive1234567890"},
			"file": {"mimeType": "application/pdf"}
		}`)
	}))
	defer srv.Close()

	cc := &CLIContext{
		Flags:        CLIFlags{},
		Logger:       testDriveLogger(t),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      config.DefaultConfigPath(),
		GraphBaseURL: srv.URL,
	}

	target, found, err := resolveSharedTargetBootstrap(
		context.Background(),
		newStatCmd(),
		[]string{rawURL},
		cc,
	)
	require.NoError(t, err)
	require.True(t, found)
	require.NotNil(t, target)

	assert.Equal(t, "shared:user-example-com:b!drive1234567890:owner-item-123", target.ID.String())
}

func TestSharedTargetInput(t *testing.T) {
	driveCmd := newDriveCmd()
	driveAddCmd := newDriveAddCmd()
	driveCmd.AddCommand(driveAddCmd)

	tests := []struct {
		name string
		cmd  *cobra.Command
		args []string
		want string
		ok   bool
	}{
		{
			name: "stat selector",
			cmd:  newStatCmd(),
			args: []string{"shared:alice-example-com:drv:item"},
			want: "shared:alice-example-com:drv:item",
			ok:   true,
		},
		{
			name: "get raw url",
			cmd:  newGetCmd(),
			args: []string{"https://1drv.ms/t/c/example"},
			want: "https://1drv.ms/t/c/example",
			ok:   true,
		},
		{
			name: "put second arg only",
			cmd:  newPutCmd(),
			args: []string{"./local.txt", "shared:alice-example-com:drv:item"},
			want: "shared:alice-example-com:drv:item",
			ok:   true,
		},
		{
			name: "put default path mode",
			cmd:  newPutCmd(),
			args: []string{"./local.txt"},
			ok:   false,
		},
		{
			name: "drive add raw url",
			cmd:  driveAddCmd,
			args: []string{"https://1drv.ms/f/c/example"},
			want: "https://1drv.ms/f/c/example",
			ok:   true,
		},
		{
			name: "drive add shared selector",
			cmd:  driveAddCmd,
			args: []string{"shared:alice-example-com:drv:item"},
			want: "shared:alice-example-com:drv:item",
			ok:   true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := sharedTargetInput(tc.cmd, tc.args)
			assert.Equal(t, tc.ok, ok)
			assert.Equal(t, tc.want, got)
		})
	}
}

// A sharing link is opened with the one account that needs no sign-in: an
// account whose login has ended still has its file, and status asks for a new
// sign-in to it. When every account needs one, a single account is still the
// one, and its request says why.
//
// Validates: R-1.6.2, R-6.6.23
func TestSharedLinkAccount_AnAccountThatNeedsASignInIsNoChoice(t *testing.T) {
	works := synctest.CanonicalID("personal:alice-example-com")
	ended := synctest.CanonicalID("business:bob-example-com")

	for name, end := range map[string]func(ctx context.Context) error{
		"OneDrive refused it": func(ctx context.Context) error {
			return config.MarkAccountAuthRequired(
				ctx, config.DefaultDataDir(), ended, authstate.ReasonSavedLoginExpired)
		},
		"its file is damaged": func(context.Context) error {
			return os.WriteFile(config.DriveTokenPath(ended), []byte("{}"), 0o600)
		},
	} {
		t.Run(name, func(t *testing.T) {
			setTestDriveHome(t)
			seedCatalogAccount(t, ended, nil)
			writeAccessTokenFile(t, ended, "token")
			require.NoError(t, end(t.Context()))

			account, err := sharedLinkAccount("", testDriveLogger(t))
			require.NoError(t, err)
			assert.Equal(t, ended, account, "the only account")

			seedCatalogAccount(t, works, nil)
			writeAccessTokenFile(t, works, "token")
			account, err = sharedLinkAccount("", testDriveLogger(t))
			require.NoError(t, err)
			assert.Equal(t, works, account)
		})
	}
}
