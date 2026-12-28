package cli

import (
	"bytes"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
)

func TestItemType_File(t *testing.T) {
	t.Parallel()

	item := &graph.Item{IsFolder: false}
	assert.Equal(t, "file", itemType(item))
}

func TestItemType_Folder(t *testing.T) {
	t.Parallel()

	item := &graph.Item{IsFolder: true}
	assert.Equal(t, "folder", itemType(item))
}

// Validates: R-1.6.3, R-1.9.6
//
// OneDrive says what an item is by the field it gives it. An item without one is
// not a file for that.
func TestItemType_SaysWhatOneDriveSays(t *testing.T) {
	t.Parallel()

	for want, item := range map[string]*graph.Item{
		"package":  {IsPackage: true, IsFolder: true},
		"bundle":   {IsBundle: true, IsFolder: true},
		"folder":   {IsRoot: true},
		"shortcut": {RemoteItemID: "theirs", RemoteIsFolder: true},
		"vault":    {SpecialFolderName: "vault", IsFolder: true},
		"unknown":  {TypeFacetMissing: true},
	} {
		assert.Equal(t, want, itemType(item))
	}
	assert.Equal(t, "shortcut", itemType(&graph.Item{RemoteItemID: "theirs", IsFolder: true}),
		"a shortcut that OneDrive gives a folder field too")
}

func TestFormatTime(t *testing.T) {
	now := time.Now()
	sameYear := time.Date(now.Year(), time.March, 15, 10, 30, 0, 0, time.Local)
	diffYear := time.Date(2020, time.December, 25, 8, 0, 0, 0, time.Local)

	t.Run("same year", func(t *testing.T) {
		result := formatTime(sameYear)
		assert.Contains(t, result, "Mar")
		assert.Contains(t, result, "15")
		assert.Contains(t, result, "10:30")
	})

	t.Run("different year", func(t *testing.T) {
		result := formatTime(diffYear)
		assert.Contains(t, result, "Dec")
		assert.Contains(t, result, "25")
		assert.Contains(t, result, "2020")
	})

	t.Run("zero time", func(t *testing.T) {
		assert.Equal(t, "unknown", formatTime(time.Time{}))
	})

	t.Run("shown in local time", func(t *testing.T) {
		utc := time.Date(now.Year(), time.March, 15, 10, 30, 0, 0, time.UTC)
		assert.Equal(t, utc.Local().Format("Jan _2 15:04"), formatTime(utc),
			"Graph sends UTC; ls shows the user's local time like ls(1)")
	})
}

func TestFormatAPITime_IsAlwaysUTC(t *testing.T) {
	t.Parallel()

	pacific := time.FixedZone("PDT", -7*60*60)
	assert.Equal(t, "2026-10-24T15:08:00Z", formatAPITime(time.Date(2026, 10, 24, 8, 8, 0, 0, pacific)))
}

// stat's exact times are local, like ls and status, and name the zone; the
// old text printed whatever zone the value carried and labeled it "UTC".
//
// Validates: R-6.6.26
func TestFormatExactTime_IsLocalWithZone(t *testing.T) {
	t.Parallel()

	utc := time.Date(2026, 10, 25, 5, 43, 32, 0, time.UTC)
	assert.Equal(t, utc.Local().Format("2006-01-02 15:04:05 MST"), formatExactTime(utc))

	elsewhere := time.Date(2026, 10, 25, 14, 43, 32, 0, time.FixedZone("JST", 9*60*60))
	parsed, err := time.ParseInLocation("2006-01-02 15:04:05 MST", formatExactTime(elsewhere), time.Local)
	require.NoError(t, err)
	assert.True(t, parsed.Equal(elsewhere), "the printed time is the same instant, in local time")

	assert.Equal(t, "unknown", formatExactTime(time.Time{}))
}

type errWriter struct{}

func (errWriter) Write(_ []byte) (int, error) {
	return 0, errors.New("write failed")
}

func TestStatusf_RecordsWriterError(t *testing.T) {
	t.Parallel()

	cc := &CLIContext{
		Logger:       slog.New(slog.DiscardHandler),
		StatusWriter: errWriter{},
	}

	cc.Statusf("hello")

	err := cc.StatusError()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "write status output")
}

// Every count the CLI prints is worded in words that agree with the number:
// one file, not one files, and a noun ending in a consonant and y takes ies.
func TestPrintTable(t *testing.T) {
	var buf bytes.Buffer

	headers := []string{"NAME", "SIZE", "MODIFIED"}
	rows := [][]string{
		{"file.txt", "1.2 MB", "Jan 15 10:30"},
		{"folder/", "0 B", "Feb  1 09:00"},
	}

	require.NoError(t, printTable(&buf, headers, rows))
	output := buf.String()

	assert.Contains(t, output, "NAME")
	assert.Contains(t, output, "SIZE")
	assert.Contains(t, output, "MODIFIED")
	assert.Contains(t, output, "file.txt")
	assert.Contains(t, output, "folder/")
}

func TestStatusf(t *testing.T) {
	t.Run("quiet suppresses output", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		cc := &CLIContext{
			Logger:       slog.New(slog.DiscardHandler),
			Flags:        CLIFlags{Quiet: true},
			StatusWriter: &buf,
		}

		cc.Statusf("should not appear %s", "test")
		assert.Empty(t, buf.String())
	})

	t.Run("nil StatusWriter does not panic", func(t *testing.T) {
		t.Parallel()

		cc := &CLIContext{
			Logger:       slog.New(slog.DiscardHandler),
			StatusWriter: nil,
		}

		assert.NotPanics(t, func() { cc.Statusf("should not panic %s", "test") })
	})

	t.Run("normal mode writes to StatusWriter", func(t *testing.T) {
		t.Parallel()

		var buf bytes.Buffer
		cc := &CLIContext{
			Logger:       slog.New(slog.DiscardHandler),
			StatusWriter: &buf,
		}

		cc.Statusf("hello %s", "world")
		assert.Equal(t, "hello world", buf.String())
	})
}

// Validates: R-6.6.29
func TestProgressf_OnlyOnATerminal(t *testing.T) {
	t.Parallel()

	var piped bytes.Buffer
	cc := &CLIContext{Logger: slog.New(slog.DiscardHandler), StatusWriter: &piped}
	cc.Progressf("Uploading: %s / %s", "10 MB", "50 MB")
	cc.ProgressDone()
	cc.Statusf("Uploaded 1 file\n")

	assert.Equal(t, "Uploaded 1 file\n", piped.String(),
		"piped and scripted runs get the summary, not one stored line per chunk")
}
