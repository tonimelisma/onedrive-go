package graph

import (
	"io"
	"sync"
)

// fragmentProgress reports one upload fragment's bytes as its request body is
// read, so a file smaller than a fragment does not stand at nothing until it
// is done. A nil fragmentProgress reports nothing.
type fragmentProgress struct {
	report ProgressFunc
	offset int64
	total  int64

	// mu guards current and orders reports: an abandoned attempt's body can
	// still be read on its transport's goroutine beside the next attempt's.
	mu      sync.Mutex
	current *fragmentBody
}

func newFragmentProgress(report ProgressFunc, offset, total int64) *fragmentProgress {
	if report == nil {
		return nil
	}

	return &fragmentProgress{report: report, offset: offset, total: total}
}

// body wraps one attempt's body, which becomes the only one that reports. An
// attempt after the first says at once that the fragment starts over.
func (p *fragmentProgress) body(r io.Reader) io.Reader {
	if p == nil {
		return r
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	if p.current != nil {
		p.report(p.offset, p.total)
	}
	p.current = &fragmentBody{inner: r, progress: p}

	return p.current
}

// stop ends the reporting: nothing is reported once it has returned.
func (p *fragmentProgress) stop() {
	if p == nil {
		return
	}

	p.mu.Lock()
	defer p.mu.Unlock()

	p.report = func(int64, int64) {}
}

type fragmentBody struct {
	inner    io.Reader
	progress *fragmentProgress
	sent     int64
}

func (b *fragmentBody) Read(buf []byte) (int, error) {
	n, err := b.inner.Read(buf)
	if n > 0 {
		b.progress.mu.Lock()
		b.sent += int64(n)
		if b.progress.current == b {
			b.progress.report(b.progress.offset+b.sent, b.progress.total)
		}
		b.progress.mu.Unlock()
	}

	return n, err //nolint:wrapcheck // the transport reads the body's own error
}
