package sync

import (
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// ProgressKind names one kind of live progress event.
type ProgressKind int

const (
	// ProgressCheckingRemote, ProgressCheckingLocal and ProgressPlanning are
	// the steps of a pass before its first transfer: a one-shot pass and a
	// watch's first one. A watch's later passes do not announce them.
	ProgressCheckingRemote ProgressKind = iota + 1
	ProgressCheckingLocal
	ProgressPlanning
	// ProgressPlanned says what a new plan transfers. It replaces the plan
	// before it.
	ProgressPlanned
	// ProgressTransferStarted, ProgressTransferMoved and
	// ProgressTransferEnded follow one upload or download. Every start has
	// one end, whatever ended the transfer.
	ProgressTransferStarted
	ProgressTransferMoved
	ProgressTransferEnded
)

// Progress is one live event of a running sync, for showing what it is doing
// now. It is display only: what a run did is its activity and its report.
type Progress struct {
	Kind ProgressKind

	// Transfer fields. Activity is ActivityUpload or ActivityDownload, Done
	// the file's bytes moved so far (it goes back when a part is sent or
	// fetched again) and Total its size, 0 when it is not known.
	Activity  ActivityKind
	Path      string
	Done      int64
	Total     int64
	Succeeded bool

	// Planned fields.
	Uploads       int
	UploadBytes   int64
	Downloads     int
	DownloadBytes int64
}

// SetProgressHook registers a callback for live progress. It is called from
// the engine's loop and from every transfer worker, for each buffer moved, so
// it must be quick and safe for concurrent use.
func (e *Engine) SetProgressHook(hook func(Progress)) {
	e.progressHook = hook
}

func (e *Engine) emitProgress(p Progress) {
	if e.progressHook != nil {
		e.progressHook(p)
	}
}

// emitTransferProgress passes an executor's transfer event on.
func (e *Engine) emitTransferProgress(t syncexec.TransferProgress) {
	if e.progressHook == nil {
		return
	}

	kind := ProgressTransferMoved
	switch t.Stage {
	case syncexec.TransferStarted:
		kind = ProgressTransferStarted
	case syncexec.TransferMoved:
	case syncexec.TransferEnded:
		kind = ProgressTransferEnded
	}
	activity := ActivityDownload
	if t.Type == syncdomain.ActionUpload {
		activity = ActivityUpload
	}

	e.progressHook(Progress{
		Kind: kind, Activity: activity, Path: t.Path, Done: t.Done, Total: t.Total, Succeeded: t.Succeeded,
	})
}

// progress publishes a live progress event of the run.
func (d runtimeDeps) progress(p Progress) {
	if d.progressFeed != nil {
		d.progressFeed(p)
	}
}

// plannedProgress is what plan transfers.
func plannedProgress(plan *syncdomain.ActionPlan) Progress {
	p := Progress{Kind: ProgressPlanned}
	for i := range plan.Actions {
		action := &plan.Actions[i]
		//nolint:exhaustive // Only the two transfers have bytes to follow.
		switch action.Type {
		case syncdomain.ActionUpload:
			p.Uploads++
			p.UploadBytes += syncexec.PlannedTransferSize(action)
		case syncdomain.ActionDownload:
			p.Downloads++
			p.DownloadBytes += syncexec.PlannedTransferSize(action)
		}
	}

	return p
}
