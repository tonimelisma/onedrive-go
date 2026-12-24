package syncexec

import (
	"context"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// TransferStage is where a transfer is in its life.
type TransferStage int

const (
	// TransferStarted is the first event of a transfer: its checks run and
	// its bytes follow.
	TransferStarted TransferStage = iota + 1
	// TransferMoved carries how many of the file's bytes have moved so far.
	TransferMoved
	// TransferEnded is the last event of a transfer, whatever ended it: a
	// success, a failure, a cancellation or a panic.
	TransferEnded
)

// TransferProgress is one event of a running upload or download. Every
// TransferStarted is followed by one TransferEnded of the same path.
type TransferProgress struct {
	Stage TransferStage
	Type  syncdomain.ActionType // ActionUpload or ActionDownload
	Path  string
	// Done is the file's bytes moved so far; it goes back when a part of the
	// file is sent or fetched again. Total is the file's size, 0 when it is
	// not known.
	Done  int64
	Total int64
	// Succeeded is set on the TransferEnded of a transfer that worked.
	Succeeded bool
}

// executeTransfer runs one upload or download between its TransferStarted and
// TransferEnded events.
func (e *Executor) executeTransfer(
	ctx context.Context,
	work *StepWork,
	execute func(context.Context, *StepWork) syncdomain.ActionOutcome,
) syncdomain.ActionOutcome {
	if e.progress == nil {
		return execute(ctx, work)
	}

	event := TransferProgress{Stage: TransferStarted, Type: work.Type, Path: work.Path, Total: PlannedTransferSize(work)}
	e.progress(event)

	event.Stage = TransferEnded
	// Deferred, so a transfer that panics ends too.
	defer func() { e.progress(event) }()

	outcome := execute(ctx, work)
	event.Succeeded = outcome.Success

	return outcome
}

// transferBytes is what tells the progress hook the bytes of action's
// transfer, nil when nobody asked.
func (e *Executor) transferBytes(work *StepWork) graph.ProgressFunc {
	if e.progress == nil {
		return nil
	}

	return func(done, total int64) {
		e.progress(TransferProgress{Stage: TransferMoved, Type: work.Type, Path: work.Path, Done: done, Total: total})
	}
}

// PlannedTransferSize is the size of the file an upload or download moves as
// the plan saw it, 0 when it is not known.
func PlannedTransferSize(work *StepWork) int64 {
	if work.Type == syncdomain.ActionUpload {
		return work.here().Facts.Size
	}
	if work.Type == syncdomain.ActionDownload {
		return work.there().Facts.Size
	}

	return 0
}
