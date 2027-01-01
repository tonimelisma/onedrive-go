package syncexec

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
)

// Validates: R-2.8.10, R-6.6.17
//
//stress:repeat
func TestWorkerPool_SendResultCountsAStepALiveCheckSuperseded(t *testing.T) {
	t.Parallel()

	collector := perf.NewCollector(nil)
	pool := NewWorkerPool(WorkerPoolInputs{Logger: syncfixture.TestLogger(t), CompletionBuffer: 3, Perf: collector})

	for _, ended := range []Outcome{
		{Err: stalePreconditionError("upload source changed")},
		{Err: stalePreconditionError("remote source changed")},
		{Err: graph.ErrForbidden},
	} {
		pool.sendResult(t.Context(), &StepWork{Step: UploadForTest(0), Path: "a.txt"}, &ended, ended.Err)
		<-pool.Completions()
	}

	assert.Equal(t, 2, collector.Snapshot().SupersededLivePreconditionCount, "a failure is no superseded step")
}
