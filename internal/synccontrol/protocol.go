// Package synccontrol owns the JSON-over-HTTP Unix-socket protocol shared by
// the CLI client and the multisync owner. It deliberately does not own socket
// lifecycle, transport, or sync-store mutation.
package synccontrol

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/perf"
)

const (
	HTTPBaseURL = "http://unix"

	PathStatus      = "/v1/status"
	PathReload      = "/v1/reload"
	PathStop        = "/v1/stop"
	PathPerfStatus  = "/v1/perf"
	PathPerfCapture = "/v1/perf/capture"
	// PathConfirmDeletes confirms one drive's held deletes to a running
	// watch (ConfirmDeletesRequest).
	PathConfirmDeletes = "/v1/confirm-deletes"
)

type OwnerMode string

const (
	OwnerModeOneShot OwnerMode = "oneshot"
	OwnerModeWatch   OwnerMode = "watch"
)

// The owner's bounded waits. They are part of the protocol because a client
// derives its own timeout from them: a client that gave up first would never
// hear the owner's answer (ErrorBusy, StatusReloadInProgress) and would have
// to guess what happened.
const (
	// LoopAcceptTimeout is how long the watch owner waits for its control
	// loop to take a command. A command the loop does not take in time is
	// answered ErrorBusy (HTTP 503) and changed nothing.
	LoopAcceptTimeout = 5 * time.Second
	// ReloadAnswerTimeout is how long the watch owner waits for a reload its
	// loop took to finish. Past it the answer is StatusReloadInProgress (HTTP
	// 202): the reload carries on and applies the change.
	ReloadAnswerTimeout = 60 * time.Second
	// ReplyWriteTimeout bounds writing one answer once it is ready.
	ReplyWriteTimeout = 5 * time.Second
	// ConfirmTakeTimeout is how long the watch owner waits for the drive's
	// own sync loop to take a confirmation of held deletes, after its control
	// loop took the request. A confirmation the drive's loop did not take in
	// time is answered ErrorBusy and confirmed nothing.
	ConfirmTakeTimeout = 5 * time.Second
)

type Status string

const (
	StatusError    Status = "error"
	StatusReloaded Status = "reloaded"
	// StatusReloadInProgress means the watch owner took the reload but had
	// not finished applying it when its answer was due (HTTP 202). The reload
	// still runs to the end; a failure is logged by the owner.
	StatusReloadInProgress Status = "reload_in_progress"
	StatusStopping         Status = "stopping"
	// StatusDeletesConfirmed means the drive's running sync took the
	// confirmation: its next pass applies exactly the confirmed held set.
	StatusDeletesConfirmed Status = "deletes_confirmed"
)

type ErrorCode string

const (
	ErrorInvalidRequest        ErrorCode = "invalid_request"
	ErrorForegroundSyncRunning ErrorCode = "foreground_sync_running"
	ErrorInternal              ErrorCode = "internal_error"
	ErrorCaptureUnavailable    ErrorCode = "capture_unavailable"
	ErrorCaptureInProgress     ErrorCode = "capture_in_progress"
	// ErrorReloadFailed means the watch owner could not apply the config on
	// disk and kept running with its previous settings.
	ErrorReloadFailed ErrorCode = "reload_failed"
	// ErrorBusy means the watch owner's control loop did not take the
	// command within LoopAcceptTimeout (HTTP 503). Nothing was changed.
	ErrorBusy ErrorCode = "busy"
	// ErrorHeldDeletesChanged means a confirmation named a held set other
	// than the one the drive holds now (HTTP 409). Nothing was confirmed.
	ErrorHeldDeletesChanged ErrorCode = "held_deletes_changed"
	// ErrorNoHeldDeletes means the drive holds no deletes (HTTP 409).
	ErrorNoHeldDeletes ErrorCode = "no_held_deletes"
	// ErrorUnknownDrive means the running watch does not sync the drive a
	// request named (HTTP 404).
	ErrorUnknownDrive ErrorCode = "unknown_drive"
)

// ConfirmDeletesRequest confirms the held deletes of one drive the running
// watch syncs. Count and Token name the held set the user was shown
// (syncdomain.HeldDeleteConfirmation); the watch applies the confirmation
// only while that drive still holds exactly that set.
type ConfirmDeletesRequest struct {
	Drive string `json:"drive"`
	Count int    `json:"count"`
	Token string `json:"token"`
}

type StatusResponse struct {
	OwnerMode OwnerMode `json:"owner_mode"`
	Mounts    []string  `json:"mounts"`
	// StartFailures names each mount that should sync and did not start, by mount ID.
	StartFailures map[string]StartFailure `json:"start_failures,omitempty"`
}

// StartFailure is why a mount did not start and what to do about it, in the words of
// the sync that judged the failure. Detail is the error itself, which can name a drive by
// its ID.
type StartFailure struct {
	Cause  string `json:"cause"`
	Action string `json:"action,omitempty"`
	Detail string `json:"detail,omitempty"`
}

type MutationResponse struct {
	Status  Status    `json:"status"`
	Code    ErrorCode `json:"code,omitempty"`
	Message string    `json:"message,omitempty"`
}

type PerfStatusResponse struct {
	OwnerMode OwnerMode                `json:"owner_mode"`
	Aggregate perf.Snapshot            `json:"aggregate"`
	Mounts    map[string]perf.Snapshot `json:"mounts,omitempty"`
}

// PerfCaptureRequest asks the sync owner for a capture bundle. OutputDir must
// reach the owner as an absolute path: the owner is a different process,
// usually started in another directory, so a relative path would land wherever
// the daemon happens to run instead of where the user typed it.
type PerfCaptureRequest struct {
	DurationMS int64  `json:"duration_ms"`
	OutputDir  string `json:"output_dir,omitempty"`
	Trace      bool   `json:"trace,omitempty"`
	FullDetail bool   `json:"full_detail,omitempty"`
}

// MarshalJSON encodes the request with OutputDir resolved against the
// encoding process's working directory. Encoding happens in the client that
// sends the request, so this is where a relative --output still means what
// the user meant; the owner rejects any relative path that gets past it.
func (r PerfCaptureRequest) MarshalJSON() ([]byte, error) {
	type wireRequest PerfCaptureRequest

	wire := wireRequest(r)
	if wire.OutputDir != "" && !filepath.IsAbs(wire.OutputDir) {
		absolute, err := filepath.Abs(wire.OutputDir)
		if err != nil {
			return nil, fmt.Errorf("resolve capture output directory %s: %w", wire.OutputDir, err)
		}
		wire.OutputDir = absolute
	}

	encoded, err := json.Marshal(wire)
	if err != nil {
		return nil, fmt.Errorf("encode perf capture request: %w", err)
	}

	return encoded, nil
}

type PerfCaptureResponse struct {
	OwnerMode OwnerMode          `json:"owner_mode"`
	Result    perf.CaptureResult `json:"result"`
}
