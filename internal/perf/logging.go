package perf

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/panicguard"
)

// Session is one command's performance session: its collector, the periodic
// updates, and the summary Complete writes.
type Session struct {
	name      string
	kind      string
	collector *Collector

	// mu guards logger, which SetLogger replaces while the updates read it.
	mu     sync.Mutex
	logger *slog.Logger
	// doneCh is closed when the periodic updates have ended, or at once for a
	// session without them.
	doneCh chan struct{}
	once   sync.Once
	// cancel ends the context NewSession returned, with a cause.
	cancel context.CancelCauseFunc
}

// NewSession starts a performance session for one command and returns the
// command's context, which carries the session's collector. With an interval
// it logs an update at every interval until that context ends: at Complete,
// or earlier when the caller's context ends, so a command that never reaches
// Complete leaves no updates running. A panic in those updates ends the
// command: it cancels the returned context with the panic as the cause, which
// the command returns and exits 1 with (R-6.3.10), and which the work it
// interrupts reads as a stop (panicguard.AsCancelCause).
func NewSession(
	ctx context.Context,
	logger *slog.Logger,
	kind string,
	name string,
	interval time.Duration,
	parent *Collector,
) (*Session, context.Context) {
	if logger == nil {
		logger = slog.Default()
	}

	ctx, cancel := context.WithCancelCause(ctx)
	collector := NewCollector(parent)
	session := &Session{
		name:      name,
		kind:      kind,
		collector: collector,
		logger:    logger,
		doneCh:    make(chan struct{}),
		cancel:    cancel,
	}

	if interval > 0 {
		go session.runPeriodic(ctx, interval)
	} else {
		close(session.doneCh)
	}

	return session, WithCollector(ctx, collector)
}

// Collector is the session's collector, nil for a nil session.
func (s *Session) Collector() *Collector {
	if s == nil {
		return nil
	}

	return s.collector
}

// SetLogger makes logger the one the updates and the summary go to, once the
// command's own logger exists. A nil logger is ignored.
func (s *Session) SetLogger(logger *slog.Logger) {
	if s == nil || logger == nil {
		return
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.logger = logger
}

// Complete ends the session once: it records err's result, releases the
// command's context, which ends the periodic updates, waits for them to end,
// and writes the summary. A later call does nothing.
func (s *Session) Complete(err error) {
	if s == nil {
		return
	}

	s.once.Do(func() {
		if s.collector != nil {
			s.collector.SetResult(resultForError(err))
		}
		// The command is over; release its context. A cause set earlier (a
		// panic in the updates) stays: the first cancel wins.
		s.cancel(nil)
		<-s.doneCh
		s.log("performance summary")
	})
}

// runPeriodic logs an update at every interval until ctx, the command's
// context, ends.
func (s *Session) runPeriodic(ctx context.Context, interval time.Duration) {
	defer close(s.doneCh)
	defer func() {
		if r := recover(); r != nil {
			s.cancel(panicguard.AsCancelCause(panicguard.Recovered(s.currentLogger(), "in the performance logger", r)))
		}
	}()

	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ticker.C:
			s.log("performance update")
		case <-ctx.Done():
			return
		}
	}
}

func (s *Session) log(message string) {
	if s == nil || s.collector == nil {
		return
	}

	snapshot := s.collector.Snapshot()
	logger := s.currentLogger()
	attrs := append([]slog.Attr{
		slog.String("perf_kind", s.kind),
		slog.String("perf_name", s.name),
	}, SnapshotAttrs(&snapshot)...)
	logger.Info(message, attrsToAny(attrs)...)
}

func (s *Session) currentLogger() *slog.Logger {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.logger == nil {
		return slog.Default()
	}

	return s.logger
}

// resultForError is the summary's result for the command's final error. A
// recovered panic is an error, also when it answers to context.Canceled as
// the cause of the cancel it made.
func resultForError(err error) string {
	switch {
	case err == nil:
		return "success"
	case !errors.Is(err, panicguard.ErrPanic) &&
		(errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return "canceled"
	default:
		return "error"
	}
}

// SnapshotAttrs are the log attributes of snapshot: its duration and result,
// and each counter above zero, under the names its JSON document gives them.
// Whoever reads the log and the document (`devtool bench` reads both) needs
// one set of names.
func SnapshotAttrs(snapshot *Snapshot) []slog.Attr {
	if snapshot == nil {
		return nil
	}

	fields := reflect.ValueOf(*snapshot)
	attrs := make([]slog.Attr, 0, fields.NumField())
	for i := range fields.NumField() {
		name, _, _ := strings.Cut(fields.Type().Field(i).Tag.Get("json"), ",")
		switch field := fields.Field(i); {
		case field.CanInt() && (field.Int() > 0 || name == durationName):
			attrs = append(attrs, slog.Int64(name, field.Int()))
		case field.Kind() == reflect.String && field.String() != "":
			attrs = append(attrs, slog.String(name, field.String()))
		}
	}

	return attrs
}

// durationName is the one number a snapshot always logs, zero included.
const durationName = "duration_ms"

func attrsToAny(attrs []slog.Attr) []any {
	out := make([]any, 0, len(attrs))
	for i := range attrs {
		out = append(out, attrs[i])
	}

	return out
}
