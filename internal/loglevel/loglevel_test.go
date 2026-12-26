package loglevel

import (
	"bytes"
	"context"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Validates: R-6.6.30
func TestNotice_SitsBetweenInfoAndWarn(t *testing.T) {
	t.Parallel()

	assert.Greater(t, Notice, slog.LevelInfo, "the log file at INFO keeps notices")
	assert.Less(t, Notice, slog.LevelWarn, "a notice is not a warning")
}

// Validates: R-6.6.30
func TestReplaceLevelName_PrintsNoticeInStructuredOutput(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: ReplaceLevelName}))
	logger.Log(context.Background(), Notice, "OneDrive is reachable again")
	logger.Warn("still a warning")

	assert.Contains(t, buf.String(), `"level":"NOTICE"`)
	assert.Contains(t, buf.String(), `"level":"WARN"`)
	assert.NotContains(t, buf.String(), "INFO+2")
}

// Validates: R-6.6.3
func TestParse_ReadsTheNamesAndNothingElse(t *testing.T) {
	t.Parallel()

	want := []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError}
	for i, name := range Names() {
		level, known := Parse(name)
		assert.True(t, known, name)
		assert.Equal(t, want[i], level, name)
	}

	for _, name := range []string{"", "INFO", "warn+1", "notice", "trace"} {
		_, known := Parse(name)
		assert.False(t, known, name)
	}
}
