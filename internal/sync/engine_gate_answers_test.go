package sync

import (
	"context"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

//nolint:gochecknoglobals // flag registration is package-level by definition.
var updateGolden = flag.Bool("update", false, "rewrite the golden files from what the tests see")

const accepted = "ok"

// uploadAnswers are the answers OneDrive can give an upload, by the name the
// golden file has for them. Any other name takes it.
func uploadAnswers() map[string]error {
	return map[string]error{
		"429+45": throttledFor(45 * time.Second),
		"429":    throttledFor(0),
		"503+45": &graph.GraphError{StatusCode: http.StatusServiceUnavailable, Err: graph.ErrServerError, RetryAfter: 45 * time.Second},
		"500":    &graph.GraphError{StatusCode: http.StatusInternalServerError, Err: graph.ErrServerError},
		"507":    &graph.GraphError{StatusCode: http.StatusInsufficientStorage, Err: graph.ErrServerError},
		"400":    &graph.GraphError{StatusCode: http.StatusBadRequest, Err: graph.ErrBadRequest},
		"stale":  fmt.Errorf("the file changed: %w", syncdomain.ErrActionPreconditionChanged),
	}
}

// answeringRemote gives the uploads the answers of a script in turn, then takes
// each one, and records when each came.
type answeringRemote struct {
	clock *syncfixture.ManualClock
	began time.Time

	mu     stdsync.Mutex // guards the fields below
	script []string
	seen   []string
}

func (r *answeringRemote) answer(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	answer := accepted
	if len(r.script) > 0 {
		answer, r.script = r.script[0], r.script[1:]
	}
	r.seen = append(r.seen, fmt.Sprintf("%5s %s %s", r.clock.Now().Sub(r.began), strings.TrimSuffix(name, ".txt"), answer))

	return uploadAnswers()[answer]
}

func (r *answeringRemote) wrap(inner *syncfixture.EngineMockClient) *syncfixture.EngineMockClient {
	out := *inner
	out.UploadFn = func(
		ctx context.Context, driveID driveid.ID, parentID, name string, content io.ReaderAt, size int64, mtime time.Time, progress graph.ProgressFunc,
	) (*graph.Item, error) {
		if err := r.answer(name); err != nil {
			return nil, err
		}
		return inner.UploadFn(ctx, driveID, parentID, name, content, size, mtime, progress)
	}
	out.UploadCreatingFn = func(
		ctx context.Context, parentID, name string, content io.ReaderAt, size int64, onCreated graph.CreatedFunc,
	) (*graph.Item, error) {
		if err := r.answer(name); err != nil {
			return nil, err
		}
		return inner.UploadCreatingFn(ctx, parentID, name, content, size, onCreated)
	}

	return &out
}

// Validates: R-2.10.5, R-2.10.7, R-2.10.8, R-2.10.11, R-2.10.14, R-6.8.24
//
// What sync sends, and when, after each answer a trial of each scope can get:
// eight files, one worker, a one-shot sync every twenty seconds until nothing
// is left. The golden file holds every request with its time and its answer,
// and what `status` says after each sync that left something.
//
// The file records an order, so the test pins the one it was recorded in, and
// its name keeps it out of the runs that repeat each TestRunOnce_ scenario
// with another.
func TestGateAnswers_WhatFollowsEachAnswerToATrial(t *testing.T) {
	t.Parallel()

	runUnderDispatchOrder(t, "forward", gateAnswersAreAsRecorded)
}

func gateAnswersAreAsRecorded(t *testing.T) {
	t.Helper()

	var got strings.Builder
	for _, gate := range []struct{ name, opens string }{
		{"throttle", "ok 429+45"},
		{"service", "ok 503+45"},
		{"service without a time", "500 500 500 500 500"},
		{"quota", "ok 507 507 507"},
	} {
		for _, answers := range []string{
			accepted, "429+45", "429", "503+45", "500", "507", "400", "stale",
			"ok ok 429+45", "ok 503+45", "ok 500 400 stale", "429+45 503+45 ok 429",
		} {
			fmt.Fprintf(&got, "== %s, then %s\n%s\n", gate.name, answers, gateStory(t, gate.opens+" "+answers))
		}
	}

	golden := filepath.Join("testdata", "gate_answers.golden")
	if *updateGolden {
		require.NoError(t, os.WriteFile(golden, []byte(got.String()), 0o600))
	}
	want, err := os.ReadFile(golden) //nolint:gosec // a fixed path under testdata
	require.NoError(t, err)
	assert.Equal(t, string(want), got.String())
}

func gateStory(t *testing.T, script string) string {
	t.Helper()

	const files, syncs = 8, 40
	began := time.Date(2026, 11, 3, 9, 0, 0, 0, time.UTC)
	clock := syncfixture.NewManualClock(began)
	server := &answeringRemote{clock: clock, began: began, script: strings.Fields(script)}
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	eng, syncRoot := newTestEngine(t, server.wrap(remote.client(t)))
	eng.hooks.serializeWorkers = true
	installManualClockForTestEngine(eng, clock)
	eng.hooks.wait = func(_ context.Context, d time.Duration) error {
		clock.Advance(d)
		return nil
	}
	for i := range files {
		syncfixture.WriteLocalFile(t, syncRoot, fmt.Sprintf("%c.txt", 'a'+i), "content")
	}

	for range syncs {
		report, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		if report.LeftForNextSync+report.LastPassFailed == 0 {
			break
		}
		status, err := eng.store.ReadDriveStatusSnapshot(t.Context())
		require.NoError(t, err)
		line := fmt.Sprintf("%5s left %d, failed %d", clock.Now().Sub(began), report.LeftForNextSync, report.LastPassFailed)
		for _, group := range syncstore.ProjectStoredConditionGroups(&status.DriveConditions) {
			line += fmt.Sprintf(", %s %d", group.ConditionKey, group.Count)
		}
		server.seen = append(server.seen, line)
		clock.Advance(20 * time.Second)
	}
	require.Len(t, remote.tree(), files, "every file is on OneDrive in the end")

	return strings.Join(server.seen, "\n")
}
