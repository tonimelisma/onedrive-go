package sync

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
	stdsync "sync"
	"syscall"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ownScope is a failure of all that is in folder a: it closes a scope of its own, or the
// one the step is the trial of again.
type ownScope string

const (
	unwritableFolder ownScope = "a folder that cannot be written here"
	fullDisk         ownScope = "a full disk"
	readOnlyShare    ownScope = "a shared folder that became read-only"
	brokenFiles      ownScope = "files that OneDrive always answers with 500"
)

func ownScopes() []ownScope {
	return []ownScope{unwritableFolder, fullDisk, readOnlyShare, brokenFiles}
}

// failingFolderID is folder a, in which every transfer fails for a reason of its own.
const failingFolderID = "dir-a"

// outage is OneDrive answering nothing but refusal until it is over, and what is in folder
// a failing for a reason of its own after that.
type outage struct {
	own ownScope

	mu      stdsync.Mutex // guards what follows: a watch asks in the background
	refusal error         // nil when OneDrive is back
	asked   int
}

// refuses has OneDrive answer with refusal from now on, nil for no more.
func (o *outage) refuses(refusal error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.refusal = refusal
}

// answers counts a transfer that is asked for, and says how it is refused.
func (o *outage) answers() (refusal error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.asked++

	return o.refusal
}

func (o *outage) timesAsked() int {
	o.mu.Lock()
	defer o.mu.Unlock()

	return o.asked
}

func outages() map[string]error {
	return map[string]error{
		"503": &graph.GraphError{StatusCode: http.StatusServiceUnavailable, RetryAfter: time.Minute, Err: graph.ErrServerError},
		"429": throttledFor(time.Minute),
	}
}

func (o *outage) of(client *syncfixture.EngineMockClient) {
	download, create := client.DownloadFn, client.UploadCreatingFn
	client.DownloadFn = func(ctx context.Context, drive driveid.ID, item string, w io.Writer) (int64, error) {
		refusal := o.answers()
		switch {
		case refusal != nil:
			return 0, refusal
		case o.own == fullDisk:
			return 0, &os.PathError{Op: "write", Path: item, Err: syscall.ENOSPC}
		default:
			return download(ctx, drive, item, w)
		}
	}
	client.UploadCreatingFn = func(
		ctx context.Context, parent, name string, content io.ReaderAt, size int64, created graph.CreatedFunc,
	) (*graph.Item, error) {
		refusal := o.answers()
		switch {
		case refusal != nil:
			return nil, refusal
		case parent == failingFolderID && o.own == brokenFiles:
			return nil, &graph.GraphError{StatusCode: http.StatusInternalServerError, Err: graph.ErrServerError}
		case parent == failingFolderID:
			return nil, &graph.GraphError{StatusCode: http.StatusForbidden, Err: graph.ErrForbidden}
		default:
			return create(ctx, parent, name, content, size, created)
		}
	}
	client.ListItemPermissionsFn = func(_ context.Context, _ driveid.ID, item string) ([]graph.Permission, error) {
		if item == failingFolderID {
			return []graph.Permission{{Roles: []string{"read"}}}, nil
		}

		return []graph.Permission{{Roles: []string{"write"}}}, nil
	}
}

// share makes the synced folder a shared one when its folder a is to become read-only. Only
// before a watch runs.
func (o *outage) share(eng *testEngine) {
	if o.own == readOnlyShare {
		eng.permHandler.remoteRootItemID = scenarioRootID
	}
}

// arrange has two files wait in folder a, on the side that cannot bring them over, and two
// uploads elsewhere, which can.
func (o *outage) arrange(t *testing.T, remote *moveScenarioRemote, root string) {
	t.Helper()

	for i := range 2 {
		if o.own == readOnlyShare || o.own == brokenFiles {
			syncfixture.WriteLocalFile(t, root, fmt.Sprintf("a/f%d", i), "x")
		} else {
			remote.addFile(t, fmt.Sprintf("item-f%d", i), failingFolderID, fmt.Sprintf("f%d", i), "x")
		}
		syncfixture.WriteLocalFile(t, root, fmt.Sprintf("y/z%d", i), "x")
	}
	if o.own == unwritableFolder {
		makeReadOnlyForTest(t, filepath.Join(root, "a"))
	}
}

// arrived reports whether both uploads elsewhere are on OneDrive.
func arrived(remote *moveScenarioRemote) bool {
	tree := remote.tree()

	return tree["y/z0"] != "" && tree["y/z1"] != ""
}

// Validates: R-2.10.5
//
// OneDrive is out for a moment. What is tried after that fails for a reason that closes a
// scope of its own, in every sync again: that leaves the time of the try too, and the
// uploads elsewhere have their turn. Nothing is asked before the time OneDrive gave.
func TestRunOnce_ATrialThatClosesItsOwnScopeIsNotTheNextOneAgain(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes to a folder that cannot be written")
	}

	for _, own := range ownScopes() {
		for name, refusal := range outages() {
			t.Run(string(own)+" after "+name, func(t *testing.T) {
				t.Parallel()

				remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
				remote.addFolder(failingFolderID, scenarioRootID, "a")
				remote.addFolder("dir-y", scenarioRootID, "y")
				client, o := remote.client(t), &outage{own: own}
				o.of(client)
				eng, root := newTestEngine(t, client)
				o.share(eng)
				eng.hooks.serializeWorkers = true
				clock := syncfixture.NewManualClock(time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC))
				installManualClockForTestEngine(eng, clock)
				eng.hooks.wait = func(_ context.Context, d time.Duration) error {
					clock.Advance(d)

					return nil
				}
				sync := func() {
					_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
					require.NoError(t, err)
				}
				sync()
				o.arrange(t, remote, root)
				began := clock.Now()
				o.refuses(refusal)
				eng.hooks.wait = func(context.Context, time.Duration) error { return context.Canceled }
				sync()
				require.False(t, arrived(remote))
				o.refuses(nil)

				asked := o.timesAsked()
				clock.Advance(began.Add(time.Minute - time.Second).Sub(clock.Now()))
				sync()
				require.Equal(t, asked, o.timesAsked(), "asked before the time OneDrive gave")

				for range 6 {
					clock.Advance(10 * time.Minute)
					sync()
				}
				require.True(t, arrived(remote), "%v", remote.tree())
			})
		}
	}
}

// Validates: R-2.10.5
//
// The same in a watch in which something new is planned every minute.
func TestRunWatch_ATrialThatClosesItsOwnScopeIsNotTheNextOneAgain(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes to a folder that cannot be written")
	}

	for _, own := range ownScopes() {
		for name, refusal := range outages() {
			t.Run(string(own)+" after "+name, func(t *testing.T) {
				syncfixture.InVirtualTime(t, func(t *testing.T) { //nolint:thelper // a test body run in a synctest bubble, like a t.Run subtest
					watchAfterAnOutage(t, own, refusal)
				})
			})
		}
	}
}

// watchAfterAnOutage has a watch in which something new is planned every minute bring over
// what it can after refusal, while what is in folder a fails with own.
func watchAfterAnOutage(t *testing.T, own ownScope, refusal error) {
	t.Helper()

	o := &outage{own: own}
	w := newWrittenFolderWith(t, o.of)
	o.share(w.eng)
	w.eng.hooks.serializeWorkers = true
	w.remote.addFolder(failingFolderID, scenarioRootID, "a")
	w.remote.addFolder("dir-y", scenarioRootID, "y")
	w.watch(t, func() {
		write := func(name string) {
			at := filepath.Join(w.root, name)
			require.NoError(t, os.WriteFile(at, []byte("x"), 0o600))
			w.events <- fsnotify.Event{Name: at, Op: fsnotify.Create}
		}
		o.refuses(refusal)
		o.arrange(t, w.remote, w.root)
		for name := range harnessLocalTree(t, w.root) {
			if strings.HasPrefix(path.Base(name), "z") || strings.HasPrefix(path.Base(name), "f") {
				write(name)
			}
		}
		w.tell()
		syncfixture.VirtualWait(time.Minute)
		o.refuses(nil)
		for i := 0; i < 20 && !arrived(w.remote); i++ {
			write(fmt.Sprintf("n%d", i))
			syncfixture.VirtualWait(time.Minute)
		}
		require.True(t, arrived(w.remote), "%v", w.remote.tree())
	})
}
