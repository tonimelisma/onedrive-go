package logfile

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testLimits rotate after a few short lines and keep two rotations.
func testLimits() Limits {
	return Limits{MaxBytes: 64, Rotations: 2}
}

func openForTest(t *testing.T, path string, limits Limits) *File {
	t.Helper()

	file, err := Open(path, limits)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, file.Close()) })

	return file
}

func writeLine(t *testing.T, file *File, line string) {
	t.Helper()

	n, err := file.Write([]byte(line + "\n"))
	require.NoError(t, err)
	require.Equal(t, len(line)+1, n)
}

func readFile(t *testing.T, path string) string {
	t.Helper()

	data, err := os.ReadFile(path) //nolint:gosec // a test's own temporary log
	require.NoError(t, err)

	return string(data)
}

// Validates: R-4.7.4
func TestFile_RotatesAtTheLimitAndKeepsTheNewestRotations(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "onedrive-go.log")
	file := openForTest(t, path, testLimits())

	for _, letter := range []string{"a", "b", "c", "d"} {
		writeLine(t, file, strings.Repeat(letter, 40))
	}

	assert.Equal(t, strings.Repeat("d", 40)+"\n", readFile(t, path))
	assert.Equal(t, strings.Repeat("c", 40)+"\n", readFile(t, path+".1"))
	assert.Equal(t, strings.Repeat("b", 40)+"\n", readFile(t, path+".2"))
	assert.NoFileExists(t, path+".3", "the oldest rotation is dropped, so the log's disk use is bounded")

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm(), "a rotated log's successor is owner-only too")
}

// Validates: R-4.7.4
func TestFile_ARecordLargerThanTheLimitIsWrittenWhole(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "onedrive-go.log")
	file := openForTest(t, path, testLimits())
	long := strings.Repeat("x", 200)

	writeLine(t, file, long)
	writeLine(t, file, "after")

	assert.Equal(t, "after\n", readFile(t, path))
	assert.Equal(t, long+"\n", readFile(t, path+".1"))
}

// Validates: R-4.7.5
//
// The watch keeps its log open for months while every other command writes to
// the same path. A rotation by one of them, or by logrotate, must not leave
// the watch writing to the renamed file.
func TestFile_FollowsARotationAnotherProcessMade(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "onedrive-go.log")
	watch := openForTest(t, path, testLimits())
	opened := watch.followedAt
	watch.now = func() time.Time { return opened }
	writeLine(t, watch, "before")

	require.NoError(t, os.Rename(path, path+".1"))
	writeLine(t, watch, "meanwhile")
	watch.now = func() time.Time { return opened.Add(followInterval) }
	writeLine(t, watch, "after")

	assert.Equal(t, "before\nmeanwhile\n", readFile(t, path+".1"))
	assert.Equal(t, "after\n", readFile(t, path))
}

// Validates: R-4.7.5
func TestFile_WritersOfOnePathLoseNoLineWhenTheyRotateAtOnce(t *testing.T) {
	t.Parallel()

	const writers, lines = 8, 50
	path := filepath.Join(t.TempDir(), "onedrive-go.log")
	limits := Limits{MaxBytes: 512, Rotations: 200}

	var wg sync.WaitGroup
	start := make(chan struct{})
	for range writers {
		// Each has its own open file, as separate processes do.
		file := openForTest(t, path, limits)
		wg.Go(func() {
			<-start
			for range lines {
				_, err := file.Write([]byte(strings.Repeat("y", 19) + "\n"))
				assert.NoError(t, err)
			}
		})
	}
	close(start)
	wg.Wait()

	paths, err := filepath.Glob(path + "*")
	require.NoError(t, err)
	var all bytes.Buffer
	for _, p := range paths {
		all.WriteString(readFile(t, p))
	}
	assert.Equal(t, writers*lines, strings.Count(all.String(), strings.Repeat("y", 19)+"\n"))
	assert.Greater(t, len(paths), 1, "the log rotated")
}

// Validates: R-4.7.4
func TestFile_ARotationThatFailsKeepsLoggingAndSaysSoOnce(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "onedrive-go.log")
	// A non-empty folder where the rotation goes makes the rename fail, for
	// root as well.
	require.NoError(t, os.MkdirAll(filepath.Join(path+".1", "in-the-way"), 0o700))
	file := openForTest(t, path, Limits{MaxBytes: 100, Rotations: 1})

	for range 5 {
		writeLine(t, file, strings.Repeat("z", 40))
	}

	text := readFile(t, path)
	assert.Equal(t, 5, strings.Count(text, strings.Repeat("z", 40)), "no record is lost")
	assert.Equal(t, 1, strings.Count(text, "could not rotate the log file"))
	assert.Contains(t, text, `"level":"WARN"`)
}

// Validates: R-4.7.4
func TestFile_ALogThatIsNotARegularFileIsNeverRotated(t *testing.T) {
	t.Parallel()

	path := filepath.Join(t.TempDir(), "log.fifo")
	require.NoError(t, syscall.Mkfifo(path, 0o644))
	reader, err := os.OpenFile(path, os.O_RDWR, 0) //nolint:gosec // a test's own temporary pipe
	require.NoError(t, err)
	defer reader.Close()

	file := openForTest(t, path, testLimits())
	for range 5 {
		writeLine(t, file, strings.Repeat("n", 40))
	}

	assert.NoFileExists(t, path+".1")
}
