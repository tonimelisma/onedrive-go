package cli

import (
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	// eraseDown clears everything from the cursor to the end of the screen;
	// cursorUp moves up one row.
	eraseDown = "\x1b[J"
	cursorUp  = "\x1b[1A"

	// defaultTerminalColumns and defaultTerminalRows stand for a terminal
	// that does not say its size.
	defaultTerminalColumns = 80
	defaultTerminalRows    = 24

	// progressLineInterval is how often a command's own progress line is
	// redrawn at most: bytes arrive thousands of times a second.
	progressLineInterval = 100 * time.Millisecond
)

// terminalScreen owns the one place on a terminal that is redrawn: a few
// progress lines below everything printed so far. Every write of the process
// to that terminal, stdout and stderr alike, goes through its streams, which
// take the area off, write, and put it back, all under one lock. Output that
// wrote around it would land inside the area and stay there in pieces.
type terminalScreen struct {
	status io.Writer
	size   func() (columns, rows int)
	// foreground is whether the process may draw: a job in the background
	// shares the terminal with a shell prompt, which redrawing would erase.
	foreground func() bool
	now        func() time.Time

	// mu guards the fields below and orders every write to the terminal,
	// which is why, unlike elsewhere, it is held across the write.
	mu sync.Mutex
	// area is what the bottom of the screen should show, and drawn the
	// width of each line of it that is on the screen now.
	area  []string
	drawn []int
	// lineOpen is set while the last write ended inside a line (a prompt):
	// drawing would cover it.
	lineOpen bool
	// lineShownAt is when showLine last drew.
	lineShownAt time.Time
}

// terminalStream is stdout or stderr on the screen's terminal.
type terminalStream struct {
	screen *terminalScreen
	w      io.Writer
}

// Fd is the descriptor under the stream, so it still counts as the terminal
// it is (isWriterTTY).
func (s *terminalStream) Fd() uintptr {
	if f, ok := s.w.(fdProvider); ok {
		return f.Fd()
	}

	return ^uintptr(0)
}

func (s *terminalStream) Write(p []byte) (int, error) {
	return s.screen.write(s.w, p)
}

// withTerminalScreen puts a screen behind the process's two streams when
// status is a terminal that can redraw, and returns the streams to use.
// Otherwise it returns them as they are and nothing is ever redrawn: a pipe,
// a file and the journal keep every byte, and TERM=dumb cannot erase.
//
// A piped stdout has no redrawn area either, though stderr is a terminal:
// what reads the pipe (tee, less, grep) usually writes to the same terminal,
// and the screen cannot see it do so.
func withTerminalScreen(output, status io.Writer, getenv func(string) string) (_, _ io.Writer) {
	statusFile, ok := status.(fdProvider)
	if !ok || !isWriterTTY(status) || isPipe(output) {
		return output, status
	}
	if term := getenv("TERM"); term == "" || term == "dumb" {
		return output, status
	}

	screen := newTerminalScreen(status, int(statusFile.Fd()))
	if isWriterTTY(output) {
		output = &terminalStream{screen: screen, w: output}
	}

	return output, &terminalStream{screen: screen, w: status}
}

func newTerminalScreen(status io.Writer, fd int) *terminalScreen {
	return &terminalScreen{
		status:     status,
		size:       func() (int, int) { return terminalSize(fd) },
		foreground: func() bool { return inForeground(fd) },
		now:        time.Now,
	}
}

// screenOf is the screen behind w, nil when w is not a redrawable terminal.
func screenOf(w io.Writer) *terminalScreen {
	if stream, ok := w.(*terminalStream); ok {
		return stream.screen
	}

	return nil
}

// isPipe reports whether w is a pipe or a socket: something another process
// reads.
func isPipe(w io.Writer) bool {
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	info, err := f.Stat()

	return err == nil && info.Mode()&(os.ModeNamedPipe|os.ModeSocket) != 0
}

func terminalSize(fd int) (columns, rows int) {
	size, err := unix.IoctlGetWinsize(fd, unix.TIOCGWINSZ)
	if err != nil || size.Col == 0 || size.Row == 0 {
		return defaultTerminalColumns, defaultTerminalRows
	}

	return int(size.Col), int(size.Row)
}

// inForeground reports whether the process is in the terminal's foreground
// job. A terminal that does not say counts as yes.
func inForeground(fd int) bool {
	group, err := unix.IoctlGetInt(fd, unix.TIOCGPGRP)

	return err != nil || drawsUnderForegroundGroup(group, unix.Getpgrp())
}

// drawsUnderForegroundGroup reads the terminal's answer for the process group
// own. Linux answers 0 when the foreground group is not one this process can
// name: there is none, or it is in another PID namespace (a container run
// from a shell outside it). That does not say the process is in the
// background.
func drawsUnderForegroundGroup(foreground, own int) bool {
	return foreground == 0 || foreground == own
}

// write writes p to w with the area taken off first and put back after.
func (s *terminalScreen) write(w io.Writer, p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	eraseErr := s.flush(s.takeOff())
	n, err := w.Write(p)
	if n > 0 {
		s.lineOpen = p[n-1] != '\n'
	}
	if err != nil {
		return n, err //nolint:wrapcheck // a stream passes its writer's error on
	}
	if eraseErr != nil {
		// The text is written, so its writer has not failed; the next draw
		// or line meets the same terminal and says so.
		return n, nil
	}
	// As above: redrawing is not part of the write.
	_ = s.flush(s.putBack()) //nolint:errcheck // see the comment

	return n, nil
}

// show makes lines the area, each cut to the terminal's width, and returns
// the write's error. No lines takes the area off.
func (s *terminalScreen) show(lines []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.showLocked(lines)
}

// showLine shows one line, at most once every progressLineInterval: a line
// that comes sooner is dropped, for the next one to replace.
func (s *terminalScreen) showLine(line string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now()
	if len(s.area) > 0 && now.Sub(s.lineShownAt) < progressLineInterval {
		return nil
	}
	s.lineShownAt = now

	return s.showLocked([]string{line})
}

func (s *terminalScreen) showLocked(lines []string) error {
	if len(lines) == 0 && len(s.drawn) == 0 {
		s.area = nil
		return nil
	}
	erase := s.takeOff()
	s.area = lines

	return s.flush(erase + s.putBack())
}

// takeOff returns what erases the drawn area and leaves the cursor at the
// start of its first row. A line wraps when the terminal became narrower
// after it was drawn, so its rows are counted at the width of now.
func (s *terminalScreen) takeOff() string {
	if len(s.drawn) == 0 {
		return ""
	}
	drawn := s.drawn
	s.drawn = nil
	if !s.foreground() {
		// The shell has printed below the area since; leave it be.
		return "\n"
	}

	columns, _ := s.size()
	rows := 0
	for _, width := range drawn {
		rows += max(1, (width+columns-1)/columns)
	}

	return "\r" + strings.Repeat(cursorUp, rows-1) + eraseDown
}

// putBack returns what draws the area at the cursor and leaves the cursor at
// the end of its last line.
func (s *terminalScreen) putBack() string {
	if len(s.area) == 0 || s.lineOpen || !s.foreground() {
		return ""
	}

	columns, rows := s.size()
	// One row stays for the line above the area, and one column free: a
	// terminal wraps after filling the last one.
	lines := s.area[max(0, len(s.area)-max(1, rows-1)):]
	cut := make([]string, len(lines))
	for i, line := range lines {
		cut[i] = cutToWidth(line, max(1, columns-1))
		s.drawn = append(s.drawn, textWidth(cut[i]))
	}

	return strings.Join(cut, "\n")
}

func (s *terminalScreen) flush(text string) error {
	if text == "" {
		return nil
	}
	if _, err := io.WriteString(s.status, text); err != nil {
		return fmt.Errorf("write progress: %w", err)
	}

	return nil
}
