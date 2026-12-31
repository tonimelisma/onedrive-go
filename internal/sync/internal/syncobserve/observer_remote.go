package syncobserve

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
	"github.com/tonimelisma/onedrive-go/internal/loglevel"
	"github.com/tonimelisma/onedrive-go/internal/retry"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
)

const maxDeltaPaginationGuard = 10000

// DeltaFetcher is the Graph delta read the remote observer pages through.
type DeltaFetcher interface {
	Delta(ctx context.Context, driveID driveid.ID, token string) (*graph.DeltaPage, error)
}

// RemoteObserver reads OneDrive's change list and hands on what it says of
// each item, as the store records it (itemConverter). It handles pagination and
// says when a position cannot be continued.
type RemoteObserver struct {
	fetcher             DeltaFetcher
	logger              *slog.Logger
	driveID             driveid.ID
	shortcutNamespaceID string
	protectedRoots      func() []syncshortcut.ProtectedRoot
	clock               syncdomain.SyncClock
}

// RemoteObserverInputs is everything a RemoteObserver works with, given once
// at construction: nothing is installed afterwards, so an observer is whole
// before any goroutine reads it.
type RemoteObserverInputs struct {
	Fetcher DeltaFetcher
	// DriveID must be normalized.
	DriveID driveid.ID
	Logger  *slog.Logger
	// Clock is the observer's time capability; nil is the real clock.
	Clock syncdomain.SyncClock
	// ShortcutNamespaceID and ProtectedRoots are the shortcut topology the
	// observer reports bindings against.
	ShortcutNamespaceID string
	ProtectedRoots      func() []syncshortcut.ProtectedRoot
}

// NewRemoteObserver creates a RemoteObserver from everything it works with.
func NewRemoteObserver(in *RemoteObserverInputs) *RemoteObserver {
	clock := in.Clock
	if clock == nil {
		clock = syncdomain.RealClock{}
	}

	return &RemoteObserver{
		fetcher:             in.Fetcher,
		logger:              in.Logger,
		driveID:             in.DriveID,
		shortcutNamespaceID: in.ShortcutNamespaceID,
		protectedRoots:      protectedRootsOrNone(in.ProtectedRoots),
		clock:               clock,
	}
}

// ChangeWindow is a change list read to its end.
type ChangeWindow struct {
	Items []syncdomain.ObservedItem
	// Position is where the change list goes on.
	Position string
	Topology syncshortcut.ShortcutTopologyBatch
	// Reported is how many items OneDrive reported besides the root. That, and
	// not how many Items there are, says whether the window was empty: a delete
	// of an item never synced here is no item, but the change list moved on.
	Reported int
}

// ChangeList reads what changed since position, or with none everything.
func (o *RemoteObserver) ChangeList(ctx context.Context, position string) (ChangeWindow, error) {
	o.logger.Debug("remote observer starting delta enumeration",
		slog.String("drive_id", o.driveID.String()),
		slog.Bool("has_token", position != ""),
	)

	converter := itemConverter{
		logger: o.logger, wholeDrive: true, bindings: syncshortcut.ProtectedRootByBinding(o.protectedRoots()),
	}
	windowItems := 0
	topology := syncshortcut.ShortcutTopologyBatch{
		NamespaceID: o.shortcutNamespaceID,
		Kind:        syncshortcut.ShortcutTopologyObservationIncremental,
	}
	if position == "" {
		topology.Kind = syncshortcut.ShortcutTopologyObservationComplete
	}
	token := position
	start := o.clock.Now()
	lastProgressLog := start

	loop := newDeltaLoopGuard()
	for page := range maxDeltaPaginationGuard {
		fetched, err := AskTwice(o.logger, token, func() (windowPage, error) { return o.fetchPage(ctx, token, page) })
		if err != nil {
			return ChangeWindow{}, err
		}
		pageRaw, pageItems, newToken, done := fetched.raw, fetched.items, fetched.next, fetched.done
		if page == 0 {
			// The window's own first request, with or without a saved token:
			// a next link back to it is a link back like any other.
			loop.asked(fetched.askedKey(token))
		}

		converter.add(pageRaw)
		windowItems += pageItems
		o.logger.Debug("fetched a page of the change list",
			slog.Int("page", page), slog.Int("items", pageItems), slog.Bool("last", done))

		// Periodic progress logging for long-running enumerations (100K+ item
		// drives can take minutes). Time-based (30s) rather than page-based to
		// produce evenly-spaced logs regardless of page size or API latency.
		if !done && o.clock.Now().Sub(lastProgressLog) >= 30*time.Second {
			o.logger.Info("remote observer delta enumeration in progress",
				slog.Int("pages_fetched", page+1),
				slog.Int("items_so_far", windowItems),
			)

			lastProgressLog = o.clock.Now()
		}

		if done {
			events := converter.finish()
			converter.addShortcuts(&topology)
			converter.logWindow("sorted the items of the change list", windowItems)
			o.finishWindow(ctx, page+1, len(events), windowItems, start)

			return ChangeWindow{Items: events, Position: newToken, Topology: topology, Reported: windowItems}, nil
		}

		if loopErr := loop.next(fetched.nextKey(), pageRaw); loopErr != nil {
			o.logger.Debug("OneDrive's change list loops", slog.Int("pages_fetched", page+1))

			return ChangeWindow{}, loopErr
		}
		token = newToken
	}

	return ChangeWindow{}, fmt.Errorf("read OneDrive changes: more than %d pages in one change list", maxDeltaPaginationGuard)
}

// finishWindow logs a change-list window read to its end.
func (o *RemoteObserver) finishWindow(ctx context.Context, pages, events, windowItems int, start time.Time) {
	// Info only when the poll found changes: an empty watch poll
	// every few minutes is not progress worth showing at --verbose.
	completedLevel := slog.LevelDebug
	if events > 0 {
		completedLevel = slog.LevelInfo
	}
	o.logger.Log(ctx, completedLevel, "remote observer completed delta enumeration",
		slog.Int("pages", pages),
		slog.Int("events", events),
		slog.Int("items", windowItems),
		slog.Duration("elapsed", o.clock.Now().Sub(start)),
	)
}

// AskTwice asks for a page of a change list, and once more when OneDrive refuses
// the position with a non-transient 4xx. A position refused twice is unusable
// (R-2.15.2): asking again at every poll never succeeds.
func AskTwice[T any](logger *slog.Logger, position string, ask func() (T, error)) (T, error) {
	answer, err := ask()
	if err == nil || position == "" || !isCursorRejection(err) {
		return answer, err
	}

	logger.Debug("OneDrive refused the change-list position; asking once more", slog.Any("error", err))
	answer, err = ask()
	if err == nil || !isCursorRejection(err) {
		return answer, err
	}

	return answer, syncdomain.NewCursorUnusableError("OneDrive refused the saved position twice", err)
}

// AskPosition asks OneDrive whether the change list goes on from a saved
// position, a drive's or a shared folder's: nil when it does, ErrDeltaExpired
// with its kind when OneDrive cannot go on from it, and any other error when there was
// no answer. A server error that outlasts the page's retries is an answer: the
// caller has just listed everything, so it is the position that OneDrive fails
// on. One that names a wait is none: OneDrive says when to ask again. The first page tells, since it is the one asked for by the position.
// What is on it is not used.
func (o *RemoteObserver) AskPosition(ctx context.Context, position string) error {
	_, err := AskTwice(o.logger, position, func() (windowPage, error) { return o.fetchPage(ctx, position, 0) })
	if errors.Is(err, graph.ErrServerError) && waitAskedFor(err) == 0 {
		return syncdomain.NewCursorUnusableError("OneDrive fails on the saved position", err)
	}

	return err
}

// windowPage is one page of a delta window as fetchPage hands it on: its
// items, how many are not the root, the token that continues the window (the
// next link, or the delta link when done), and the paths the graph client
// resolved the page's own request and its next link to.
type windowPage struct {
	raw      []graph.Item
	items    int
	next     string
	done     bool
	path     string
	nextPath string
}

// askedKey is the loop guard's key of the page's own request: the path the
// graph client asked at, else, from a fetcher that does not say, the token
// it was asked with ("" for none, which keys nothing).
func (p *windowPage) askedKey(token string) string {
	if p.path != "" {
		return p.path
	}

	return token
}

// nextKey is the loop guard's key of the page the next link leads to: the
// path it resolves to, else the link as it was spelled.
func (p *windowPage) nextKey() string {
	if p.nextPath != "" {
		return p.nextPath
	}

	return p.next
}

// isCursorRejection reports whether a delta fetch failed with a 4xx that
// says the request itself, the token, is bad: not sign-in (401), permission
// (403), timeout (408), expiry (410, handled as such), lock (423) or
// throttling (429).
func isCursorRejection(err error) bool {
	if errors.Is(err, syncdomain.ErrDeltaExpired) {
		return false
	}
	var graphErr *graph.GraphError
	if !errors.As(err, &graphErr) {
		return false
	}
	switch graphErr.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusRequestTimeout,
		http.StatusGone, http.StatusLocked, http.StatusTooManyRequests:
		return false
	default:
		return graphErr.StatusCode >= http.StatusBadRequest && graphErr.StatusCode < http.StatusInternalServerError
	}
}

// deltaLoopGuard notices a change list that leads back on itself: a next link
// to a page already asked for in this window, the window's first request
// included whether or not it carried a saved token, or a non-empty page whose
// item IDs repeat an earlier page exactly. Pages are keyed by the path the
// graph client resolves each request and link to (graph.DeltaPage.Path and
// NextPath), so two spellings of one link are one page. The check runs
// before the page is asked for again. Followed, such a list ran to the
// 10,000-page guard with every item buffered in memory (R-2.15.2).
type deltaLoopGuard struct {
	askedKeys map[string]struct{}
	pages     map[string]struct{}
}

func newDeltaLoopGuard() *deltaLoopGuard {
	return &deltaLoopGuard{askedKeys: map[string]struct{}{}, pages: map[string]struct{}{}}
}

// asked records the key of a page the window asked for; an empty key, a
// first request a fetcher did not describe, records nothing.
func (g *deltaLoopGuard) asked(key string) {
	if key != "" {
		g.askedKeys[key] = struct{}{}
	}
}

func (g *deltaLoopGuard) next(nextKey string, pageItems []graph.Item) *syncdomain.DeltaExpiredError {
	if _, seen := g.askedKeys[nextKey]; seen {
		return syncdomain.NewCursorUnusableError("a page links back to an earlier page", nil)
	}
	g.askedKeys[nextKey] = struct{}{}

	ids := make([]string, 0, len(pageItems))
	for i := range pageItems {
		if !pageItems[i].IsRoot {
			ids = append(ids, pageItems[i].ID)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	fingerprint := strings.Join(ids, "\x00")
	if _, seen := g.pages[fingerprint]; seen {
		return syncdomain.NewCursorUnusableError("a page repeats the items of an earlier page", nil)
	}
	g.pages[fingerprint] = struct{}{}

	return nil
}

// fetchPage fetches a single delta page. Returns done=true with the DeltaLink
// when the final page is reached, or done=false with NextLink for continued
// pagination.
func (o *RemoteObserver) fetchPage(
	ctx context.Context, token string, page int,
) (windowPage, error) {
	dp, err := o.fetchDeltaPageWithRetry(ctx, token, page)
	if err != nil {
		switch {
		case errors.Is(err, graph.ErrGone):
			return windowPage{}, syncdomain.NewDeltaExpiredError(ResyncKindOfGone(err), err)
		case errors.Is(err, graph.ErrDeltaTokenNotALink):
			// A saved token that is not a link cannot be continued; read as
			// no token it took a full enumeration for the changes since it.
			return windowPage{}, syncdomain.NewCursorUnusableError("the saved position is not a link", err)
		}

		return windowPage{}, fmt.Errorf("syncobserve: fetching delta page %d: %w", page, err)
	}

	items := 0

	for i := range dp.Items {
		if !dp.Items[i].IsRoot {
			items++
		}
	}

	if dp.DeltaLink != "" {
		return windowPage{raw: dp.Items, items: items, next: dp.DeltaLink, done: true, path: dp.Path}, nil
	}

	if dp.NextLink == "" {
		return windowPage{}, fmt.Errorf("syncobserve: delta page %d has neither NextLink nor DeltaLink", page)
	}

	return windowPage{raw: dp.Items, items: items, next: dp.NextLink, path: dp.Path, nextPath: dp.NextPath}, nil
}

// PollOutageLog reports a polling loop's failures once per outage instead of
// once per attempt. The first failure after a success is a Warn with the plain
// reason and the retry delay; later attempts in the same outage are Debug; the
// first success after an outage is one Notice, which the default console shows
// like the warning, so a terminal that saw the outage also sees it end. A loop
// owns its PollOutageLog and only that loop's goroutine touches it, so it needs
// no lock.
type PollOutageLog struct {
	failing bool
}

func (l *PollOutageLog) Failed(logger *slog.Logger, msg string, err error, delay time.Duration, attrs ...any) {
	fields := append([]any{
		slog.Any("error", err),
		slog.String("retry_in", humanunit.Duration(delay, humanunit.Wait)),
	}, attrs...)
	if l.failing {
		logger.Debug(msg, fields...)
		return
	}

	l.failing = true
	logger.Warn(msg, fields...)
}

func (l *PollOutageLog) Recovered(ctx context.Context, logger *slog.Logger, msg string) {
	if !l.failing {
		return
	}

	l.failing = false
	logger.Log(ctx, loglevel.Notice, msg)
}

// ---------------------------------------------------------------------------
// Pure helper functions
// ---------------------------------------------------------------------------

// classifyItemType determines the ItemType from graph.Item flags.
func classifyItemType(item *graph.Item) syncdomain.ItemType {
	switch {
	case item.IsRoot:
		return syncdomain.ItemTypeRoot
	case item.HoldsItems():
		return syncdomain.ItemTypeFolder
	default:
		return syncdomain.ItemTypeFile
	}
}

// deltaPageRetryAfterLimit bounds the Retry-After a page fetch waits out in
// place. A longer pause is the caller's: the watch asks nothing until it is over,
// a one-shot run ends and reports that OneDrive is limiting requests.
const deltaPageRetryAfterLimit = 2 * time.Minute

// fetchDeltaPageWithRetry fetches one delta page, retrying a transient server
// answer (a 5xx or a 429 with no long Retry-After, a dropped connection) a few
// times before the error surfaces. The sync client set dispatches once by
// design, since the engine owns retries for actions; a page of the change
// list is observation, not an action, and one 504 on page 2 of 32 must
// not fail a whole one-shot run (R-2.15.5).
func (o *RemoteObserver) fetchDeltaPageWithRetry(ctx context.Context, token string, page int) (*graph.DeltaPage, error) {
	policy := retry.DeltaPagePolicy()
	for attempt := 0; ; attempt++ {
		dp, err := o.fetcher.Delta(ctx, o.driveID, token)
		if err == nil {
			return dp, nil
		}
		wait, retryable := deltaPageRetryDelay(err, policy, attempt, o.clock)
		if !retryable || syncdomain.RunEnded(ctx, err) {
			return nil, fmt.Errorf("delta page %d: %w", page, err)
		}
		o.logger.Info("OneDrive did not answer a page of the change list; retrying",
			slog.Int("page", page),
			slog.Int("attempt", attempt+1),
			slog.Int("max_attempts", policy.MaxAttempts),
			slog.Duration("wait", wait.Round(time.Second)),
			slog.Any("error", err),
		)
		if sleepErr := o.clock.Sleep(ctx, wait); sleepErr != nil {
			return nil, fmt.Errorf("delta page %d (wait interrupted: %w): %w", page, sleepErr, err)
		}
	}
}

// deltaPageRetryDelay says whether a page fetch error is worth another try
// and how long to wait first: the Retry-After of a 429 or a 5xx when that is within
// deltaPageRetryAfterLimit, and the policy's backoff when there is none or the
// transport failed. Another 4xx and an expired cursor are not retried. A
// request that timed out is a transport failure like any other: whether the
// run is ending is the caller's question (RunEnded), never the error's.
func deltaPageRetryDelay(err error, policy retry.Policy, attempt int, jitter retry.JitterSource) (time.Duration, bool) {
	asked := waitAskedFor(err)
	if attempt+1 >= policy.MaxAttempts || asked > deltaPageRetryAfterLimit {
		return 0, false
	}
	if asked > 0 {
		return asked, true
	}
	if errors.Is(err, graph.ErrThrottled) || errors.Is(err, graph.ErrServerError) {
		return policy.Delay(attempt, jitter), true
	}
	var graphErr *graph.GraphError
	if errors.As(err, &graphErr) {
		return 0, false
	}
	var netErr net.Error
	if errors.As(err, &netErr) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) {
		return policy.Delay(attempt, jitter), true
	}

	return 0, false
}

// waitAskedFor is how long OneDrive asked to be left alone with the answer that err
// is, zero when it named no time.
func waitAskedFor(err error) time.Duration {
	var graphErr *graph.GraphError
	if !errors.As(err, &graphErr) {
		return 0
	}

	return graphErr.RetryAfter
}

// Graph's inner codes for the two resync flavors of a 410 (R-2.15.3).
const (
	graphCodeResyncApplyDifferences  = "resyncChangesApplyDifferences"
	graphCodeResyncUploadDifferences = "resyncChangesUploadDifferences"
)

// ResyncKindOfGone is the resync flavor a 410's inner code names, or
// syncdomain.ResyncKindUnknown when it names none.
func ResyncKindOfGone(err error) syncdomain.ResyncKind {
	var graphErr *graph.GraphError
	if !errors.As(err, &graphErr) {
		return syncdomain.ResyncKindUnknown
	}

	switch {
	case graphErr.HasCode(graphCodeResyncApplyDifferences):
		return syncdomain.ResyncKindApplyDifferences
	case graphErr.HasCode(graphCodeResyncUploadDifferences):
		return syncdomain.ResyncKindUploadDifferences
	default:
		return syncdomain.ResyncKindUnknown
	}
}
