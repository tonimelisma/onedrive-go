package graph

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/tonimelisma/onedrive-go/internal/retry"
)

// Documented Graph quirk names. Each is a stable identifier: it is the
// QuirkRetryError.Quirk value and the QuirkLogKey field on the "retry
// exhausted" debug record, so tests and incident tooling can recognize a
// quirk without matching message wording.
const (
	QuirkDrivesTokenPropagation        = "drives-token-propagation"
	QuirkCopyDestinationTransient404   = "copy-destination-transient-404"
	QuirkFileCreateTransient404        = "file-create-transient-404"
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
	var zero T
	attempts := make([]QuirkRetryAttempt, 0, spec.policy.MaxAttempts)

	for attempt := 0; ; attempt++ {
		value, err := op()
		if err == nil {
			if attempt > 0 {
				c.logger.Debug("documented graph quirk passed",
					slog.String("quirk", spec.name),
					slog.Int("attempts", attempt+1),
				)
			}

			return value, nil
		}

		graphErr, retryable := spec.match(err)
		if !retryable {
			return zero, err
		}
		attempts = append(attempts, buildQuirkRetryAttempt(attempt+1, graphErr))

		if attempt+1 >= spec.policy.MaxAttempts {
			return zero, c.quirkRetryExhausted(spec.name, attempts, err)
		}

		backoff := spec.policy.Delay(attempt, c.retryJitter)
		attrs := []any{
			slog.String("quirk", spec.name),
			slog.Int("attempt", attempt+1),
			slog.Int("max_attempts", spec.policy.MaxAttempts),
			slog.Duration("backoff", backoff),
		}
		if graphErr != nil && graphErr.RequestID != "" {
			attrs = append(attrs, slog.String("request_id", graphErr.RequestID))
		}

		c.logger.Debug("retrying after documented graph quirk", attrs...)

		if sleepErr := retry.TimeSleep(ctx, backoff); sleepErr != nil {
			// The retry never left; the attempt before it got the quirk's answer.
			return zero, fmt.Errorf("graph: %s retry canceled: %w: %w", spec.name, errRequestNotSent, sleepErr)
		}
	}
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
	record := QuirkRetryAttempt{Attempt: attempt}
	if graphErr == nil {
		return record
	}

	record.StatusCode = graphErr.StatusCode
	record.GraphCode = graphErr.MostSpecificCode()
	record.RequestID = graphErr.RequestID
	record.AgsDiagnostic = graphErr.AgsDiagnostic

	return record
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

func isTransientRootChildrenError(err error) (*GraphError, bool) {
	return isTransientItemNotFoundError(err)
}

func isTransientDownloadMetadataError(err error) (*GraphError, bool) {
	return isTransientItemNotFoundError(err)
}

func isTransientSimpleUploadMtimeError(err error) (*GraphError, bool) {
	if graphErr, ok := isTransientItemNotFoundError(err); ok {
		return graphErr, true
	}

	// The PATCH right after the content write can race the server's own
	// post-upload processing and answer 409 resourceModified (MS-160); the
	// item is not in conflict with anything the client did.
	var conflictErr *GraphError
	if errors.As(err, &conflictErr) && conflictErr.StatusCode == http.StatusConflict &&
		conflictErr.HasCode("resourceModified") {
		return conflictErr, true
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

func isTransientFileCreateError(err error) (*GraphError, bool) {
	return isTransientItemNotFoundError(err)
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
