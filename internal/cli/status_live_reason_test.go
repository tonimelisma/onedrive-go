package cli

import (
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// A read-only window arrives as a 403 and a refusal of what OneDrive cannot
// do as a 5xx; status words both as the other commands do.
//
// Validates: R-6.7.35, R-6.8.28
func TestStatusLiveUnansweredReason_SaysWhatTheAnswerMeans(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		err  *graph.GraphError
		want string
	}{
		"read-only window": {
			&graph.GraphError{
				StatusCode: http.StatusForbidden, Code: "accessDenied", InnerCodes: []string{"serviceReadOnly"},
				Message: "Database Is Read Only", Err: graph.ErrForbidden,
			},
			"OneDrive is temporarily read-only",
		},
		"not supported": {
			&graph.GraphError{StatusCode: http.StatusNotImplemented, Message: "Not here.", Err: graph.ErrServerError},
			"OneDrive refused the request: Not here",
		},
		"server problem": {
			&graph.GraphError{StatusCode: http.StatusBadGateway, Message: "Bad gateway", Err: graph.ErrServerError},
			"OneDrive had a temporary server problem",
		},
		"refused": {
			&graph.GraphError{StatusCode: http.StatusForbidden, Message: "Not yours.", Err: graph.ErrForbidden},
			"OneDrive refused the request: Not yours",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, statusLiveUnansweredReason(t.Context(), t.Context(), tc.err))
		})
	}
}
