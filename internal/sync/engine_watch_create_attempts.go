package sync

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// watchCreateAttempts is the watch loop's memory of the file creates it ran,
// so the loop can tell whether a poll of OneDrive began after every one of
// them ended (notePoll). The end of an attempt is the instant its completion
// is handled, which is never before the attempt really ended. The loop
// goroutine owns it.
type watchCreateAttempts struct {
	// inFlight are the dispatched creates, by action ID.
	inFlight map[int64]bool
	// failedAt is when the last create that did not succeed ended.
	failedAt time.Time
}

// dispatched notes ta when it is the create of a new file: an upload with no
// remote item to overwrite.
func (a *watchCreateAttempts) dispatched(ta *syncdomain.TrackedAction) {
	if ta == nil || ta.Action.Type != syncdomain.ActionUpload || syncexec.ShouldOverwriteKnownRemoteItem(&ta.Action) {
		return
	}
	if a.inFlight == nil {
		a.inFlight = make(map[int64]bool)
	}
	a.inFlight[ta.ID] = true
}

// completed notes the end, at now, of the create c completes.
func (a *watchCreateAttempts) completed(c *syncdomain.ActionCompletion, now time.Time) {
	if a.inFlight[c.ActionID] && !c.Success {
		a.failedAt = now
	}
	delete(a.inFlight, c.ActionID)
}

// notePoll is noteListing for a poll. One during which a create was still under
// way proves nothing: OneDrive may have made the item after it answered.
func (rt *watchRuntime) notePoll(startedAt time.Time) {
	attempts := &rt.loop.createAttempts
	if len(attempts.inFlight) == 0 && attempts.failedAt.Before(startedAt) {
		rt.noteListing(startedAt)
	}
}
