package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"path/filepath"
	"strings"
	stdsync "sync"
	"testing"
	stdsynctest "testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// itemNotFoundAnswer is what OneDrive says of an item it does not have.
const itemNotFoundAnswer = `{"error":{"code":"itemNotFound","message":"not found"}}`

// childrenRoute puts OneDrive's children route in front of the creates of a
// fake: the real Graph client asks it first, with the waits it makes, and the
// fake makes the item once the route has let the create through.
type childrenRoute struct {
	graph *graph.Client
	// missing says whether the route answers that the folder is not there.
	missing func(parentID string, asked int) bool

	mu    stdsync.Mutex
	asked map[string]int
}

func newChildrenRoute(t *testing.T, client *syncfixture.EngineMockClient, missing func(parentID string, asked int) bool) *childrenRoute {
	t.Helper()

	r := &childrenRoute{missing: missing, asked: map[string]int{}}
	var err error
	r.graph, err = graph.NewClient("https://graph.microsoft.com/v1.0", &http.Client{Transport: r},
		syncfixture.StalledServerToken{}, slog.New(slog.DiscardHandler), "children-route")
	require.NoError(t, err)

	upload, folder := client.UploadCreatingFn, client.CreateFolderFn
	client.UploadCreatingFn = func(
		ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
	) (*graph.Item, error) {
		if _, err := r.graph.CreateFile(ctx, driveid.New(syncfixture.EngineTestDriveID), parentID, name); err != nil {
			return nil, fmt.Errorf("asking the children route: %w", err)
		}

		return upload(ctx, parentID, name, content, size, onCreated)
	}
	client.CreateFolderFn = func(ctx context.Context, driveID driveid.ID, parentID, name string) (*graph.Item, error) {
		if _, err := r.graph.CreateFolder(ctx, driveID, parentID, name); err != nil {
			return nil, fmt.Errorf("asking the children route: %w", err)
		}

		return folder(ctx, driveID, parentID, name)
	}

	return r
}

// RoundTrip answers one create.
func (r *childrenRoute) RoundTrip(req *http.Request) (*http.Response, error) {
	_, rest, isItem := strings.Cut(req.URL.Path, "/items/")
	parentID, isCreate := strings.CutSuffix(rest, "/children")
	if !isItem || !isCreate || req.Method != http.MethodPost {
		return nil, fmt.Errorf("%s %s: %w", req.Method, req.URL.Path, errors.ErrUnsupported)
	}
	var body struct{ Name string }
	if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("reading the create: %w", err)
	}
	status, answer := http.StatusCreated, fmt.Sprintf(`{"id":"made","name":%q,"folder":{}}`, body.Name)
	r.mu.Lock()
	r.asked[parentID]++
	asked := r.asked[parentID]
	r.mu.Unlock()
	if r.missing(parentID, asked) {
		status, answer = http.StatusNotFound, itemNotFoundAnswer
	}

	return &http.Response{
		StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}},
		Body: io.NopCloser(strings.NewReader(answer)), Request: req,
	}, nil
}

// Validates: R-5.6.14, R-2.8.7
//
// A folder is deleted on OneDrive as the run begins to send what is new in it.
// That it is not there is the answer to the first create into it: nothing is
// waited for, the other creates into it need not ask, and the rest of the drive
// does not wait either. What is new goes up afterwards, in a folder made anew.
func TestRunOnce_CreatesIntoAFolderThatIsGoneEndAtOnce(t *testing.T) {
	t.Parallel()

	const (
		files, workers = 60, 4
		goneID         = "item-gone-folder"
	)
	stdsynctest.Test(t, func(t *testing.T) {
		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		remote.addFolder(goneID, "root", "d")
		remote.addFile(t, "item-x", goneID, "x.txt", "x\n")
		remote.addFile(t, "item-kept", "root", "kept.txt", "kept\n") // without it OneDrive is emptied, and the delete waits for the user
		client := remote.client(t)
		var deleted stdsync.Once
		route := newChildrenRoute(t, client, func(parentID string, _ int) bool {
			if parentID == goneID {
				deleted.Do(func() { remote.deleteAt(t, "d") })
			}

			return parentID == goneID
		})
		eng, root := newTestEngine(t, client)
		eng.transferWorkers = workers
		runScenarioPass(t, eng)

		want := map[string]string{"other.txt": "other\n", "kept.txt": "kept\n", "d": ""}
		for i := range files {
			name := fmt.Sprintf("d/new-%02d.txt", i)
			want[name] = fmt.Sprintf("new %d\n", i)
			syncfixture.WriteLocalFile(t, root, name, want[name])
		}
		syncfixture.WriteLocalFile(t, root, "other.txt", "other\n")
		began := time.Now()
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)

		assert.Less(t, time.Since(began), 5*time.Second)
		assert.LessOrEqual(t, route.asked[goneID], workers, "only creates already on their way ask the folder that is gone")
		assert.Equal(t, "other\n", remote.tree()["other.txt"])
		for range 3 {
			require.NoError(t, retry.TimeSleep(t.Context(), time.Hour))
			runScenarioPass(t, eng)
		}
		got := remote.tree()
		assert.Equal(t, got, harnessLocalTree(t, root))
		assert.Len(t, got, len(want))
		for name, content := range want {
			if filepath.Ext(name) != "" {
				assert.Equal(t, content, got[name], name)
			}
		}
	})
}

// Validates: R-5.6.14
//
// OneDrive's children route can answer for a while that a folder just made is
// not there. A create into a folder sync has just made itself waits for it, in
// the run that made it and in the next one.
func TestRunOnce_CreatesIntoAFolderJustMadeWaitForIt(t *testing.T) {
	t.Parallel()

	stdsynctest.Test(t, func(t *testing.T) {
		remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
		client := remote.client(t)
		const notYet = 3
		route := newChildrenRoute(t, client, func(parentID string, asked int) bool { return parentID != scenarioRootID && asked <= notYet })
		eng, root := newTestEngine(t, client)

		syncfixture.WriteLocalFile(t, root, "new/deeper/a.txt", "a\n")
		assert.Zero(t, runScenarioPass(t, eng).Superseded)
		assert.Equal(t, "a\n", remote.tree()["new/deeper/a.txt"])

		route.mu.Lock()
		clear(route.asked)
		route.mu.Unlock()
		syncfixture.WriteLocalFile(t, root, "new/deeper/b.txt", "b\n")
		assert.Zero(t, runScenarioPass(t, eng).Superseded)
		assert.Equal(t, "b\n", remote.tree()["new/deeper/b.txt"])
	})
}
