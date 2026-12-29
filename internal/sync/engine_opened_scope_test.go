package sync

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.33, R-2.10.9
//
// A shared folder that was read-only is writable again: the upload that is its trial
// succeeds, and three others are refused for a reason of their own. Each of them waits for
// a time of its own. Under the scope that is open now it would go out again at once, and
// the sync would never end.
func TestRunOnce_AStepRefusedWhileItsFolderOpensWaitsByItself(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFolder(failingFolderID, scenarioRootID, "a")
	client := remote.client(t)
	readOnly, asked := true, 0
	client.ListItemPermissionsFn = func(_ context.Context, _ driveid.ID, item string) ([]graph.Permission, error) {
		if readOnly && item == failingFolderID {
			return []graph.Permission{{Roles: []string{"read"}}}, nil
		}

		return []graph.Permission{{Roles: []string{"write"}}}, nil
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	create := client.UploadCreatingFn
	client.UploadCreatingFn = func(
		ctx context.Context, parent, name string, content io.ReaderAt, size int64, created graph.CreatedFunc,
	) (*graph.Item, error) {
		asked++
		if asked > 50 {
			stop()
		}
		if readOnly || strings.HasSuffix(name, "refused") {
			return nil, &graph.GraphError{StatusCode: http.StatusForbidden, Err: graph.ErrForbidden}
		}

		return create(ctx, parent, name, content, size, created)
	}
	eng, root := newTestEngine(t, client)
	eng.hooks.serializeWorkers = true
	eng.permHandler.remoteRootItemID = scenarioRootID
	clock := syncfixture.NewManualClock(time.Date(2025, 6, 15, 12, 0, 0, 0, time.UTC))
	installManualClockForTestEngine(eng, clock)
	sync := func() int {
		asked = 0
		_, err := eng.RunOnce(ctx, syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err, "after %d requests", asked)

		return asked
	}
	sync()
	for _, name := range []string{"a-refused", "b-good", "c-refused", "d-refused"} {
		syncfixture.WriteLocalFile(t, root, "a/"+name, "x")
	}
	require.Equal(t, 1, sync(), "the first is refused, and the folder is read-only")

	readOnly = false
	clock.Advance(time.Minute)
	assert.Equal(t, 4, sync(), "each file is asked for once")
	assert.Contains(t, remote.tree(), "a/b-good")
	assert.Len(t, listRetryWorkForTest(t, eng.store, t.Context()), 3)
	assert.Zero(t, sync(), "none is due")
}

// Validates: R-2.10.33
//
// OneDrive is back, and an upload that was sent before that ends with a 500 now. One 500
// does not close the scope again, and under a scope that is open the upload would go out
// again at once: it has a retry time of its own.
func TestEngineFlow_AStepThatFailsWhileItsScopeIsOpenHasItsOwnRetryTime(t *testing.T) {
	t.Parallel()

	eng, flow, _, clock := pacedTestEngine(t, 4)
	late := openedScopeForTest(t, eng, flow, syncdomain.SKService(), 20)[0]
	late.Trial = syncdomain.ScopeKey{}

	_, err := flow.applyRuntimeCompletionStage(t.Context(), syncexec.CompletionForTest(&syncexec.Completion{
		StepWork: late, Err: &graph.GraphError{StatusCode: http.StatusInternalServerError, Err: graph.ErrServerError}, ErrMsg: "500",
	}))
	require.NoError(t, err)

	scope, active := flow.sched.Scope(syncdomain.SKService())
	require.True(t, active && scope.Opened)
	rows := listRetryWorkForTest(t, eng.store, t.Context())
	require.Len(t, rows, 1)
	assert.Equal(t, late.Path, rows[0].Path)
	assert.Greater(t, rows[0].NextRetryAt, clock.Now().UnixNano())
}
