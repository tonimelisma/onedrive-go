package e2e

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// outputTailLimit bounds how much of a command's output a failure message or a
// test log prints: its last 4 KiB, where the command's error and summary
// stand. The test's debug log holds the whole output.
const outputTailLimit = 4 << 10

// outputTail is the end of a command's output.
func outputTail(output string) string {
	return lastLinesOf(output, outputTailLimit, "the test's debug log")
}

// debugLogDumpLimit bounds how much of a failed test's debug log the job log
// shows: its last 64 KiB, where the failing command stands. The log file, a
// CI artifact, holds the whole of it.
const debugLogDumpLimit = 64 << 10

// debugLogDump is what a failed test prints of its debug log: the file that
// holds the whole log, then the log's end.
func debugLogDump(logPath, log string) string {
	return fmt.Sprintf("=== DEBUG LOG DUMP (%s) ===\n%s", logPath, lastLinesOf(log, debugLogDumpLimit, logPath))
}

// lastLinesOf is the last lines of text that fit in limit bytes, the cut
// marked with where the whole text is. It cuts between two lines, because CI's
// log filter (testutil/redact) knows a value only whole; a last line longer
// than limit is left out.
func lastLinesOf(text string, limit int, wholeTextAt string) string {
	if len(text) <= limit {
		return text
	}

	tail := ""
	if newline := strings.IndexByte(text[len(text)-limit-1:], '\n'); newline >= 0 {
		tail = text[len(text)-limit-1+newline+1:]
	}

	return fmt.Sprintf("[first %d bytes cut; %s holds them]\n%s", len(text)-len(tail), wholeTextAt, tail)
}

// debugEventsSummaryLimit is how many of a stream's last events a failure
// prints.
const debugEventsSummaryLimit = 10

// debugEventsSummary is what a failure prints of a debug-event stream: how
// many events it holds, then one line for each of the last
// debugEventsSummaryLimit (debugEventSummary).
func debugEventsSummary(events []syncdomain.EngineDebugEvent) string {
	if len(events) == 0 {
		return "no events"
	}

	shown := events[max(0, len(events)-debugEventsSummaryLimit):]
	var summary strings.Builder
	fmt.Fprintf(&summary, "%d events, the last %d:", len(events), len(shown))
	for i := range shown {
		summary.WriteString("\n  " + debugEventSummary(&shown[i]))
	}

	return summary.String()
}

// debugEventSummary is one event's line: its type, observer, note, path and
// the end of its error.
func debugEventSummary(event *syncdomain.EngineDebugEvent) string {
	line := string(event.Type)
	for _, field := range []struct{ name, value string }{
		{name: "observer", value: event.Observer},
		{name: "note", value: event.Note},
		{name: "path", value: event.Path},
	} {
		if field.value != "" {
			line += " " + field.name + "=" + field.value
		}
	}
	if event.Error != "" {
		line += " error=" + outputTail(event.Error)
	}

	return line
}

// Validates: R-6.10.27
//
// A long output is cut between two lines, so no value in it is cut in two.
func TestLastLinesOf_CutsBetweenLines(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "ab\ncd\n", lastLinesOf("ab\ncd\n", 6, "the log"))
	assert.Equal(t, "[first 3 bytes cut; the log holds them]\ncd\n", lastLinesOf("ab\ncd\n", 5, "the log"))
	assert.Equal(t, "[first 3 bytes cut; the log holds them]\ncd\n", lastLinesOf("ab\ncd\n", 3, "the log"))
	assert.Equal(t, "[first 6 bytes cut; the log holds them]\n", lastLinesOf("abcdef", 5, "the log"))
	assert.Empty(t, lastLinesOf("", 5, "the log"))

	dump := debugLogDump("/logs/TestPlanted.log", strings.Repeat("x\n", debugLogDumpLimit)+"Error: the end")
	assert.True(t, strings.HasPrefix(dump, "=== DEBUG LOG DUMP (/logs/TestPlanted.log) ===\n[first "), "%.80s", dump)
	assert.True(t, strings.HasSuffix(dump, "\nError: the end"))
	assert.Less(t, len(dump), debugLogDumpLimit+200)
}

func TestDebugEventsSummary_ShowsTheLastEvents(t *testing.T) {
	t.Parallel()

	events := make([]syncdomain.EngineDebugEvent, debugEventsSummaryLimit+2, debugEventsSummaryLimit+3)
	events = append(events, syncdomain.EngineDebugEvent{
		Type: "websocket_connect_failed", Observer: "remote", Note: "mount_root", Path: "e2e-folder", Error: "graph: HTTP 503",
	})

	summary := debugEventsSummary(events)
	assert.True(t, strings.HasPrefix(summary, "13 events, the last 10:"), "summary: %s", summary)
	assert.True(t, strings.HasSuffix(summary,
		"\n  websocket_connect_failed observer=remote note=mount_root path=e2e-folder error=graph: HTTP 503"), "summary: %s", summary)
	assert.Equal(t, debugEventsSummaryLimit, strings.Count(summary, "\n  "), "one line for each of the last events")
	assert.Equal(t, "no events", debugEventsSummary(nil))
}
