package cli

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	gosynctest "testing/synctest"

	"github.com/tonimelisma/onedrive-go/internal/authstate"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// discoveryTestAccounts are count signed-in personal accounts, as the account
// snapshot hands them to drive discovery, sorted by email.
func discoveryTestAccounts(count int) []accountView {
	accounts := make([]accountView, 0, count)
	for i := range count {
		email := fmt.Sprintf("user%02d@example.com", i)
		accounts = append(accounts, accountView{
			Email:              email,
			DriveType:          driveid.DriveTypePersonal,
			AccountCanonicalID: personalAccountAt(email),
		})
	}

	return accounts
}

// discoveryTestRuntime is a runtime whose every sign-in load is loadToken, so
// a discovery under test sends no request.
func discoveryTestRuntime(loadToken func(tokenPath string) (graph.TokenSource, error)) *driveops.SessionRuntime {
	runtime := driveops.NewSessionRuntime("test/1.0", slog.New(slog.DiscardHandler))
	runtime.TokenSourceFn = func(tokenPath string, _ *slog.Logger) (graph.TokenSource, error) {
		return loadToken(tokenPath)
	}

	return runtime
}

// Drive discovery reads at most discoveryConcurrency accounts at once, however
// many are signed in, and still reads every one of them. Each account's
// sign-in load holds its read open until the test releases it; inside the
// bubble, once every goroutine is blocked, the loads under way are exactly
// the accounts read at once.
//
// Validates: R-3.3.2
func TestDiscoverAvailableDrives_ReadsAtMostTheDiscoveryBoundOfAccountsAtOnce(t *testing.T) {
	setTestDriveHome(t)
	accounts := discoveryTestAccounts(discoveryConcurrency + 3)

	gosynctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		var (
			mu      sync.Mutex // guards reading
			reading int
		)
		runtime := discoveryTestRuntime(func(string) (graph.TokenSource, error) {
			mu.Lock()
			reading++
			mu.Unlock()
			<-release

			return nil, graph.ErrNotLoggedIn
		})
		logger := slog.New(slog.DiscardHandler)

		found := make(chan []accountFinding, 1)
		go func() {
			_, findings, _ := discoverAvailableDrives(t.Context(), config.DefaultConfig(), accounts,
				sharePointSiteLimit, logger, newAuthProofRecorder(logger), runtime)
			found <- findings
		}()

		gosynctest.Wait()
		mu.Lock()
		assert.Equal(t, discoveryConcurrency, reading, "the accounts read at once")
		mu.Unlock()
		close(release)

		missing := accountFinding{SignIn: authstate.ReasonMissingLogin}
		assert.Equal(t, slices.Repeat([]accountFinding{missing}, len(accounts)), <-found, "every account is read")
	})
}

// A panic while one account's drives are listed is that account's degraded
// notice; the other accounts are read and report as they would without it
// (R-6.3.10).
//
// Validates: R-3.3.2, R-6.3.10
func TestDiscoverAvailableDrives_APanicIsThatAccountsDegradedNotice(t *testing.T) {
	if !synctest.InChild(t) {
		synctest.RequireChildPassed(t, synctest.RunInChild(t))
		return
	}

	setTestDriveHome(t)
	accounts := discoveryTestAccounts(discoveryConcurrency + 1)
	panicking := accounts[1]
	runtime := discoveryTestRuntime(func(tokenPath string) (graph.TokenSource, error) {
		if strings.Contains(tokenPath, panicking.AccountCanonicalID.AccountID()) {
			panic("token load exploded")
		}

		return nil, graph.ErrNotLoggedIn
	})
	logger := slog.New(slog.DiscardHandler)

	entries, findings, gaps := discoverAvailableDrives(t.Context(), config.DefaultConfig(), accounts,
		sharePointSiteLimit, logger, newAuthProofRecorder(logger), runtime)

	assert.Empty(t, entries)
	assert.Equal(t, sharePointGaps{}, gaps)
	want := slices.Repeat([]accountFinding{{SignIn: authstate.ReasonMissingLogin}}, len(accounts))
	want[1] = accountFinding{Degraded: driveCatalogUnavailableReason}
	assert.Equal(t, want, findings)
}

// A stop before the discoveries start ends drive list with the stop. Which of
// the two still starts is up to the scheduler, so the command runs often
// enough to meet a run in which neither does.
//
// Validates: R-3.3.2
func TestDriveList_AStopBeforeTheDiscoveriesEndsWithTheCancellation(t *testing.T) {
	setTestDriveHome(t)
	seedCatalogAccount(t, driveid.MustCanonicalID("personal:user-example-com"), nil)
	ctx, stop := context.WithCancel(t.Context())
	stop()

	for range 32 {
		cc := &CLIContext{
			Logger:       testDriveLogger(t),
			OutputWriter: &bytes.Buffer{},
			StatusWriter: &bytes.Buffer{},
			CfgPath:      filepath.Join(t.TempDir(), "config.toml"),
		}
		require.ErrorIs(t, runDriveListWithContext(ctx, cc, false), context.Canceled)
	}
}
