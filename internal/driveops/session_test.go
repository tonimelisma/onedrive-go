package driveops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/graphtransport"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
	"github.com/tonimelisma/onedrive-go/internal/tokenfile"
)

// stubTokenSource implements graph.TokenSource for tests.
type stubTokenSource struct{}

func (s *stubTokenSource) Token(context.Context) (string, error) { return "test-token", nil }

func discardLogger() *slog.Logger {
	return slog.New(slog.DiscardHandler)
}

const (
	testDeleteItemPath      = "/drives/abcdef0123456789/items/item-to-delete"
	testDeleteRetryItemPath = "/drives/abcdef0123456789/items/retry-id"
	testDeleteTargetPath    = "/drives/abcdef0123456789/root:/Documents/file.txt:"
	testDeleteParentPath    = "/drives/abcdef0123456789/root:/Documents:/children"
	testNestedTargetPath    = "/drives/abcdef0123456789/root:/Projects/Docs/file.txt:"
	testNestedParentPath    = "/drives/abcdef0123456789/root:/Projects/Docs:/children"
	testNestedExactParent   = "/drives/abcdef0123456789/root:/Projects/Docs:"
	testNestedAncestorPath  = "/drives/abcdef0123456789/root:/Projects:/children"
	testNestedParentByID    = "/drives/abcdef0123456789/items/docs-id/children"

	// testDeleteParentListing is the listing of Documents holding file.txt.
	testDeleteParentListing = `{"value":[{"id":"retry-id","name":"file.txt",` +
		`"parentReference":{"id":"documents-id","path":"/drive/root:/Documents"}}]}`
)

func newSimpleLaggedPathSession(t *testing.T) (*MountSession, *[]string) {
	t.Helper()

	gotPaths := make([]string, 0, 2)
	s := newTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		switch r.URL.Path {
		case testDeleteTargetPath:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"lagging path route"}}`)
		case testDeleteParentPath:
			writeTestResponsef(t, w, testDeleteParentListing)
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))

	return NewMountSession(s, ""), &gotPaths
}

func newRecursiveLaggedPathSession(t *testing.T) (*MountSession, *[]string) {
	t.Helper()

	gotPaths := make([]string, 0, 5)
	s := newTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPaths = append(gotPaths, r.URL.Path)
		switch r.URL.Path {
		case testNestedTargetPath:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"lagging file path"}}`)
		case testNestedParentPath:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"lagging parent path"}}`)
		case testNestedExactParent:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"lagging parent exact path"}}`)
		case testNestedAncestorPath:
			writeTestResponsef(t, w, `{"value":[{"id":"docs-id","name":"Docs","folder":{"childCount":1},`+
				`"parentReference":{"id":"projects-id","path":"/drive/root:/Projects"}}]}`)
		case testNestedParentByID:
			writeTestResponsef(t, w, `{"value":[{"id":"file-id","name":"file.txt"}]}`)
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))

	return NewMountSession(s, ""), &gotPaths
}

// --- CleanRemotePath ---

func TestCleanRemotePath(t *testing.T) {
	tests := []struct {
		name string
		path string
		want string
	}{
		{"root slash", "/", ""},
		{"nested with trailing slash", "/foo/bar/", "foo/bar"},
		{"empty string", "", ""},
		{"no slashes", "foo", "foo"},
		{"double slashes", "//double//", "double"},
		{"empty names inside", "/a//b///c/", "a/b/c"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, CleanRemotePath(tt.path))
		})
	}
}

// --- NewSessionRuntime ---

func TestNewSessionRuntime(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())

	require.NotNil(t, p)
	assert.NotNil(t, p.TokenSourceFn, "default TokenSourceFn should be set")
}

// --- SessionRuntime interactive session error paths ---

func TestSessionRuntime_ADriveWithoutAnAccountHasNoSignIn(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())

	_, err := p.InteractiveSession(&MountSessionConfig{})
	require.ErrorIs(t, err, errDriveAccountUnknown)
}

func TestSessionRuntime_NotLoggedIn(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())
	p.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		return nil, graph.ErrNotLoggedIn
	}

	cid, err := driveid.NewCanonicalID("personal:nobody-example-com")
	require.NoError(t, err)

	mount := &MountSessionConfig{
		TokenOwnerCanonical: cid,
		DriveID:             driveid.New("abc123"),
		AccountEmail:        testAccountEmail,
	}

	_, err = p.InteractiveSession(mount)
	require.ErrorIs(t, err, graph.ErrNotLoggedIn)
}

func TestSessionRuntime_ZeroDriveID(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())
	p.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		return &stubTokenSource{}, nil
	}

	cid, err := driveid.NewCanonicalID("personal:test-example-com")
	require.NoError(t, err)

	mount := &MountSessionConfig{
		Drive:               cid,
		TokenOwnerCanonical: cid,
		AccountEmail:        testAccountEmail,
		// DriveID intentionally zero.
	}

	_, err = p.InteractiveSession(mount)
	var unknown *UnknownDriveError
	require.ErrorAs(t, err, &unknown)
	assert.Equal(t, UnknownDriveError{Drive: cid, AccountEmail: testAccountEmail}, *unknown)
	require.EqualError(t, err, "no OneDrive drive ID is recorded for personal:test-example-com")

	// No command sets up a folder shared with a drive, so its error is no
	// UnknownDriveError, whose readers name one.
	mount.Drive = driveid.CanonicalID{}
	_, err = p.InteractiveSession(mount)
	require.ErrorIs(t, err, errSharedFolderDriveUnknown)
}

// --- Token caching ---

func TestSessionRuntime_TokenCaching(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())

	var callCount int
	ts := &stubTokenSource{}
	p.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		callCount++
		return ts, nil
	}

	cid, err := driveid.NewCanonicalID("personal:cache-example-com")
	require.NoError(t, err)

	mount := &MountSessionConfig{
		TokenOwnerCanonical: cid,
		DriveID:             driveid.New("d1"),
		AccountEmail:        testAccountEmail,
	}

	s1, err := p.InteractiveSession(mount)
	require.NoError(t, err)
	require.NotNil(t, s1)

	s2, err := p.InteractiveSession(mount)
	require.NoError(t, err)
	require.NotNil(t, s2)

	// TokenSourceFn should only be called once — second call reuses cache.
	assert.Equal(t, 1, callCount, "TokenSourceFn should be called exactly once for the same token path")
}

func TestSessionRuntime_InteractiveClientsReuseThrottleGatePerMountTarget(t *testing.T) {
	runtime := NewSessionRuntime("test/1.0", discardLogger())

	ownerCID := synctest.CanonicalID("personal:user-example-com")
	driveA := runtime.interactiveClientsForMount(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("drive-a"),
		AccountEmail:        testAccountEmail,
	})
	driveAAgain := runtime.interactiveClientsForMount(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("drive-a"),
		AccountEmail:        testAccountEmail,
	})
	driveB := runtime.interactiveClientsForMount(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("drive-b"),
		AccountEmail:        testAccountEmail,
	})
	rooted := runtime.interactiveClientsForMount(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("drive-a"),
		RemoteRootItemID:    "remote-root",
		AccountEmail:        testAccountEmail,
	})
	rootedAgain := runtime.interactiveClientsForMount(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("drive-a"),
		RemoteRootItemID:    "remote-root",
		AccountEmail:        testAccountEmail,
	})
	rootedWithFallbackEmail := runtime.interactiveClientsForMount(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("drive-a"),
		RemoteRootItemID:    "remote-root",
	})

	firstRetry, ok := driveA.Meta.Transport.(*retry.RetryTransport)
	require.True(t, ok)
	secondRetry, ok := driveAAgain.Meta.Transport.(*retry.RetryTransport)
	require.True(t, ok)
	thirdRetry, ok := driveB.Meta.Transport.(*retry.RetryTransport)
	require.True(t, ok)
	rootedRetry, ok := rooted.Meta.Transport.(*retry.RetryTransport)
	require.True(t, ok)
	rootedRetryAgain, ok := rootedAgain.Meta.Transport.(*retry.RetryTransport)
	require.True(t, ok)

	assert.Same(t, driveA.Meta, driveAAgain.Meta)
	assert.Same(t, driveA.Transfer, driveAAgain.Transfer)
	assert.Same(t, firstRetry.ThrottleGate, secondRetry.ThrottleGate)
	assert.NotSame(t, firstRetry.ThrottleGate, thirdRetry.ThrottleGate)
	assert.Same(t, rooted.Meta, rootedWithFallbackEmail.Meta)
	assert.Same(t, rootedRetry.ThrottleGate, rootedRetryAgain.ThrottleGate)
	assert.NotSame(t, firstRetry.ThrottleGate, rootedRetry.ThrottleGate)

	for name, clients := range map[string]graphtransport.ClientSet{"drive": driveA, "shared folder": rooted} {
		transfer, ok := clients.Transfer.Transport.(*retry.RetryTransport)
		require.True(t, ok)
		meta, ok := clients.Meta.Transport.(*retry.RetryTransport)
		require.True(t, ok)
		assert.Same(t, meta.ThrottleGate, transfer.ThrottleGate, "%s: a 429 on a transfer pauses its metadata requests too", name)
	}
	assert.NotSame(t, driveA.Transfer, driveB.Transfer, "one drive's throttle holds back no other drive's transfers")
}

// Validates: R-6.8.4, R-6.8.8
//
// OneDrive asks a throttled client to pause all its requests, so a 429 on
// a transfer holds the target's metadata requests back as well, and the other
// way round; another drive's requests of either kind go out.
func TestSessionRuntime_AThrottleHoldsTransfersAndMetadataOfItsTargetOnly(t *testing.T) {
	var refused, answered atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/throttled" {
			refused.Add(1)
			w.Header().Set("Retry-After", "600")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		answered.Add(1)
	}))
	t.Cleanup(srv.Close)
	send := func(client *http.Client, path string) error {
		ctx, cancel := context.WithTimeout(t.Context(), signInTestDeadline)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+path, http.NoBody)
		require.NoError(t, err)
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("send: %w", err)
		}
		return resp.Body.Close()
	}

	for _, tc := range []struct {
		name        string
		first, next func(graphtransport.ClientSet) *http.Client
	}{
		{name: "transfer throttled", first: transferOf, next: metaOf},
		{name: "metadata throttled", first: metaOf, next: transferOf},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refused.Store(0)
			answered.Store(0)
			runtime := NewSessionRuntime("test/1.0", discardLogger())
			target := runtime.interactiveClientsForKey("a@example.com|drive:a")
			other := runtime.interactiveClientsForKey("b@example.com|drive:b")

			require.NoError(t, send(tc.first(target), "/throttled"))
			require.Equal(t, int32(1), refused.Load())

			var throttled *retry.ThrottledError
			require.ErrorAs(t, send(tc.next(target), "/ok"), &throttled)
			assert.Zero(t, answered.Load(), "nothing is sent to the target before its deadline")

			require.NoError(t, send(metaOf(other), "/ok"))
			require.NoError(t, send(transferOf(other), "/ok"))
			assert.Equal(t, int32(2), answered.Load())
		})
	}
}

func transferOf(clients graphtransport.ClientSet) *http.Client { return clients.Transfer }

func metaOf(clients graphtransport.ClientSet) *http.Client { return clients.Meta }

// Validates: R-6.6.8
//
// Throttle gates stay per target, but the retry announcements are shared by
// every retrying client of the runtime, so one outage prints one "can't reach
// OneDrive" line however many targets and transfers are in flight.
func TestSessionRuntime_RetryingClientsShareOneRetryNotices(t *testing.T) {
	runtime := NewSessionRuntime("test/1.0", discardLogger())

	ownerCID := synctest.CanonicalID("personal:user-example-com")
	driveA := runtime.interactiveClientsForMount(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("drive-a"),
		AccountEmail:        testAccountEmail,
	})
	driveB := runtime.interactiveClientsForMount(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("drive-b"),
		AccountEmail:        testAccountEmail,
	})

	transports := make([]*retry.RetryTransport, 0, 5)
	bootstrap := runtime.BootstrapMeta(config.DriveTokenPath(ownerCID))
	for _, client := range []*http.Client{driveA.Meta, driveB.Meta, driveA.Transfer, driveB.Transfer, bootstrap} {
		rt, ok := client.Transport.(*retry.RetryTransport)
		require.True(t, ok)
		transports = append(transports, rt)
	}

	require.NotNil(t, transports[0].Notices)
	for _, rt := range transports[1:] {
		assert.Same(t, transports[0].Notices, rt.Notices)
	}
	assert.NotSame(t, transports[0].ThrottleGate, transports[1].ThrottleGate,
		"throttle coordination stays per target")
}

// --- FlushTokenCache ---

func TestSessionRuntime_FlushTokenCache(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())

	var callCount int
	p.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		callCount++
		return &stubTokenSource{}, nil
	}

	cid, err := driveid.NewCanonicalID("personal:flush-example-com")
	require.NoError(t, err)

	mount := &MountSessionConfig{
		TokenOwnerCanonical: cid,
		DriveID:             driveid.New("d-flush"),
		AccountEmail:        testAccountEmail,
	}

	// First call creates the cached entry.
	_, err = p.InteractiveSession(mount)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount)

	// Second call reuses cache — no new TokenSourceFn invocation.
	_, err = p.InteractiveSession(mount)
	require.NoError(t, err)
	assert.Equal(t, 1, callCount)

	// Flush invalidates the cache.
	p.FlushTokenCache()

	// Third call must re-invoke TokenSourceFn.
	_, err = p.InteractiveSession(mount)
	require.NoError(t, err)
	assert.Equal(t, 2, callCount, "TokenSourceFn should be re-invoked after FlushTokenCache")
}

func TestSessionRuntime_SyncSession_UsesMountSessionConfig(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())

	var tokenPath string
	p.TokenSourceFn = func(path string, _ *slog.Logger) (graph.TokenSource, error) {
		tokenPath = path
		return &stubTokenSource{}, nil
	}

	ownerCID := synctest.CanonicalID("business:owner-example-com")

	session, err := p.SyncSession(&MountSessionConfig{
		TokenOwnerCanonical: ownerCID,
		DriveID:             driveid.New("remote-drive"),
		RemoteRootItemID:    "root-item",
		AccountEmail:        "owner@example.com",
	})
	require.NoError(t, err)
	require.NotNil(t, session)
	assert.Equal(t, config.DriveTokenPath(ownerCID), tokenPath)
}

// unsavedTokenSource is a token source whose refreshed sign-in could not be
// written; err is what its SaveError reports.
type unsavedTokenSource struct {
	stubTokenSource
	err error
}

func (s *unsavedTokenSource) SaveError() error { return s.err }

// Validates: R-6.8.26
//
// The runtime lists the save failures of the token sources it created, one
// per sign-in file, sorted by file; sources that save fine, or write no
// file, add nothing, and a flush forgets the sources it let go of.
func TestSessionRuntime_TokenSaveErrors(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())
	pathA, pathB := "/sign-ins/a.json", "/sign-ins/b.json"
	failures := map[string]error{
		pathB: fmt.Errorf("%w to %s: disk full", graph.ErrTokenNotSaved, pathB),
		pathA: fmt.Errorf("%w to %s: read-only", graph.ErrTokenNotSaved, pathA),
	}
	p.TokenSourceFn = func(path string, _ *slog.Logger) (graph.TokenSource, error) {
		if failure, failing := failures[path]; failing {
			return &unsavedTokenSource{err: failure}, nil
		}
		if path == "/sign-ins/saved.json" {
			return &unsavedTokenSource{}, nil
		}

		return &stubTokenSource{}, nil
	}

	assert.Empty(t, p.TokenSaveFailures(), "no source, no failure")

	for _, path := range []string{pathB, "/sign-ins/saved.json", "/sign-ins/plain.json", pathA} {
		_, err := p.BootstrapClient(path)
		require.NoError(t, err)
	}

	assert.Equal(t, []TokenSaveFailure{
		{TokenPath: pathA, Err: failures[pathA]},
		{TokenPath: pathB, Err: failures[pathB]},
	}, p.TokenSaveFailures())

	p.FlushTokenCache()
	assert.Empty(t, p.TokenSaveFailures())
}

// --- Thread safety ---

func TestSessionRuntime_ThreadSafety(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())
	p.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		return &stubTokenSource{}, nil
	}

	cid, err := driveid.NewCanonicalID("personal:race-example-com")
	require.NoError(t, err)

	mount := &MountSessionConfig{
		TokenOwnerCanonical: cid,
		DriveID:             driveid.New("d-race"),
		AccountEmail:        testAccountEmail,
	}

	var wg sync.WaitGroup
	errs := make([]error, 20)

	for i := range 20 {
		wg.Add(1)

		go func(idx int) {
			defer wg.Done()

			_, errs[idx] = p.InteractiveSession(mount)
		}(i)
	}

	wg.Wait()

	for i, e := range errs {
		assert.NoError(t, e, "goroutine %d should not error", i)
	}
}

// --- Session struct ---

func TestSession_Fields(t *testing.T) {
	var s Session
	assert.Nil(t, s.Meta)
	assert.Nil(t, s.Transfer)
	assert.True(t, s.DriveID.IsZero())
}

// --- TokenSourceFn error propagation ---

func TestSessionRuntime_TokenSourceError(t *testing.T) {
	p := NewSessionRuntime("test/1.0", discardLogger())
	p.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		return nil, errors.New("disk read failed")
	}

	cid, err := driveid.NewCanonicalID("personal:err-example-com")
	require.NoError(t, err)

	mount := &MountSessionConfig{
		TokenOwnerCanonical: cid,
		DriveID:             driveid.New("d-err"),
		AccountEmail:        testAccountEmail,
	}

	_, err = p.InteractiveSession(mount)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "disk read failed")
}

// --- BootstrapClient ---

// Validates: R-6.8.27
//
// Account-level calls (identity probes, discovery, search) and drive sessions
// for one sign-in file share the runtime's one token source, however many
// callers ask and from however many goroutines, so a refresh by one is the
// token every other one uses.
func TestSessionRuntime_BootstrapClientReusesOneTokenSourcePerPath(t *testing.T) {
	runtime := NewSessionRuntime("test/1.0", discardLogger())

	var sourcesBuilt atomic.Int32
	runtime.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		sourcesBuilt.Add(1)
		return &stubTokenSource{}, nil
	}

	cid := synctest.CanonicalID("personal:bootstrap-example-com")
	tokenPath := config.DriveTokenPath(cid)

	const concurrentCallers = 8
	clients := make([]*graph.Client, concurrentCallers)
	errs := make([]error, concurrentCallers)

	var wg sync.WaitGroup
	for i := range concurrentCallers {
		wg.Go(func() {
			clients[i], errs[i] = runtime.BootstrapClient(tokenPath)
		})
	}
	wg.Wait()

	for i := range concurrentCallers {
		require.NoError(t, errs[i], "caller %d", i)
		assert.NotNil(t, clients[i], "caller %d", i)
	}

	_, err := runtime.InteractiveSession(&MountSessionConfig{
		TokenOwnerCanonical: cid,
		DriveID:             driveid.New("d-bootstrap"),
		AccountEmail:        testAccountEmail,
	})
	require.NoError(t, err)

	assert.Equal(t, int32(1), sourcesBuilt.Load(), "one sign-in file must have one token source in the runtime")
}

// Validates: R-6.8.27
func TestSessionRuntime_BootstrapClientKeepsNotLoggedIn(t *testing.T) {
	runtime := NewSessionRuntime("test/1.0", discardLogger())

	var sourcesTried int
	runtime.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		sourcesTried++
		return nil, graph.ErrNotLoggedIn
	}

	tokenPath := config.DriveTokenPath(synctest.CanonicalID("personal:signed-out-example-com"))

	client, err := runtime.BootstrapClient(tokenPath)
	require.ErrorIs(t, err, graph.ErrNotLoggedIn, "callers classify a missing sign-in from the error")
	assert.Nil(t, client)

	_, err = runtime.BootstrapClient(tokenPath)
	require.ErrorIs(t, err, graph.ErrNotLoggedIn)
	assert.Equal(t, 2, sourcesTried, "a failed load is not cached: a later login in the same process is picked up")
}

// Validates: R-6.8.27
func TestSessionRuntime_BootstrapClientUsesTheRuntimeBaseURL(t *testing.T) {
	var meCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/me", r.URL.Path)
		assert.Equal(t, "Bearer test-token", r.Header.Get("Authorization"))
		meCalls.Add(1)
		writeTestResponsef(t, w, `{"id":"user-1","displayName":"Bootstrap User","mail":"bootstrap@example.com"}`)
	}))
	t.Cleanup(srv.Close)

	runtime := NewSessionRuntime("test/1.0", discardLogger())
	runtime.GraphBaseURL = srv.URL
	runtime.TokenSourceFn = func(_ string, _ *slog.Logger) (graph.TokenSource, error) {
		return &stubTokenSource{}, nil
	}

	client, err := runtime.BootstrapClient(config.DriveTokenPath(synctest.CanonicalID("personal:bootstrap-example-com")))
	require.NoError(t, err)

	user, err := client.Me(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "user-1", user.ID)
	assert.Equal(t, int32(1), meCalls.Load())
}

// Validates: R-6.8.27
//
// The default token source gets the runtime's auth client: a nil one would
// make every token load fail.
func TestSessionRuntime_DefaultTokenSourceHasTheAuthClient(t *testing.T) {
	runtime := NewSessionRuntime("test/1.0", discardLogger())
	require.NotNil(t, runtime.authHTTP)
	assert.Positive(t, runtime.authHTTP.Timeout, "sign-in requests must have a deadline")

	tokenPath := filepath.Join(t.TempDir(), "tokens", "valid.json")
	require.NoError(t, tokenfile.Save(tokenPath, &oauth2.Token{
		AccessToken:  "saved-access-token",
		TokenType:    "Bearer",
		RefreshToken: "saved-refresh-token",
		Expiry:       time.Now().Add(time.Hour),
	}))

	ts, err := runtime.TokenSourceFn(tokenPath, discardLogger())
	require.NoError(t, err)

	token, err := ts.Token(t.Context())
	require.NoError(t, err)
	assert.Equal(t, "saved-access-token", token)
}

// --- ResolveItem ---

// newTestSession creates a Session backed by an httptest.Server.
// The handler receives the request path for assertion.
func newTestSession(t *testing.T, handler http.Handler) *Session {
	t.Helper()

	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	client, err := graph.NewClient(srv.URL, srv.Client(), &stubTokenSource{}, slog.Default(), "test/1.0")
	require.NoError(t, err)

	return &Session{
		Meta:    client,
		DriveID: driveid.New("abcdef0123456789"),
		logger:  slog.New(slog.DiscardHandler),
		sleep:   retry.TimeSleep,
	}
}

func newTestDriveRootMountSession(t *testing.T, handler http.Handler) *MountSession {
	t.Helper()

	return NewMountSession(newTestSession(t, handler), "")
}

func TestMountSession_ResolveItem_Root(t *testing.T) {
	t.Parallel()

	for _, path := range []string{"", "/"} {
		var gotPath string
		s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotPath = r.URL.Path
			writeTestResponsef(t, w, `{"id":"root-id","name":"root"}`)
		}))

		item, err := s.ResolveItem(t.Context(), path)
		require.NoError(t, err, "path %q", path)
		assert.Equal(t, "root-id", item.ID, "path %q", path)
		assert.Equal(t, "/drives/abcdef0123456789/items/root", gotPath, "path %q", path)
	}
}

func TestMountSession_ResolveItem_Path(t *testing.T) {
	t.Parallel()

	var gotPath string

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		writeTestResponsef(t, w, `{"id":"doc-id","name":"file.txt","parentReference":{"id":"docs-id","path":"/drive/root:/Documents"}}`)
	}))

	item, err := s.ResolveItem(t.Context(), "Documents/file.txt")
	require.NoError(t, err)
	assert.Equal(t, "doc-id", item.ID)
	assert.Equal(t, "/drives/abcdef0123456789/root:/Documents/file.txt:", gotPath)
}

func TestMountSession_WaitPathVisible_TransientNotFoundThenSuccess(t *testing.T) {
	t.Parallel()

	var attempts int

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts < 3 {
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"not ready"}}`)
			return
		}

		writeTestResponsef(t, w, `{"id":"doc-id","name":"file.txt","parentReference":{"id":"docs-id","path":"/drive/root:/Documents"}}`)
	}))
	s.visibility = retry.Policy{MaxAttempts: 3}

	item, err := s.WaitPathVisible(t.Context(), "Documents/file.txt")
	require.NoError(t, err)
	assert.Equal(t, "doc-id", item.ID)
	assert.GreaterOrEqual(t, attempts, 3)
}

func TestMountSession_WaitPathVisible_FallsBackToParentListingWhenExactPathLags(t *testing.T) {
	t.Parallel()

	s, gotPaths := newSimpleLaggedPathSession(t)

	item, err := s.WaitPathVisible(t.Context(), "Documents/file.txt")
	require.NoError(t, err)
	assert.Equal(t, "retry-id", item.ID)
	assert.Equal(t, []string{testDeleteTargetPath, testDeleteParentPath}, *gotPaths)
}

func TestMountSession_WaitPathVisible_RecoversWhenParentPathListingLags(t *testing.T) {
	t.Parallel()

	s, gotPaths := newRecursiveLaggedPathSession(t)

	item, err := s.WaitPathVisible(t.Context(), "Projects/Docs/file.txt")
	require.NoError(t, err)
	assert.Equal(t, "file-id", item.ID)
	assert.Equal(t, []string{
		testNestedTargetPath,
		testNestedParentPath,
		testNestedExactParent,
		testNestedAncestorPath,
		testNestedParentByID,
	}, *gotPaths)
}

func TestMountSession_WaitPathVisible_FailsImmediatelyOnNonNotFound(t *testing.T) {
	t.Parallel()

	var attempts int

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusForbidden)
		writeTestResponsef(t, w, `{"error":{"code":"accessDenied","message":"denied"}}`)
	}))
	s.visibility = retry.Policy{MaxAttempts: 3}

	_, err := s.WaitPathVisible(t.Context(), "Documents/file.txt")
	require.Error(t, err)
	assert.Equal(t, 1, attempts)
	assert.ErrorContains(t, err, "denied")
}

func TestMountSession_WaitPathVisible_ExhaustsNotFoundBudget(t *testing.T) {
	t.Parallel()

	var attempts int

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusNotFound)
		writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"still settling"}}`)
	}))
	s.visibility = retry.Policy{MaxAttempts: 3}

	_, err := s.WaitPathVisible(t.Context(), "Documents/file.txt")
	require.Error(t, err)
	require.ErrorIs(t, err, ErrPathNotVisible)
	assert.GreaterOrEqual(t, attempts, 3)
}

func TestMountSession_WaitPathVisible_ExhaustsNotFoundBudgetReturnsTypedError(t *testing.T) {
	t.Parallel()

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"still settling"}}`)
	}))
	s.visibility = retry.Policy{MaxAttempts: 2}

	_, err := s.WaitPathVisible(t.Context(), "Documents/file.txt")
	require.Error(t, err)

	var visibilityErr *PathNotVisibleError
	require.ErrorAs(t, err, &visibilityErr)
	assert.Equal(t, "Documents/file.txt", visibilityErr.Path)
}

// Validates: R-6.7.14
func TestMountSession_ResolveDeleteTarget_FallsBackToParentListingAfterPathNotFound(t *testing.T) {
	t.Parallel()

	s, gotPaths := newSimpleLaggedPathSession(t)

	item, err := s.ResolveDeleteTarget(t.Context(), "Documents/file.txt")
	require.NoError(t, err)
	assert.Equal(t, "retry-id", item.ID)
	assert.Equal(t, []string{testDeleteTargetPath, testDeleteParentPath}, *gotPaths)
}

// A parent listing that fails after the read by path found nothing is the
// error, and it names the path once and its folder once.
//
// Validates: R-6.7.14
func TestMountSession_ResolveDeleteTarget_AFailedParentListingNamesThePathOnce(t *testing.T) {
	t.Parallel()

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/children") {
			w.WriteHeader(http.StatusForbidden)
			writeTestResponsef(t, w, `{"error":{"code":"accessDenied","message":"denied"}}`)
			return
		}
		w.WriteHeader(http.StatusNotFound)
		writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"not found"}}`)
	}))

	_, err := s.ResolveDeleteTarget(t.Context(), "Documents/file.txt")
	require.ErrorIs(t, err, graph.ErrForbidden)
	require.EqualError(t, err, `resolve "Documents/file.txt" from the listing of its parent: `+
		`list children for "Documents": graph: HTTP 403 accessDenied: denied`)
}

func TestMountSession_ResolveDeleteTarget_RecoversWhenParentPathListingLags(t *testing.T) {
	t.Parallel()

	s, gotPaths := newRecursiveLaggedPathSession(t)

	item, err := s.ResolveDeleteTarget(t.Context(), "Projects/Docs/file.txt")
	require.NoError(t, err)
	assert.Equal(t, "file-id", item.ID)
	assert.Equal(t, []string{
		testNestedTargetPath,
		testNestedParentPath,
		testNestedExactParent,
		testNestedAncestorPath,
		testNestedParentByID,
	}, *gotPaths)
}

func TestMountSession_ListChildren_MountRootUsesMountRootItem(t *testing.T) {
	t.Parallel()

	const mountedRemoteRootItemID = "mount-root-item"

	var gotPath string

	s := newTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		writeTestResponsef(t, w, `{"value":[{"id":"child1","name":"docs","folder":{"childCount":0}}]}`)
	}))
	mountSession := NewMountSession(s, mountedRemoteRootItemID)

	items, err := mountSession.ListChildren(t.Context(), "")
	require.NoError(t, err)
	require.Len(t, items, 1)
	assert.Equal(t, "child1", items[0].ID)
	assert.Equal(t, "/drives/abcdef0123456789/items/"+mountedRemoteRootItemID+"/children", gotPath)
}

// --- ListChildren ---

func TestMountSession_ListChildren(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		path         string
		responseID   string
		responseName string
		wantPath     string
	}{
		{
			name:         "Root",
			path:         "",
			responseID:   "child1",
			responseName: "docs",
			wantPath:     "/drives/abcdef0123456789/items/root/children",
		},
		{
			name:         "Path",
			path:         "Documents",
			responseID:   "child2",
			responseName: "report.docx",
			wantPath:     "/drives/abcdef0123456789/root:/Documents:/children",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var gotPath string

			s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPath = r.URL.Path
				writeTestResponsef(t, w, `{"value":[{"id":%q,"name":%q,"parentReference":{"path":"/drive/root:/%s"}}]}`,
					tt.responseID, tt.responseName, tt.path)
			}))

			items, err := s.ListChildren(t.Context(), tt.path)
			require.NoError(t, err)
			assert.Len(t, items, 1)
			assert.Equal(t, tt.responseID, items[0].ID)
			assert.Contains(t, gotPath, tt.wantPath)
		})
	}
}

// --- Delegation methods ---

func TestSession_DeleteItem(t *testing.T) {
	t.Parallel()

	var gotMethod, gotPath string

	s := newTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))

	err := s.DeleteItem(t.Context(), "item-to-delete")
	require.NoError(t, err)
	assert.Equal(t, http.MethodDelete, gotMethod)
	assert.Equal(t, testDeleteItemPath, gotPath)
}

// Validates: R-6.7.14
func TestMountSession_DeleteResolvedPath_RetriesAfterTransientDeleteNotFound(t *testing.T) {
	t.Parallel()

	var deleteCalls int
	var gotDeleteIDs []string

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == testDeleteItemPath:
			deleteCalls++
			gotDeleteIDs = append(gotDeleteIDs, "item-to-delete")
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"not ready"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteTargetPath:
			writeTestResponsef(t, w, `{"id":"retry-id","name":"file.txt","parentReference":{"id":"docs-id","path":"/drive/root:/Documents"}}`)
		case r.Method == http.MethodDelete && r.URL.Path == testDeleteRetryItemPath:
			deleteCalls++
			gotDeleteIDs = append(gotDeleteIDs, "retry-id")
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))
	s.visibility = retry.Policy{MaxAttempts: 2}

	err := s.DeleteResolvedPath(t.Context(), "Documents/file.txt", "item-to-delete")
	require.NoError(t, err)
	assert.Equal(t, []string{"item-to-delete", "retry-id"}, gotDeleteIDs)
	assert.Equal(t, 2, deleteCalls)
}

// Validates: R-6.7.14
func TestMountSession_DeleteResolvedPath_ExactPathFalseNegativeStillRetriesViaParentListing(t *testing.T) {
	t.Parallel()

	var deleteCalls int
	var gotMethods []string

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethods = append(gotMethods, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == testDeleteItemPath:
			deleteCalls++
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"not ready"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteTargetPath:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"transient false negative"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteParentPath:
			writeTestResponsef(t, w, testDeleteParentListing)
		case r.Method == http.MethodDelete && r.URL.Path == testDeleteRetryItemPath:
			deleteCalls++
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))
	s.visibility = retry.Policy{MaxAttempts: 2}

	err := s.DeleteResolvedPath(t.Context(), "Documents/file.txt", "item-to-delete")
	require.NoError(t, err)
	assert.Equal(t, 2, deleteCalls)
	assert.Equal(t, []string{
		"DELETE " + testDeleteItemPath,
		"GET " + testDeleteTargetPath,
		"GET " + testDeleteParentPath,
		"DELETE " + testDeleteRetryItemPath,
	}, gotMethods)
}

// Validates: R-6.7.14
func TestMountSession_DeleteResolvedPath_TreatsMissingPathAsSuccess(t *testing.T) {
	t.Parallel()

	var deleteCalls int
	var gotMethods []string

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethods = append(gotMethods, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == testDeleteItemPath:
			deleteCalls++
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"gone"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteTargetPath:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"gone"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteParentPath:
			writeTestResponsef(t, w, `{"value":[]}`)
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))
	s.visibility = retry.Policy{MaxAttempts: 2}

	err := s.DeleteResolvedPath(t.Context(), "Documents/file.txt", "item-to-delete")
	require.NoError(t, err)
	assert.Equal(t, 1, deleteCalls)
	assert.Equal(t, []string{
		"DELETE " + testDeleteItemPath,
		"GET " + testDeleteTargetPath,
		"GET " + testDeleteParentPath,
	}, gotMethods)
}

// Validates: R-6.7.14
func TestMountSession_DeleteResolvedPath_StaleParentListingAfterExactPathMissingTreatsExhaustionAsSuccess(t *testing.T) {
	t.Parallel()

	var deleteCalls int
	var gotMethods []string

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethods = append(gotMethods, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodDelete && r.URL.Path == testDeleteItemPath:
			deleteCalls++
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"gone"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteTargetPath:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"false negative"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteParentPath:
			writeTestResponsef(t, w, testDeleteParentListing)
		case r.Method == http.MethodDelete && r.URL.Path == testDeleteRetryItemPath:
			deleteCalls++
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"already gone"}}`)
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))
	s.visibility = retry.Policy{MaxAttempts: 2}

	err := s.DeleteResolvedPath(t.Context(), "Documents/file.txt", "item-to-delete")
	require.NoError(t, err)
	assert.Equal(t, 2, deleteCalls)
	assert.Equal(t, []string{
		"DELETE " + testDeleteItemPath,
		"GET " + testDeleteTargetPath,
		"GET " + testDeleteParentPath,
		"DELETE " + testDeleteRetryItemPath,
	}, gotMethods)
}

// A delete OneDrive refuses is not done, also where only the parent's listing
// showed the item, and it is not sent again.
//
// Validates: R-6.7.14
func TestMountSession_DeleteResolvedPath_ARefusedDeleteOfAListedItemIsAnError(t *testing.T) {
	t.Parallel()

	refused := 0
	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == testDeleteParentPath:
			writeTestResponsef(t, w, testDeleteParentListing)
		case r.Method == http.MethodDelete && r.URL.Path == testDeleteRetryItemPath:
			refused++
			w.WriteHeader(http.StatusForbidden)
			writeTestResponsef(t, w, `{"error":{"code":"accessDenied","message":"no"}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"not shown"}}`)
		}
	}))
	s.visibility = retry.Policy{MaxAttempts: 4}

	err := s.DeleteResolvedPath(t.Context(), "Documents/file.txt", "item-to-delete")
	require.ErrorIs(t, err, graph.ErrForbidden)
	assert.Equal(t, 1, refused)
}

// Validates: R-6.7.14
func TestMountSession_PermanentDeleteResolvedPath_UsesPermanentDeleteRoute(t *testing.T) {
	t.Parallel()

	var gotMethods []string

	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethods = append(gotMethods, r.Method+" "+r.URL.Path)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == testDeleteItemPath+"/permanentDelete":
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"not ready"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteTargetPath:
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound","message":"transient false negative"}}`)
		case r.Method == http.MethodGet && r.URL.Path == testDeleteParentPath:
			writeTestResponsef(t, w, testDeleteParentListing)
		case r.Method == http.MethodPost && r.URL.Path == testDeleteRetryItemPath+"/permanentDelete":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.Error(w, "unexpected request", http.StatusInternalServerError)
		}
	}))
	s.visibility = retry.Policy{MaxAttempts: 2}

	err := s.PermanentDeleteResolvedPath(t.Context(), "Documents/file.txt", "item-to-delete")
	require.NoError(t, err)
	assert.Equal(t, []string{
		"POST " + testDeleteItemPath + "/permanentDelete",
		"GET " + testDeleteTargetPath,
		"GET " + testDeleteParentPath,
		"POST " + testDeleteRetryItemPath + "/permanentDelete",
	}, gotMethods)
}

func TestSession_PermanentDeleteItem(t *testing.T) {
	t.Parallel()

	var gotMethod, gotPath string

	s := newTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))

	err := s.PermanentDeleteItem(t.Context(), "item-to-perm-delete")
	require.NoError(t, err)
	// Graph API permanentDelete uses POST, not DELETE.
	assert.Equal(t, http.MethodPost, gotMethod)
	assert.Contains(t, gotPath, "item-to-perm-delete")
}

func TestSession_CreateFolder(t *testing.T) {
	t.Parallel()

	var gotMethod, gotPath string

	s := newTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusCreated)
		writeTestResponsef(t, w, `{"id":"new-folder-id","name":"NewFolder"}`)
	}))

	item, err := s.CreateFolder(t.Context(), "parent-id", "NewFolder")
	require.NoError(t, err)
	assert.Equal(t, http.MethodPost, gotMethod)
	assert.Contains(t, gotPath, "parent-id")
	assert.Equal(t, "new-folder-id", item.ID)
	assert.Equal(t, "NewFolder", item.Name)
}

// --- SplitParentAndName ---

func TestSplitParentAndName(t *testing.T) {
	tests := []struct {
		name       string
		path       string
		wantParent string
		wantName   string
	}{
		{"nested path", "foo/bar/baz", "foo/bar", "baz"},
		{"single segment", "baz", "", "baz"},
		{"empty string", "", "", ""},
		{"trailing slash top-level", "/top/", "", "top"},
		{"empty names", "a//b///c", "a/b", "c"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parent, name := SplitParentAndName(tt.path)
			assert.Equal(t, tt.wantParent, parent)
			assert.Equal(t, tt.wantName, name)
		})
	}
}

// --- EnsureFolder ---

func TestEnsureFolder_Created(t *testing.T) {
	t.Parallel()

	s := newTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		writeTestResponsef(t, w, `{"id":"new-id","name":"docs","folder":{}}`)
	}))

	item, err := s.EnsureFolder(t.Context(), "parent-id", "docs")
	require.NoError(t, err)
	assert.Equal(t, "new-id", item.ID)
	assert.Equal(t, "docs", item.Name)
}

// ensureFolderParent is the folder the EnsureFolder tests create in.
const testAccountEmail = "user@example.com"

const ensureFolderParent = "parent-id"

// nameLongerThanAPathRoute is the length of a name OneDrive takes (up to 400
// characters) that is longer than the 240 escaped characters a path-addressed
// read takes.
const nameLongerThanAPathRoute = 300

// folderConflictChild is one item the folder of a folderConflict holds.
type folderConflictChild struct {
	id, name string
	isFolder bool
}

// answer is the child as Graph answers it, in ensureFolderParent.
func (c folderConflictChild) answer() map[string]any {
	item := map[string]any{"id": c.id, "name": c.name, "parentReference": map[string]any{"id": ensureFolderParent}}
	if c.isFolder {
		item["folder"] = map[string]any{}
	} else {
		item["file"] = map[string]any{}
	}

	return item
}

// folderConflict is a Graph fake of the folder ensureFolderParent, where every
// folder create answers 409. A read of one name answers the child that holds
// it, letter case aside, or 404; always 404 when readMisses, and always
// readStatus with the error code readCode when readStatus is set. A listing
// answers every child. It counts both.
type folderConflict struct {
	children   []folderConflictChild
	readMisses bool
	readStatus int
	readCode   string
	reads      atomic.Int32
	listings   atomic.Int32
}

func (f *folderConflict) session(t *testing.T) *Session {
	t.Helper()

	return newTestSession(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost:
			w.WriteHeader(http.StatusConflict)
			writeTestResponsef(t, w, `{"error":{"code":"nameAlreadyExists"}}`)
		case strings.HasSuffix(r.URL.Path, "/children"):
			f.listings.Add(1)
			values := make([]map[string]any, 0, len(f.children))
			for _, child := range f.children {
				values = append(values, child.answer())
			}
			writeFolderConflictJSON(t, w, map[string]any{"value": values})
		default:
			f.reads.Add(1)
			f.serveRead(t, w, r)
		}
	}))
}

// serveRead answers a read of one name, items/{parent}:/{name}:.
func (f *folderConflict) serveRead(t *testing.T, w http.ResponseWriter, r *http.Request) {
	t.Helper()

	_, route, _ := strings.Cut(r.URL.Path, ":/")
	name := strings.TrimSuffix(route, ":")
	if f.readStatus != 0 {
		w.WriteHeader(f.readStatus)
		writeTestResponsef(t, w, `{"error":{"code":%q}}`, f.readCode)
		return
	}
	for _, child := range f.children {
		if !f.readMisses && strings.EqualFold(child.name, name) {
			writeFolderConflictJSON(t, w, child.answer())
			return
		}
	}
	w.WriteHeader(http.StatusNotFound)
	writeTestResponsef(t, w, `{"error":{"code":"itemNotFound"}}`)
}

func writeFolderConflictJSON(t *testing.T, w http.ResponseWriter, v any) {
	t.Helper()

	data, err := json.Marshal(v)
	require.NoError(t, err)
	_, err = w.Write(data)
	require.NoError(t, err)
}

// A folder that exists is found by one read of its name: its parent is never
// listed, so a second upload of a tree costs no listing per folder.
//
// Validates: R-1.3.1
func TestEnsureFolder_Conflict(t *testing.T) {
	t.Parallel()

	fake := &folderConflict{children: []folderConflictChild{{id: "existing-id", name: "docs", isFolder: true}}}

	item, err := fake.session(t).EnsureFolder(t.Context(), ensureFolderParent, "docs")
	require.NoError(t, err)
	assert.Equal(t, "existing-id", item.ID)
	assert.Equal(t, int32(1), fake.reads.Load())
	assert.Zero(t, fake.listings.Load(), "a folder that exists costs no listing of its parent")
}

// A folder OneDrive already holds under a name that differs only in letter
// case is the folder the 409 meant, found and used: OneDrive treats the two
// names as one, and the read answers its stored spelling.
//
// Validates: R-1.3.1, R-1.5.3
func TestEnsureFolder_ConflictFindsTheFolderInAnotherCase(t *testing.T) {
	t.Parallel()

	fake := &folderConflict{children: []folderConflictChild{{id: "existing-id", name: "Docs", isFolder: true}}}

	item, err := fake.session(t).EnsureFolder(t.Context(), ensureFolderParent, "docs")
	require.NoError(t, err)
	assert.Equal(t, "existing-id", item.ID)
	assert.Equal(t, "Docs", item.Name)
	assert.Zero(t, fake.listings.Load())
}

// The folder is listed, once, only when the read cannot settle the name: a
// name the path route cannot carry or is known not to resolve (a colon, the
// name $value, a name that starts with v1.0: no read is sent for them), a
// read answered 400, or a read that finds nothing equal although the create said the name
// exists.
//
// Validates: R-1.3.1
func TestEnsureFolder_ConflictListsOnceWhenTheReadCannotFindTheName(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		label, name string
		readMisses  bool
		readStatus  int
		readCode    string
		wantReads   int32
	}{
		{label: "a name longer than a path route carries", name: strings.Repeat("a", nameLongerThanAPathRoute)},
		{label: "a name holding a colon", name: "a:b"},
		{label: "a read that finds nothing equal", name: "docs", readMisses: true, wantReads: 1},
		{
			label: "a read answered 400", name: "docs",
			readStatus: http.StatusBadRequest, readCode: "invalidRequest", wantReads: 1,
		},
		{label: "the name $value, which the path route answers 400", name: "$value"},
		{label: "a name the path route answers 404", name: "v1.0.zip"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()

			fake := &folderConflict{
				children:   []folderConflictChild{{id: "existing-id", name: tc.name, isFolder: true}},
				readMisses: tc.readMisses,
				readStatus: tc.readStatus,
				readCode:   tc.readCode,
			}

			item, err := fake.session(t).EnsureFolder(t.Context(), ensureFolderParent, tc.name)
			require.NoError(t, err)
			assert.Equal(t, "existing-id", item.ID)
			assert.Equal(t, tc.wantReads, fake.reads.Load())
			assert.Equal(t, int32(1), fake.listings.Load())
		})
	}
}

// A read that fails, other than by finding nothing or by a 400, is the error:
// a listing would not answer what the read could not.
//
// Validates: R-1.3.1
func TestEnsureFolder_AReadThatFailsIsTheError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		status int
		code   string
		want   error
	}{
		{status: http.StatusForbidden, code: "accessDenied", want: graph.ErrForbidden},
		{status: http.StatusInternalServerError, code: "generalException", want: graph.ErrServerError},
	} {
		t.Run(tc.code, func(t *testing.T) {
			t.Parallel()

			fake := &folderConflict{
				children:   []folderConflictChild{{id: "existing-id", name: "docs", isFolder: true}},
				readStatus: tc.status,
				readCode:   tc.code,
			}

			_, err := fake.session(t).EnsureFolder(t.Context(), ensureFolderParent, "docs")
			require.ErrorIs(t, err, tc.want)
			assert.Zero(t, fake.listings.Load())
		})
	}
}

// A 409 for a name neither the read nor the listing finds is an error, the
// same after a read answered 400 as after one that found nothing.
//
// Validates: R-1.3.1
func TestEnsureFolder_ConflictNotFound(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		label      string
		readStatus int
		readCode   string
	}{
		{label: "a read that finds nothing"},
		{label: "a read answered 400", readStatus: http.StatusBadRequest, readCode: "invalidRequest"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()

			fake := &folderConflict{
				children:   []folderConflictChild{{id: "other-id", name: "other", isFolder: true}},
				readStatus: tc.readStatus,
				readCode:   tc.readCode,
			}

			_, err := fake.session(t).EnsureFolder(t.Context(), ensureFolderParent, "docs")
			require.EqualError(t, err, `folder "docs" reported as existing but not found in parent`)
			assert.Equal(t, int32(1), fake.reads.Load())
			assert.Equal(t, int32(1), fake.listings.Load())
		})
	}
}

// A read or a listing that holds the name without an item ID is an error
// that says so: nothing can be made in an item no request can name, and "not
// found" would hide what OneDrive answered.
//
// Validates: R-1.3.1
func TestEnsureFolder_AFolderWithoutAnIDIsAnError(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		label        string
		readMisses   bool
		want         string
		wantListings int32
	}{
		{label: "read", want: `resolving existing folder "docs": OneDrive answered "docs" in the folder without an item ID`},
		{
			label: "listed", readMisses: true, wantListings: 1,
			want: `resolving existing folder "docs": OneDrive answered "docs" in the folder without an item ID`,
		},
	} {
		t.Run(tc.label, func(t *testing.T) {
			t.Parallel()

			fake := &folderConflict{
				children:   []folderConflictChild{{name: "docs", isFolder: true}},
				readMisses: tc.readMisses,
			}

			_, err := fake.session(t).EnsureFolder(t.Context(), ensureFolderParent, "docs")
			require.EqualError(t, err, tc.want)
			assert.Equal(t, tc.wantListings, fake.listings.Load())
		})
	}
}

// A file that holds the folder's name is said to be a file: the folder cannot
// be made, and nothing is uploaded into the file.
//
// Validates: R-1.3.1
func TestEnsureFolder_AFileHoldingTheNameIsSaidSo(t *testing.T) {
	t.Parallel()

	fake := &folderConflict{children: []folderConflictChild{{id: "file-id", name: "docs"}}}

	_, err := fake.session(t).EnsureFolder(t.Context(), ensureFolderParent, "docs")
	require.EqualError(t, err, `"docs" is a file on OneDrive`)
	assert.Zero(t, fake.listings.Load())
}

// quirkNode is an item of quirkDrive: its ID, its name, its children when it
// is a folder.
type quirkNode struct {
	id, name string
	children []*quirkNode
	isFolder bool
}

// quirkDrive is a Graph fake of a drive whose path route answers as the live
// service was measured to (2026-11-15, Personal): a path or a name below a
// parent that holds a name starting with v1.0 answers 404, one that holds the
// name $value answers 400, and so does one that holds the name weird.txt
// here, a 400 whose name no rule knows in advance. Reads by ID and listings
// answer the tree. It counts every request.
type quirkDrive struct {
	root     *quirkNode
	requests atomic.Int32
}

const quirkDrivePrefix = "/drives/abcdef0123456789"

func newQuirkDrive() *quirkDrive {
	return &quirkDrive{root: &quirkNode{id: "root-id", isFolder: true, children: []*quirkNode{
		{id: "value-id", name: "$value", isFolder: true, children: []*quirkNode{{id: "a-id", name: "a.txt"}}},
		{id: "docs-id", name: "Docs", isFolder: true, children: []*quirkNode{
			{id: "zip-id", name: "v1.0.zip"},
			{id: "weird-id", name: "weird.txt"},
			{id: "v1-id", name: "v1.0", isFolder: true, children: []*quirkNode{{id: "readme-id", name: "readme.md"}}},
		}},
	}}}
}

// routeRefuses is the status the path route answers for names, or 0.
func routeRefuses(names ...string) int {
	for _, name := range names {
		switch {
		case strings.HasPrefix(name, "v1.0"):
			return http.StatusNotFound
		case name == "$value", name == "weird.txt":
			return http.StatusBadRequest
		}
	}

	return 0
}

// find is the node at the path of names below the root, its parent and the
// parent's path, or nil.
func (d *quirkDrive) find(names []string) (node, parent *quirkNode, parentPath string) {
	node = d.root
	for i, name := range names {
		parent, parentPath = node, strings.Join(names[:i], "/")
		node = parent.child(name)
		if node == nil {
			return nil, nil, ""
		}
	}

	return node, parent, parentPath
}

func (n *quirkNode) child(name string) *quirkNode {
	for _, c := range n.children {
		if strings.EqualFold(c.name, name) {
			return c
		}
	}

	return nil
}

func (d *quirkDrive) byID(id string, node *quirkNode, path string) (found *quirkNode, nodePath string) {
	if node.id == id || (id == "root" && node == d.root) {
		return node, path
	}
	for _, c := range node.children {
		childPath := c.name
		if path != "" {
			childPath = path + "/" + c.name
		}
		if found, nodePath = d.byID(id, c, childPath); found != nil {
			return found, nodePath
		}
	}

	return nil, ""
}

// answer is node as Graph answers it, in parent at parentPath.
func answer(node, parent *quirkNode, parentPath string) map[string]any {
	item := map[string]any{"id": node.id, "name": node.name}
	if node.isFolder {
		item["folder"] = map[string]any{}
	} else {
		item["file"] = map[string]any{}
	}
	if parent != nil {
		item["parentReference"] = map[string]any{"id": parent.id, "path": strings.TrimSuffix("/drive/root:/"+parentPath, "/")}
	}

	return item
}

func (d *quirkDrive) listing(node *quirkNode, path string) map[string]any {
	values := make([]map[string]any, 0, len(node.children))
	for _, c := range node.children {
		values = append(values, answer(c, node, path))
	}

	return map[string]any{"value": values}
}

func (d *quirkDrive) serve(t *testing.T) http.HandlerFunc {
	t.Helper()

	return func(w http.ResponseWriter, r *http.Request) {
		d.requests.Add(1)
		route := strings.TrimPrefix(r.URL.Path, quirkDrivePrefix)
		status, body := d.route(route)
		if status != http.StatusOK {
			w.WriteHeader(status)
			code := "itemNotFound"
			if status == http.StatusBadRequest {
				code = "invalidRequest"
			}
			writeTestResponsef(t, w, `{"error":{"code":%q}}`, code)
			return
		}
		writeFolderConflictJSON(t, w, body)
	}
}

// route answers one request: the read or listing of a path, the read of a
// name under an ID, the listing of an ID, or the read of an ID.
func (d *quirkDrive) route(route string) (int, any) {
	if rest, ok := strings.CutPrefix(route, "/root:/"); ok {
		path, isListing := strings.CutSuffix(rest, ":/children")
		path = strings.TrimSuffix(path, ":")
		names := strings.Split(path, "/")
		if status := routeRefuses(names...); status != 0 {
			return status, nil
		}
		node, parent, parentPath := d.find(names)
		switch {
		case node == nil:
			return http.StatusNotFound, nil
		case isListing:
			return http.StatusOK, d.listing(node, path)
		default:
			return http.StatusOK, answer(node, parent, parentPath)
		}
	}

	rest := strings.TrimPrefix(route, "/items/")
	if id, name, ok := strings.Cut(rest, ":/"); ok {
		name = strings.TrimSuffix(name, ":")
		if status := routeRefuses(name); status != 0 {
			return status, nil
		}
		parent, parentPath := d.byID(id, d.root, "")
		if parent == nil || parent.child(name) == nil {
			return http.StatusNotFound, nil
		}

		return http.StatusOK, answer(parent.child(name), parent, parentPath)
	}
	if id, ok := strings.CutSuffix(rest, "/children"); ok {
		node, path := d.byID(id, d.root, "")
		if node == nil {
			return http.StatusNotFound, nil
		}

		return http.StatusOK, d.listing(node, path)
	}
	node, _ := d.byID(rest, d.root, "")
	if node == nil {
		return http.StatusNotFound, nil
	}

	return http.StatusOK, answer(node, nil, "")
}

// A name the path route does not resolve (a name starting with v1.0 answers
// 404, $value answers 400) is found through its parent's listing at the leaf
// and in the middle of a path, as is a name whose path read answers 400 for
// no known reason, by every resolution a command makes: stat, get and mv
// (ResolveItem), rm (ResolveDeleteTarget), put and mkdir (WaitPathVisible),
// ls (ListChildren).
//
// Validates: R-6.7.38
func TestMountSession_ANameThePathRouteDoesNotResolveIsFoundThroughItsParent(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		path, wantID string
		children     []string
	}{
		{path: "$value", wantID: "value-id", children: []string{"a.txt"}},
		{path: "$value/a.txt", wantID: "a-id"},
		{path: "Docs/v1.0.zip", wantID: "zip-id"},
		{path: "Docs/v1.0", wantID: "v1-id", children: []string{"readme.md"}},
		{path: "Docs/v1.0/readme.md", wantID: "readme-id"},
		{path: "Docs/weird.txt", wantID: "weird-id"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			t.Parallel()

			drive := newQuirkDrive()
			session := newTestDriveRootMountSession(t, drive.serve(t))
			for label, resolve := range map[string]func(context.Context, string) (*graph.Item, error){
				"resolve":              session.ResolveItem,
				"delete target":        session.ResolveDeleteTarget,
				"visibility wait":      session.WaitPathVisible,
				"resolve with slashes": func(ctx context.Context, p string) (*graph.Item, error) { return session.ResolveItem(ctx, "/"+p+"/") },
			} {
				item, err := resolve(t.Context(), tc.path)
				require.NoError(t, err, label)
				assert.Equal(t, tc.wantID, item.ID, label)
			}

			if tc.children == nil {
				return
			}
			children, err := session.ListChildren(t.Context(), tc.path)
			require.NoError(t, err)
			names := make([]string, 0, len(children))
			for i := range children {
				names = append(names, children[i].Name)
			}
			assert.Equal(t, tc.children, names)
		})
	}
}

// A genuine miss still costs one request and says not found, and a missing
// name the route does not resolve is not found from its parent's listing.
//
// Validates: R-6.7.38
func TestMountSession_AGenuineMissCostsOneRequest(t *testing.T) {
	t.Parallel()

	drive := newQuirkDrive()
	session := newTestDriveRootMountSession(t, drive.serve(t))

	_, err := session.ResolveItem(t.Context(), "Docs/missing.txt")
	require.ErrorIs(t, err, graph.ErrNotFound)
	assert.Equal(t, int32(1), drive.requests.Load())

	_, err = session.ResolveItem(t.Context(), "Docs/v1.0x")
	require.ErrorIs(t, err, graph.ErrNotFound)
}
