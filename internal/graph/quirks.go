package graph

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/retry"
)

// Documented Graph quirk names. Each is a stable identifier: it is the
// QuirkRetryError.Quirk value and the QuirkLogKey field on the "retry
// exhausted" debug record, so tests and incident tooling can recognize a
// quirk without matching message wording.
const (
	QuirkDrivesTokenPropagation        = "drives-token-propagation"
	QuirkCopyDestinationTransient404   = "copy-destination-transient-404"
	QuirkCreateInNewFolder             = "create-in-new-folder"
	QuirkSimpleUploadMtimeTransient404 = "simple-upload-mtime-transient-404"
	QuirkDownloadMetadataTransient404  = "download-metadata-transient-404"
	QuirkRootChildrenTransient404      = "root-children-transient-404"
)

// QuirkLogKey is the structured log field naming the quirk whose bounded
// retry budget ran out. It appears only on the exhaustion record, never on
// the per-attempt retry records.
const QuirkLogKey = "graph_quirk"

type documentedGraphQuirkSpec struct {
	name   string
	policy retry.Policy
	match  func(error) (*GraphError, bool)
}

// doDocumentedGraphQuirkRetry runs op, and runs it again while it fails with
// the answer spec.match recognizes, up to spec.policy.MaxAttempts attempts in
// all (at least one). Any other failure is returned at once; the last matched failure
// is returned as a *QuirkRetryError carrying every attempt's evidence.
func doDocumentedGraphQuirkRetry[T any](ctx context.Context, c *Client, spec documentedGraphQuirkSpec, op func() (T, error)) (T, error) {
	var attempts []QuirkRetryAttempt
	exhausted := false
	value, err := retry.Repeat(ctx, spec.policy, c.retryJitter,
		func(ctx context.Context, wait time.Duration) error {
			last := attempts[len(attempts)-1]
			c.logger.Debug("retrying after documented graph quirk",
				slog.String("quirk", spec.name),
				slog.Int("attempt", last.Attempt),
				slog.Int("max_attempts", spec.policy.MaxAttempts),
				slog.Duration("backoff", wait),
				slog.String("request_id", last.RequestID),
			)
			if sleepErr := retry.TimeSleep(ctx, wait); sleepErr != nil {
				// The retry never left; the attempt before it got the quirk's answer.
				return fmt.Errorf("graph: %s retry canceled: %w: %w", spec.name, errRequestNotSent, sleepErr)
			}

			return nil
		},
		func(failure retry.Failure) bool {
			graphErr, matched := spec.match(failure.Err)
			if matched {
				attempts = append(attempts, buildQuirkRetryAttempt(failure.Attempt, graphErr))
			}
			exhausted = matched && failure.Attempt >= spec.policy.MaxAttempts

			return matched
		}, op)
	if exhausted {
		return value, c.quirkRetryExhausted(spec.name, attempts, err)
	}
	if err == nil && len(attempts) > 0 {
		c.logger.Debug("documented graph quirk passed",
			slog.String("quirk", spec.name),
			slog.Int("attempts", len(attempts)+1),
		)
	}

	return value, err //nolint:wrapcheck // Repeat hands back the error of the function it ran
}

// quirkRetryExhausted wraps the last matched failure of an exhausted quirk
// retry. Debug only: the error is returned and reported once by the caller
// (it unwraps to the underlying not-found or server error). The retry evidence
// stays in this record and on QuirkRetryError for --debug and live-test
// incident capture.
func (c *Client) quirkRetryExhausted(quirk string, attempts []QuirkRetryAttempt, err error) *QuirkRetryError {
	quirkErr := &QuirkRetryError{
		Quirk:    quirk,
		Attempts: attempts,
		Err:      err,
	}

	c.logger.Debug("graph quirk retry exhausted",
		slog.String(QuirkLogKey, quirkErr.Quirk),
		slog.Int("graph_quirk_attempt_count", len(quirkErr.Attempts)),
		slog.Any("graph_quirk_attempts", quirkErr.Attempts),
		slog.Any("error", err),
	)

	return quirkErr
}

func buildQuirkRetryAttempt(attempt int, graphErr *GraphError) QuirkRetryAttempt {
	return QuirkRetryAttempt{
		Attempt:       attempt,
		StatusCode:    graphErr.StatusCode,
		GraphCode:     graphErr.MostSpecificCode(),
		RequestID:     graphErr.RequestID,
		AgsDiagnostic: graphErr.AgsDiagnostic,
	}
}

func isTransientDrivesDiscoveryError(err error) (*GraphError, bool) {
	if !errors.Is(err, ErrForbidden) {
		return nil, false
	}

	var graphErr *GraphError
	if !errors.As(err, &graphErr) || graphErr.StatusCode != http.StatusForbidden || !graphErr.HasCode("accessDenied") {
		return nil, false
	}

	// A backend read-only window also surfaces as accessDenied, with
	// serviceReadOnly as the inner code. It is not token-propagation lag: it
	// lasts for as long as the service says so, so spending the whole retry
	// budget on it only delays a failure that was already decided. Observed
	// running for hours (LI-20260823-01).
	if graphErr.HasCode(graphCodeServiceReadOnly) {
		return nil, false
	}

	return graphErr, true
}

func isExactRootChildrenCollectionPath(path string) bool {
	collectionPath, _, _ := strings.Cut(path, "?")
	segments := strings.Split(strings.Trim(collectionPath, "/"), "/")

	return len(segments) == 5 &&
		segments[0] == "drives" &&
		segments[1] != "" &&
		segments[2] == "items" &&
		segments[3] == "root" &&
		segments[4] == "children"
}

// isUnsettledItemError reports whether OneDrive answered that an item is not there
// (404 itemNotFound) or that it has changed (409 resourceModified). It answers so for
// a while about an item just made or written, which it is still working on: a new
// folder that a child goes into, a file whose time is set after its content (MS-160).
// Both refuse the request, and neither is about anything the client did.
func isUnsettledItemError(err error) (*GraphError, bool) {
	if graphErr, ok := isTransientItemNotFoundError(err); ok {
		return graphErr, true
	}

	var graphErr *GraphError
	if !errors.As(err, &graphErr) || graphErr.StatusCode != http.StatusConflict || !graphErr.HasCode("resourceModified") {
		return nil, false
	}

	return graphErr, true
}

func isTransientSimpleUploadMtimeError(err error) (*GraphError, bool) {
	// Not found by the read after the change is the same lag as not found by
	// the change.
	var unread *ChangeNotReadBackError
	if errors.As(err, &unread) {
		err = unread.Answer
	}
	if graphErr, ok := isUnsettledItemError(err); ok {
		return graphErr, true
	}

	if !errors.Is(err, ErrServerError) {
		return nil, false
	}

	var graphErr *GraphError
	if !errors.As(err, &graphErr) {
		return nil, false
	}

	switch graphErr.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return graphErr, true
	default:
		return nil, false
	}
}

func isTransientCopyDestinationError(err error) (*GraphError, bool) {
	if !errors.Is(err, ErrNotFound) {
		return nil, false
	}

	var graphErr *GraphError
	if !errors.As(err, &graphErr) || graphErr.StatusCode != http.StatusNotFound {
		return nil, false
	}

	if !strings.Contains(strings.ToLower(graphErr.Message), "destination location") {
		return nil, false
	}

	return graphErr, true
}

func isTransientItemNotFoundError(err error) (*GraphError, bool) {
	if !errors.Is(err, ErrNotFound) {
		return nil, false
	}

	var graphErr *GraphError
	if !errors.As(err, &graphErr) || graphErr.StatusCode != http.StatusNotFound || !graphErr.HasCode("itemNotFound") {
		return nil, false
	}

	return graphErr, true
}
