package synctest

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// AnyValue in a WantRecord asks only that the attribute is there.
const AnyValue = "*"

// WantRecord is a record a test expects: its message, and the attributes it
// must carry (others are allowed).
type WantRecord struct {
	Message string
	Attrs   map[string]string
}

// RequireRecords requires that records hold each wanted one, in order.
func RequireRecords(tb testing.TB, records []CapturedRecord, wanted ...WantRecord) {
	tb.Helper()

	next := 0
	for i := range records {
		if next < len(wanted) && wanted[next].matches(&records[i]) {
			next++
		}
	}
	if next < len(wanted) {
		require.Failf(tb, "a record is missing", "wanted %+v after %d others, in:\n%s", wanted[next], next, RecordLines(records))
	}
}

func (w WantRecord) matches(record *CapturedRecord) bool {
	if record.Message != w.Message {
		return false
	}
	for key, value := range w.Attrs {
		got, ok := record.Attrs[key]
		if !ok || (value != AnyValue && got != value) {
			return false
		}
	}

	return true
}

// RecordLines is records as text, one line each.
func RecordLines(records []CapturedRecord) string {
	var lines strings.Builder
	for i := range records {
		fmt.Fprintf(&lines, "%s %s %v\n", records[i].Level, records[i].Message, records[i].Attrs)
	}

	return lines.String()
}
