package synctest

import (
	"fmt"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Validates: R-6.6.42
//
// A record matches on its message and the attributes asked for, and the order
// of the wanted records counts.
func TestRequireRecords_WantsEachRecordInOrder(t *testing.T) {
	t.Parallel()

	started := CapturedRecord{Level: slog.LevelInfo, Message: "started", Attrs: map[string]string{"item": "a", "size": "3"}}
	ended := CapturedRecord{Level: slog.LevelInfo, Message: "ended"}
	records := []CapturedRecord{started, ended}

	RequireRecords(t, records, WantRecord{Message: "started", Attrs: map[string]string{"item": "a", "size": AnyValue}}, WantRecord{Message: "ended"})

	for name, want := range map[string]WantRecord{
		"another message":     {Message: "stopped"},
		"another value":       {Message: "started", Attrs: map[string]string{"item": "b"}},
		"a missing attribute": {Message: "started", Attrs: map[string]string{"drive": AnyValue}},
	} {
		assert.False(t, want.matches(&started), name)
	}

	failing := &recordingTB{TB: t}
	func() {
		defer func() { _ = recover() }()
		RequireRecords(failing, records, WantRecord{Message: "ended"}, WantRecord{Message: "started"})
	}()
	assert.Contains(t, failing.message, "wanted {Message:started", "the records are there, in the other order")
}

// recordingTB keeps a failure instead of failing the test.
type recordingTB struct {
	testing.TB
	message string
}

func (tb *recordingTB) Helper() {}

func (tb *recordingTB) Errorf(format string, args ...any) {
	tb.message = fmt.Sprintf(format, args...)
}

func (tb *recordingTB) FailNow() { panic("the test would have stopped here") }
