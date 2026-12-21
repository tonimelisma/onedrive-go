package cli

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeTerminal is a terminal's screen as text: it interprets the few controls
// the product writes, wraps long lines and fails the test on any other
// control, so a test reads what a person would see.
type fakeTerminal struct {
	columns, rows int
	lines         [][]rune
	row, column   int
	unknown       []string
	writes        int
}

func newFakeTerminal(columns, rows int) *fakeTerminal {
	return &fakeTerminal{columns: columns, rows: rows, lines: [][]rune{nil}}
}

func (f *fakeTerminal) screen() *terminalScreen {
	return &terminalScreen{
		status:     f,
		size:       func() (int, int) { return f.columns, f.rows },
		foreground: func() bool { return true },
		now:        time.Now,
	}
}

func (f *fakeTerminal) Write(p []byte) (int, error) {
	f.writes++
	text := string(p)
	for text != "" {
		switch {
		case strings.HasPrefix(text, eraseDown):
			f.lines = f.lines[:f.row+1]
			f.lines[f.row] = f.lines[f.row][:min(f.column, len(f.lines[f.row]))]
			text = text[len(eraseDown):]
		case strings.HasPrefix(text, cursorUp):
			f.row = max(0, f.row-1)
			text = text[len(cursorUp):]
		case text[0] == '\r':
			f.column = 0
			text = text[1:]
		case text[0] == '\n':
			f.newLine()
			text = text[1:]
		default:
			r, size := utf8.DecodeRuneInString(text)
			if r < ' ' {
				f.unknown = append(f.unknown, fmt.Sprintf("%q", r))
			}
			f.put(r)
			text = text[size:]
		}
	}

	return len(p), nil
}

func (f *fakeTerminal) newLine() {
	f.row++
	f.column = 0
	if f.row == len(f.lines) {
		f.lines = append(f.lines, nil)
	}
}

func (f *fakeTerminal) put(r rune) {
	if f.column == f.columns {
		f.newLine()
	}
	line := f.lines[f.row]
	for len(line) <= f.column {
		line = append(line, ' ')
	}
	line[f.column] = r
	f.lines[f.row] = line
	f.column++
}

func (f *fakeTerminal) text() string {
	lines := make([]string, len(f.lines))
	for i, line := range f.lines {
		lines[i] = strings.TrimRight(string(line), " ")
	}

	return strings.Join(lines, "\n")
}

// Everything printed scrolls above the area, on either stream, whatever the
// area looked like when it was printed.
//
// Validates: R-6.6.40
func TestTerminalScreen_LinesGoAboveTheArea(t *testing.T) {
	t.Parallel()

	term := newFakeTerminal(40, 10)
	screen := term.screen()
	out := &terminalStream{screen: screen, w: term}
	errOut := &terminalStream{screen: screen, w: term}

	require.NoError(t, screen.show([]string{"a 10%", "total 5%"}))
	assert.Equal(t, "a 10%\ntotal 5%", term.text())

	_, err := out.Write([]byte("Uploaded b\n"))
	require.NoError(t, err)
	require.NoError(t, screen.show([]string{"a 20%", "c 1%", "total 8%"}))
	_, err = errOut.Write([]byte("Warning: slow\n"))
	require.NoError(t, err)
	assert.Equal(t, "Uploaded b\nWarning: slow\na 20%\nc 1%\ntotal 8%", term.text())

	require.NoError(t, screen.show(nil))
	assert.Equal(t, "Uploaded b\nWarning: slow\n", term.text(), "nothing of the area stays")
	assert.Empty(t, term.unknown)
}

// Validates: R-6.6.40
func TestTerminalScreen_FitsTheTerminal(t *testing.T) {
	t.Parallel()

	term := newFakeTerminal(20, 4)
	screen := term.screen()

	require.NoError(t, screen.show([]string{"1", "2", "3", strings.Repeat("x", 50)}))
	assert.Equal(t, "2\n3\n"+strings.Repeat("x", 19), term.text(),
		"the last lines that fit under one row, none wrapping")

	// The terminal gets narrower: what is on it now takes more rows.
	require.NoError(t, screen.show(nil))
	term = newFakeTerminal(10, 10)
	screen = term.screen()
	wide := 20
	screen.size = func() (int, int) { return wide, 10 }
	_, err := (&terminalStream{screen: screen, w: term}).Write([]byte("kept\n"))
	require.NoError(t, err)
	require.NoError(t, screen.show([]string{strings.Repeat("y", 19)}))
	wide = 10
	require.NoError(t, screen.show([]string{"after"}))
	assert.Equal(t, "kept\nafter", term.text())
}

// Validates: R-6.6.40
func TestTerminalScreen_LeavesAPromptAndTheShellAlone(t *testing.T) {
	t.Parallel()

	term := newFakeTerminal(40, 10)
	screen := term.screen()
	stream := &terminalStream{screen: screen, w: term}
	require.NoError(t, screen.show([]string{"10%"}))

	_, err := stream.Write([]byte("Continue? [y/N] "))
	require.NoError(t, err)
	require.NoError(t, screen.show([]string{"20%"}))
	assert.Equal(t, "Continue? [y/N]", term.text(), "a prompt stays the last thing on the screen")

	_, err = stream.Write([]byte("\n"))
	require.NoError(t, err)
	assert.Equal(t, "Continue? [y/N]\n20%", term.text())

	screen.foreground = func() bool { return false }
	require.NoError(t, screen.show([]string{"30%"}))
	before := term.writes
	require.NoError(t, screen.show([]string{"40%"}))
	assert.Equal(t, before, term.writes, "a background job draws nothing")
}

// Validates: R-6.6.29
func TestTerminalScreen_ShowLineIsThrottled(t *testing.T) {
	t.Parallel()

	term := newFakeTerminal(40, 10)
	screen := term.screen()
	now := time.Unix(0, 0)
	screen.now = func() time.Time { return now }

	require.NoError(t, screen.showLine("1%"))
	require.NoError(t, screen.showLine("2%"))
	assert.Equal(t, "1%", term.text())
	now = now.Add(progressLineInterval)
	require.NoError(t, screen.showLine("3%"))
	assert.Equal(t, "3%", term.text())
	require.NoError(t, screen.show(nil))
	require.NoError(t, screen.showLine("4%"))
	assert.Equal(t, "4%", term.text(), "the first line after a clear shows at once")
}

// Validates: R-6.6.40
func TestTerminalScreen_ConcurrentWritersNeverMix(t *testing.T) {
	t.Parallel()

	const writers, each = 8, 50
	term := newFakeTerminal(40, 10)
	screen := term.screen()
	var wg sync.WaitGroup
	for w := range writers {
		wg.Go(func() {
			stream := &terminalStream{screen: screen, w: term}
			for i := range each {
				_, err := fmt.Fprintf(stream, "line %d-%d\n", w, i)
				assert.NoError(t, err)
				assert.NoError(t, screen.show([]string{fmt.Sprintf("area %d", i), "total"}))
			}
		})
	}
	wg.Wait()
	require.NoError(t, screen.show(nil))

	lines := strings.Split(strings.TrimSuffix(term.text(), "\n"), "\n")
	require.Len(t, lines, writers*each)
	for _, line := range lines {
		assert.Regexp(t, `^line \d+-\d+$`, line)
	}
}

// Only a terminal that can erase, with nothing reading a piped stdout, gets a
// screen: everything else keeps its writers and never sees a control
// character.
//
// Validates: R-6.6.40
func TestWithTerminalScreen_OnlyWhereItCanRedraw(t *testing.T) {
	t.Parallel()

	terminal := openFailingTerminal(t)
	reader, pipe, err := os.Pipe()
	require.NoError(t, err)
	t.Cleanup(func() {
		assert.NoError(t, reader.Close())
		assert.NoError(t, pipe.Close())
	})
	term := func(name string) func(string) string { return func(string) string { return name } }

	_, status := withTerminalScreen(&bytes.Buffer{}, terminal, term("xterm"))
	assert.NotNil(t, screenOf(status))
	assert.True(t, isWriterTTY(status), "the stream still counts as the terminal it is")

	out, status := withTerminalScreen(terminal, terminal, term("xterm"))
	assert.Same(t, screenOf(out), screenOf(status), "both streams share the one screen")

	_, status = withTerminalScreen(pipe, terminal, term("xterm"))
	assert.Nil(t, screenOf(status), "a piped stdout")
	for _, name := range []string{"", "dumb"} {
		_, status = withTerminalScreen(&bytes.Buffer{}, terminal, term(name))
		assert.Nil(t, screenOf(status), "TERM=%q", name)
	}
	_, status = withTerminalScreen(&bytes.Buffer{}, &bytes.Buffer{}, term("xterm"))
	assert.Nil(t, screenOf(status), "not a terminal")
}

// Validates: R-6.6.39
func TestDrawsUnderForegroundGroup_OnlyAnotherNamedGroupIsBackground(t *testing.T) {
	t.Parallel()

	assert.True(t, drawsUnderForegroundGroup(42, 42), "our own job")
	assert.False(t, drawsUnderForegroundGroup(7, 42), "the shell is in front")
	assert.True(t, drawsUnderForegroundGroup(0, 42), "a group the kernel cannot name")
}

// Validates: R-6.6.41
func TestPrintableName_EscapesWhatWouldMoveTheCursorOrMislead(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "Fotos/Åbo 東京 🎉.jpg", printableName("Fotos/Åbo 東京 🎉.jpg"))
	assert.Equal(t, `a\nb\x1b[2Jc`, printableName("a\nb\x1b[2Jc"))
	assert.Equal(t, `invoice\u202egpj.exe`, printableName("invoice\u202egpj.exe"))
}

// Validates: R-6.6.40
func TestFitPath_KeepsTheFileNameAndTheColumns(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "a.txt   ", fitPath("a.txt", 8))
	assert.Equal(t, "...long/name.txt", fitPath("some/very/long/name.txt", 16))
	for _, path := range []string{"東京/京都/大阪の写真.jpg", "e\u0301e\u0301e\u0301/long-enough-name.txt"} {
		for columns := range 30 {
			assert.Equal(t, columns, textWidth(fitPath(path, columns)), "%q in %d", path, columns)
		}
	}
	assert.Equal(t, "東", cutToWidth("東京", 3))
}
