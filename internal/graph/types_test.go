package graph

import (
	"bytes"
	"log/slog"
	"testing"

	"github.com/stretchr/testify/assert"
)

func assertRedactedURLLogValue(t *testing.T, message string, urlValue any, secretFragment string) {
	t.Helper()

	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{}
			}

			return a
		},
	}))

	logger.Info(message, "url", urlValue)

	output := buf.String()
	assert.Contains(t, output, "[REDACTED]")
	assert.NotContains(t, output, secretFragment)
}

// TestDownloadURL_LogValuer verifies that DownloadURL implements slog.LogValuer
// and redacts the actual URL when logged, preventing accidental exposure of
// embedded authentication tokens.
func TestDownloadURL_LogValuer(t *testing.T) {
	t.Parallel()

	assertRedactedURLLogValue(
		t,
		"download started",
		DownloadURL("https://public.bn1304.livefilestore.com/y4msecret-token-here/file.txt"),
		"secret-token-here",
	)
}

// TestDownloadURL_EmptyComparison verifies that an empty DownloadURL compares
// correctly with the empty string literal.
func TestDownloadURL_EmptyComparison(t *testing.T) {
	t.Parallel()

	var empty DownloadURL
	assert.Equal(t, DownloadURL(""), empty, "zero-value DownloadURL should equal empty string")

	populated := DownloadURL("https://example.com/download")
	assert.NotEqual(t, DownloadURL(""), populated, "populated DownloadURL should not equal empty string")
}

// TestUploadURL_LogValuer verifies that UploadURL implements slog.LogValuer
// and redacts the actual URL when logged, preventing accidental exposure of
// embedded authentication tokens.
func TestUploadURL_LogValuer(t *testing.T) {
	t.Parallel()

	assertRedactedURLLogValue(
		t,
		"upload started",
		UploadURL("https://storage.live.com/uploadSession/secret-token-here"),
		"secret-token-here",
	)
}
