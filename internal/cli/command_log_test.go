package cli

import (
	"bytes"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// requireLogRecord returns the attributes of the one captured record whose
// message is message.
func requireLogRecord(t *testing.T, capture *synctest.LogCapture, message string) map[string]string {
	t.Helper()

	var found []map[string]string
	for _, record := range capture.Records() {
		if record.Message == message {
			found = append(found, record.Attrs)
		}
	}
	require.Len(t, found, 1, "records %q among %v", message, capture.Records())

	return found[0]
}

// writeDebugLogConfig writes a config with one drive that logs at debug
// level to a file of the test, and returns both paths.
func writeDebugLogConfig(t *testing.T) (cfgPath, logPath string) {
	t.Helper()

	dir := t.TempDir()
	logPath = filepath.Join(dir, "onedrive-go.log")
	cfgPath = filepath.Join(dir, "config.toml")
	content := fmt.Sprintf("log_file = %q\nlog_level = \"debug\"\n\n", logPath) +
		`["personal:user@example.com"]` + "\n" +
		fmt.Sprintf("sync_dir = %q\n", filepath.Join(dir, "OneDrive"))
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o600))

	return cfgPath, logPath
}

// The log alone says which command ran, with what, and how it ended.
//
// Validates: R-6.6.42
func TestMainWithWriters_LogsTheCommandsStartAndItsEnd(t *testing.T) {
	tests := []struct {
		name     string
		args     []string
		command  string
		exitCode int
		wantErr  string
	}{
		{"a command that works", []string{"resume"}, "onedrive-go resume", exitSuccess, ""},
		{"a command refused before it starts", []string{"ls", "/Documents"}, "onedrive-go ls", exitSignInRequired, "not logged in"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			setTestDriveHome(t)
			cfgPath, logPath := writeDebugLogConfig(t)

			var stdout, stderr bytes.Buffer
			code := mainWithWriters(append([]string{"--config", cfgPath}, tt.args...), &stdout, &stderr)
			require.Equal(t, tt.exitCode, code, stderr.String())

			contents := readLogFile(t, logPath)
			started := logFileRecord(t, contents, "command started")
			assert.Equal(t, "INFO", started["level"])
			assert.Equal(t, tt.command, started["command"])
			assert.Equal(t, version, started["version"])
			assert.Equal(t, runtime.GOOS, started["os"])
			assert.Equal(t, cfgPath, started["config_path"])
			assert.Equal(t, logPath, started["log_file"])
			assert.Equal(t, "debug", started["log_level"])
			assert.Contains(t, started["flags"], "config="+cfgPath)
			if len(tt.args) > 1 {
				assert.Equal(t, []any{"/Documents"}, started["args"])
			}

			finished := logFileRecord(t, contents, "command finished")
			assert.Equal(t, "INFO", finished["level"])
			assert.Equal(t, tt.command, finished["command"])
			assert.InDelta(t, tt.exitCode, finished["exit_code"], 0)
			assert.Equal(t, false, finished["stop_requested"])
			assert.Contains(t, finished, "duration_ms")
			if tt.wantErr == "" {
				assert.NotContains(t, finished, "error")
			} else {
				assert.Contains(t, finished["error"], tt.wantErr)
			}
			assert.NotContains(t, stderr.String(), "command started", "the console stays as quiet as before")
		})
	}
}

// The command's error ends what the terminal shows at every verbosity: no
// record follows it.
//
// Validates: R-6.6.42
func TestMainWithWriters_TheErrorIsTheLastLineAtEveryVerbosity(t *testing.T) {
	for _, flag := range []string{"--verbose", "--debug"} {
		t.Run(flag, func(t *testing.T) {
			setTestDriveHome(t)
			cfgPath, logPath := writeDebugLogConfig(t)

			var stdout, stderr bytes.Buffer
			code := mainWithWriters([]string{"--config", cfgPath, flag, "ls", "/Documents"}, &stdout, &stderr)
			require.Equal(t, exitSignInRequired, code)

			lines := strings.Split(strings.TrimSpace(stderr.String()), "\n")
			assert.Contains(t, lines[len(lines)-1], "Run 'onedrive-go login' to sign in.")
			assert.NotContains(t, lines[len(lines)-1], "level=")
			logFileRecord(t, readLogFile(t, logPath), "command finished")
		})
	}
}

// A sharing link opens its item for whoever holds it, so no command writes
// one to the log, wherever on the command line it stood.
//
// Validates: R-6.6.42
func TestMainWithWriters_NoSharingLinkReachesTheLog(t *testing.T) {
	const link = "https://1drv.ms/u/s!SecretShare"
	for _, args := range [][]string{
		{"stat", link},
		{"get", link},
		{"put", "file.txt", link},
		{"drive", "add", link},
		{"drive", "add", "HTTPS://1drv.ms/u/s!SecretShare"},
		{"drive", "add", "1drv.ms/u/s!SecretShare"},
		{"drive", "remove", "--drive", link},
		{"drive", "search", link},
		{"--drive", link, "ls", "/"},
		{"--drive", link, "pause"},
		{"--drive", link, "sync", "--dry-run"},
		{"--drive", link, "status"},
		{"--account", link, "logout"},
		{"ls", link},
		{"stat", "1drv.ms/u/s!SecretShare"},
	} {
		t.Run(fmt.Sprint(args), func(t *testing.T) {
			setTestDriveHome(t)
			cfgPath, logPath := writeDebugLogConfig(t)

			var stdout, stderr bytes.Buffer
			mainWithWriters(append([]string{"--config", cfgPath}, args...), &stdout, &stderr)

			contents := readLogFile(t, logPath)
			assert.Contains(t, contents, `"msg":"command finished"`)
			assert.NotContains(t, contents, "SecretShare")
		})
	}
}

// Validates: R-6.6.42, R-6.3.6
func TestShutdownContext_ASignalReachesTheCommandsLog(t *testing.T) {
	// Not parallel: sends a real SIGINT to the process.
	capture, logger := synctest.NewLogCapture()
	parent := withCommandLogSlot(t.Context())
	commandLogSlotFrom(parent).Store(logger)

	console, consoleLogger := synctest.NewLogCapture()
	ctx, stop := shutdownContext(parent, consoleLogger, nil)
	defer stop()

	require.NoError(t, syscall.Kill(os.Getpid(), syscall.SIGINT), "failed to send SIGINT")
	synctest.ReceiveWithin(t, ctx.Done(), "the first SIGINT to cancel the context")

	attrs := requireLogRecord(t, capture, "signal received; stopping")
	assert.Equal(t, "interrupt", attrs["signal"])
	assert.Equal(t, "true", attrs[logFileOnlyKey])
	assert.Len(t, console.Records(), 1, "the terminal is told once")
}

// Validates: R-6.6.42, R-2.8.1
func TestApplyFileLogLevel_LogsAChangeWhicheverWayItGoes(t *testing.T) {
	setTestDriveHome(t)
	_, logPath := writeDebugLogConfig(t)

	logging := config.DefaultConfig().LoggingConfig
	logging.LogFile = logPath
	cc := &CLIContext{Logger: slog.New(slog.DiscardHandler), StatusWriter: &bytes.Buffer{}}
	require.NoError(t, cc.useLoggingConfig(logging))
	cc.applyFileLogLevel("error")
	cc.applyFileLogLevel("error")
	require.NoError(t, cc.closeCommandLogger())

	record := logFileRecord(t, readLogFile(t, logPath), "log file level changed")
	assert.Equal(t, "ERROR", record["to"])
}
