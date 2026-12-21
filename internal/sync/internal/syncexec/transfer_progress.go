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
	action *syncdomain.Action,
	execute func(context.Context, *syncdomain.Action) syncdomain.ActionOutcome,
) syncdomain.ActionOutcome {
	if e.progress == nil {
		return execute(ctx, action)
	}

	event := TransferProgress{Stage: TransferStarted, Type: action.Type, Path: action.Path, Total: PlannedTransferSize(action)}
	e.progress(event)

	event.Stage = TransferEnded
	// Deferred, so a transfer that panics ends too.
	defer func() { e.progress(event) }()

	outcome := execute(ctx, action)
	event.Succeeded = outcome.Success

	return outcome
}

// transferBytes is what tells the progress hook the bytes of action's
// transfer, nil when nobody asked.
func (e *Executor) transferBytes(action *syncdomain.Action) graph.ProgressFunc {
	if e.progress == nil {
		return nil
	}

	return func(done, total int64) {
		e.progress(TransferProgress{Stage: TransferMoved, Type: action.Type, Path: action.Path, Done: done, Total: total})
	}
}

// PlannedTransferSize is the size of the file an upload or download moves as
// the plan saw it, 0 when it is not known.
func PlannedTransferSize(action *syncdomain.Action) int64 {
	if action.View == nil {
		return 0
	}
	if action.Type == syncdomain.ActionUpload && action.View.Local != nil {
		return action.View.Local.Size
	}
	if action.Type == syncdomain.ActionDownload && action.View.Remote != nil {
		return action.View.Remote.Size
	}

	return 0
}
