package sync

import (
	"context"
	"fmt"
	"log/slog"
	stdsync "sync"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
)

// transferRules reads a watch's log and holds the watch to what keeps looks and running
// transfers apart, which the trees show only when a wrong step also lost something: no
// step succeeds while a look is made, none that a look has ended does, and an upload
// changes OneDrive only while its note stands.
type transferRules struct {
	mu      stdsync.Mutex // guards what follows
	looking bool
	ended   map[int64]bool
	looks   int
	broken  []string
}

func newTransferRules() *transferRules { return &transferRules{ended: map[int64]bool{}} }

// harness is newSyncHarnessWithClient with an engine that is held to the rules.
func (r *transferRules) harness(t *testing.T, remote *moveScenarioRemote, client *syncfixture.EngineMockClient) *syncHarness {
	t.Helper()
	eng, syncRoot := newTestEngineWithLogger(t, client, r.logger(syncfixture.TestLogger(t).Handler()))
	remote.uploading = func(itemID string) { r.uploading(t, eng, itemID) }

	return &syncHarness{eng: eng, remote: remote, syncRoot: syncRoot}
}

// uploading holds eng to having written down what it uploads to the item, now that all of
// the content is there and OneDrive is about to change.
func (r *transferRules) uploading(t *testing.T, eng *testEngine, itemID string) {
	t.Helper()
	var noted int
	err := syncstoretest.RawDB(t, eng.store).QueryRowContext(context.WithoutCancel(t.Context()),
		`SELECT count(*) FROM items WHERE json_extract(r_begun, '$.Facts.ID') = ?`, itemID).Scan(&noted)
	r.mu.Lock()
	defer r.mu.Unlock()
	if err != nil || noted == 0 {
		r.broken = append(r.broken, fmt.Sprintf("an upload to %s changes OneDrive without a note: %v", itemID, err))
	}
}

// logger is one the rules read, over inner.
func (r *transferRules) logger(inner slog.Handler) *slog.Logger {
	return slog.New(&rulesHandler{Handler: inner, rules: r})
}

type rulesHandler struct {
	slog.Handler

	rules *transferRules
}

func (h *rulesHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *rulesHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &rulesHandler{Handler: h.Handler.WithAttrs(attrs), rules: h.rules}
}

func (h *rulesHandler) WithGroup(name string) slog.Handler {
	return &rulesHandler{Handler: h.Handler.WithGroup(name), rules: h.rules}
}

func (h *rulesHandler) Handle(ctx context.Context, record slog.Record) error { //nolint:gocritic // slog.Handler's signature
	h.rules.read(&record)
	if !h.Handler.Enabled(ctx, record.Level) {
		return nil
	}

	return h.Handler.Handle(ctx, record) //nolint:wrapcheck // the handler it stands for
}

func (r *transferRules) read(record *slog.Record) {
	var id int64
	var outcome string
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "action_id":
			id = attr.Value.Int64()
		case "outcome":
			outcome = attr.Value.String()
		}

		return true
	})
	r.mu.Lock()
	defer r.mu.Unlock()
	switch record.Message {
	case "processing watch steady-state replan":
		r.looking = true
		r.looks++
	case "watch replan complete", "the new plan was not made; trying again":
		r.looking = false
	case "ending a transfer that is no longer wanted":
		r.looking = false
		r.ended[id] = true
	case "action started":
		delete(r.ended, id)
	case "action finished":
		if outcome == "succeeded" && (r.looking || r.ended[id]) {
			r.broken = append(r.broken, fmt.Sprintf("action %d succeeded: during a look %t, ended by one %t", id, r.looking, r.ended[id]))
		}
	}
}

// check fails the test for each rule that was broken, or when the log of a watch has no look.
func (r *transferRules) check(t *testing.T, watched bool) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	assert.Empty(t, r.broken)
	assert.Equal(t, watched, r.looks > 0, "a watch's looks are in its log")
}

// Validates: R-6.10.25
func TestTransferRules_SeeAStepThatALookDoesNotAllow(t *testing.T) {
	t.Parallel()

	const look, end, ending = "processing watch steady-state replan", "watch replan complete", "ending a transfer that is no longer wanted"
	for name, c := range map[string]struct {
		before  []string
		outcome string
		broken  int
	}{
		"after a look":              {[]string{look, end}, "succeeded", 0},
		"during a look":             {[]string{look}, "succeeded", 1},
		"canceled during a look":    {[]string{look}, "superseded", 0},
		"ended by a look":           {[]string{look, ending}, "succeeded", 1},
		"ended and superseded":      {[]string{look, ending}, "superseded", 0},
		"another step has its name": {[]string{look, ending, "action started"}, "succeeded", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rules := newTransferRules()
			logger := rules.logger(syncfixture.TestLogger(t).Handler()).With("a", "b")
			for _, message := range c.before {
				logger.Debug(message, slog.Int64("action_id", 7))
			}
			logger.Debug("action finished", slog.Int64("action_id", 7), slog.String("outcome", c.outcome))
			assert.Len(t, rules.broken, c.broken)
		})
	}
}
