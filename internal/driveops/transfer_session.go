package driveops

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// ErrUploadSessionInvalidated reports a resumable upload whose server
// session vanished before its expiry while the item does not hold the bytes
// being uploaded. Live probe L-02 showed what that means: a session opened
// on an item that another writer then changed answers its next fragment
// with 404 "The upload session was not found". Restarting the upload would
// silently overwrite the other writer's change, so the caller re-observes
// the item instead (sync replans; put reports it).
var ErrUploadSessionInvalidated = errors.New("the file changed on OneDrive while it was being uploaded")

// upload is one upload of a local file, a create or an overwrite.
type upload struct {
	target    uploadTarget
	localPath string
	// recordPath is localPath made absolute when the upload starts: two
	// folders' files can be given by one relative path. recordKey is the key
	// of the upload's session record, once the item is known.
	recordPath string
	recordKey  string
	opts       UploadOpts
	content    io.ReaderAt
	// sent describes the content for verification and adoption.
	sent uploadedContent
	// createdItem is the empty item this create made (ID and creation eTag),
	// once known.
	createdItem *graph.Item
}

// placeholderRemovalTimeout bounds the best-effort removal of the empty item a
// failed create left (removePlaceholder): every read and conditional delete of
// RemoveEmptyItem together. The cancel of a dropped session is a different
// request, bounded by graph.SessionCancelTimeout.
const placeholderRemovalTimeout = 10 * time.Second

// persistedSessionUpload uploads through a recorded, resumable session.
//
//   - A record for different content is canceled on the server before it is
//     dropped: leaked sessions hold quota and, on Business, block a new
//     session for the same item.
//   - The record of an upload of the file to another place is not this
//     upload's: it is neither resumed nor dropped, since that upload may
//     still be running.
//   - A resume whose session is gone, and a final fragment that failed, look
//     the item up first: when it already holds these bytes the upload
//     committed and is adopted, instead of uploading the whole file again,
//     possibly forever for a file whose commit outlasts the response timeout.
//     A lookup that fails leaves the outcome unknown: the record
//     stays, and the error carries the lookup's failure only
//     (uploadOutcomeUnknownError).
//   - A session that is gone before its expiry while the item holds other
//     bytes was invalidated by a concurrent change (L-02):
//     ErrUploadSessionInvalidated, never a blind restart.
func (tm *TransferManager) persistedSessionUpload(ctx context.Context, up *upload) (*graph.Item, error) {
	recordPath, err := filepath.Abs(up.localPath)
	if err != nil {
		return nil, fmt.Errorf("resolve %s: %w", up.localPath, err)
	}
	up.recordPath = recordPath
	up.recordKey = recordKey(recordPath, up.target.itemID)

	item, err := tm.persistedSessionUploadOnce(ctx, up)
	var created *graph.CreatedItemError
	if err != nil && up.createdItem != nil && !errors.As(err, &created) {
		// Failures after this upload created its item name that item, so the
		// caller looks the outcome up by ID (M2). One that already names it
		// (a removed placeholder) is not wrapped in a second one.
		return nil, &graph.CreatedItemError{Item: up.createdItem, Err: err}
	}

	return item, err
}

// findSessionRecord finds the record an earlier attempt of this upload left.
// An overwrite names its item, which is in the record's key, whether an
// overwrite or the create that made the item opened the session. A create
// does not know the item an earlier attempt of it made, so it looks for the
// record of the name in the folder that it creates.
func (tm *TransferManager) findSessionRecord(up *upload, driveStr string) (*SessionRecord, bool, error) {
	if up.target.itemID != "" {
		return tm.sessionStore.Load(driveStr, up.recordKey)
	}

	records, err := tm.sessionStore.RecordsForLocalPaths(map[string]struct{}{up.recordPath: {}})
	for i := range records {
		rec := &records[i]
		if rec.DriveID == driveStr && rec.ParentID == up.target.parentID && rec.Name == up.target.name {
			up.recordKey = recordKey(rec.LocalPath, rec.ItemID)
			return rec, true, nil
		}
	}

	return nil, false, err
}

// loadUsableSessionRecord loads the session record of this upload. One for
// other content is dropped. A create adopts the item an earlier attempt of it
// made; an overwrite does not, since one that fails must leave the item, not
// remove it as its own placeholder.
func (tm *TransferManager) loadUsableSessionRecord(ctx context.Context, up *upload, driveStr string) (*SessionRecord, bool) {
	rec, found, loadErr := tm.findSessionRecord(up, driveStr)
	if loadErr != nil {
		// The upload proceeds with a fresh session, which for a large file
		// means sending every byte again. The store returns a file it could
		// not read or remove unreported, so it is named here, once per
		// attempt; it reports an invalid one it removed itself.
		tm.logger.Warn("Could not read the saved upload sessions; starting the upload over",
			slog.String("path", up.localPath),
			slog.Any("error", loadErr),
		)
	}

	if !found {
		tm.logger.Debug("no saved upload session to resume", slog.String("path", up.localPath))
		return nil, false
	}
	if rec.FileHash != up.sent.quickXorHash {
		tm.logger.Debug("the saved upload session is for other content, dropping it",
			slog.String("path", up.localPath),
			slog.String("local_hash", up.sent.quickXorHash),
			slog.String("session_hash", rec.FileHash),
		)
		tm.dropSession(ctx, driveStr, up.recordKey, graph.UploadURL(rec.SessionURL))
		return nil, false
	}
	if up.target.itemID == "" && rec.ItemID != "" && rec.CreatedETag != "" {
		// The record names the item a create made: look it up by ID, not
		// by name (M2).
		up.target.itemID = rec.ItemID
		up.createdItem = &graph.Item{ID: rec.ItemID, ETag: rec.CreatedETag}
	}

	return rec, true
}

// createSession asks for a session on the item an overwrite names or an
// earlier attempt of this create made, conditional on its eTag, and else for
// one that creates the file: creating it again would meet its own placeholder
// with 409.
func (tm *TransferManager) createSession(ctx context.Context, up *upload) (*graph.UploadSession, error) {
	to, size, mtime := up.target, up.sent.size, up.sent.mtime
	switch {
	case up.createdItem != nil:
		tm.logger.Debug("opening a new session on the item an earlier attempt created",
			slog.String("path", up.localPath),
			slog.String("item_id", up.createdItem.ID),
		)
		session, err := tm.uploads.CreateUploadSessionForItem(ctx, to.driveID, up.createdItem.ID, up.createdItem.ETag, size, mtime)
		if session != nil {
			session.CreatedETag = up.createdItem.ETag
		}

		return session, err //nolint:wrapcheck // openSessionForUpload names the step
	case to.itemID != "":
		return tm.uploads.CreateUploadSessionForItem( //nolint:wrapcheck // see above
			ctx, to.driveID, to.itemID, up.opts.IfMatch, size, mtime)
	default:
		return tm.uploads.CreateUploadSession( //nolint:wrapcheck // see above
			ctx, to.driveID, to.parentID, to.name, size, mtime)
	}
}

// openSessionForUpload opens the session a fresh attempt uploads through and,
// for a create, records the created item through onCreated before any
// content is sent. A session request that failed after the create made its
// item records that item too (recordItemOfFailedSession).
func (tm *TransferManager) openSessionForUpload(ctx context.Context, up *upload, driveStr string) (*graph.UploadSession, error) {
	session, err := tm.createSession(ctx, up)
	if err != nil {
		tm.recordItemOfFailedSession(up, err)
		return nil, fmt.Errorf("creating upload session: %w", err)
	}
	up.recordKey = recordKey(up.recordPath, cmp.Or(session.ItemID, up.target.itemID))
	if session.CreatedETag == "" || session.ItemID == "" {
		return session, nil
	}

	up.target.itemID = session.ItemID
	up.createdItem = &graph.Item{ID: session.ItemID, ETag: session.CreatedETag}
	if up.opts.OnCreated != nil {
		if hookErr := up.opts.OnCreated(session.ItemID); hookErr != nil {
			tm.dropSession(ctx, driveStr, up.recordKey, session.UploadURL)
			removed := tm.removePlaceholder(ctx, up.target.driveID, session.ItemID)
			return nil, &graph.CreatedItemError{
				Item:    up.createdItem,
				Err:     fmt.Errorf("recording the new file: %w", hookErr),
				Removed: removed,
			}
		}
	}

	return session, nil
}

// recordItemOfFailedSession runs onCreated for the item a create made before
// its session request failed: graph.CreateUploadSession is one call for both
// steps and names that item in a *graph.CreatedItemError. Graph has already
// tried to remove the empty item, but only best effort (its bounded read-back
// and conditional delete can fail or give up), and an empty file nobody
// recorded reads on the next pass as someone else's (R-5.6.15). Were the
// hook to run only once a session is open, sync would clear the intent of
// an attempt whose hook never ran. An item the error reports removed is not
// recorded: it can never receive the content, and a record of it would name
// an item that no longer exists. The item is not adopted as up.createdItem:
// it may be gone, and a retry by its ID would then meet 404 instead of
// creating the file again. A hook failure is Debug; the session's error is
// what the caller sees.
func (tm *TransferManager) recordItemOfFailedSession(up *upload, err error) {
	var createdErr *graph.CreatedItemError
	if up.opts.OnCreated == nil || up.createdItem != nil || !errors.As(err, &createdErr) ||
		createdErr.Item == nil || createdErr.Item.ID == "" || createdErr.Removed {
		return
	}

	if hookErr := up.opts.OnCreated(createdErr.Item.ID); hookErr != nil {
		tm.logger.Debug("couldn't record the file a failed upload session created",
			slog.String("path", up.localPath),
			slog.String("item_id", createdErr.Item.ID),
			slog.Any("error", hookErr),
		)
	}
}

func (tm *TransferManager) persistedSessionUploadOnce(ctx context.Context, up *upload) (*graph.Item, error) {
	driveStr := up.target.driveID.String()

	rec, found := tm.loadUsableSessionRecord(ctx, up, driveStr)

	if found {
		item, done, err := tm.resumePersistedSession(ctx, up, rec)
		if done {
			return item, err
		}
	}

	session, err := tm.openSessionForUpload(ctx, up, driveStr)
	if err != nil {
		return nil, err
	}

	if saveErr := tm.sessionStore.Save(driveStr, up.recordKey, &SessionRecord{
		LocalPath:   up.recordPath,
		MountID:     tm.sessionMountID,
		SessionURL:  string(session.UploadURL),
		FileHash:    up.sent.quickXorHash,
		ExpiresAt:   session.ExpirationTime,
		ParentID:    up.target.parentID,
		Name:        up.target.name,
		ItemID:      cmp.Or(session.ItemID, up.target.itemID),
		CreatedETag: session.CreatedETag,
	}); saveErr != nil {
		tm.logger.Warn("failed to save upload session — resume after crash will not work for this file",
			slog.String("path", up.localPath),
			slog.Any("error", saveErr),
		)
	} else {
		tm.logger.Debug("saved the upload session record",
			slog.String("path", up.localPath),
			slog.String("item_id", session.ItemID),
			slog.Time("expires", session.ExpirationTime),
		)
	}

	item, err := tm.uploads.UploadFromSession(ctx, session, up.content, up.sent.size, up.opts.Progress)
	if err == nil {
		tm.deleteSession(driveStr, up.recordKey)
		return item, nil
	}
	tm.logger.Debug("the upload through the session failed",
		slog.String("path", up.localPath),
		slog.Any("error", err),
	)

	switch {
	case errors.Is(err, graph.ErrUploadCompletedWithoutItem):
		// The session finished; settleUploadedItem looks the item up.
		tm.deleteSession(driveStr, up.recordKey)
	case graph.IsFinalFragmentUncertain(err):
		landed, adopted, lookupErr := tm.adoptLandedUpload(ctx, up.target, up.sent)
		if lookupErr != nil {
			// Unknown outcome: keep the record, the next attempt resumes
			// or looks again.
			return nil, outcomeUnknownAfter("sending the file: "+err.Error(), lookupErr)
		}
		if adopted {
			tm.deleteSession(driveStr, up.recordKey)
			return landed, nil
		}
		if errors.Is(err, graph.ErrNotFound) {
			tm.deleteSession(driveStr, up.recordKey)
			return nil, fmt.Errorf("sending the file: %w", ErrUploadSessionInvalidated)
		}
	case errors.Is(err, graph.ErrNotFound):
		// A fragment's session vanished mid-upload: invalidated (L-02).
		tm.deleteSession(driveStr, up.recordKey)
		return nil, fmt.Errorf("sending the file: %w", ErrUploadSessionInvalidated)
	}

	// Otherwise the session file persists for the next attempt to resume.
	return nil, fmt.Errorf("sending the file: %w", err)
}

// resumePersistedSession resumes a recorded session. done is false when the
// caller should start a fresh session.
func (tm *TransferManager) resumePersistedSession(
	ctx context.Context, up *upload, rec *SessionRecord,
) (item *graph.Item, done bool, err error) {
	driveStr := up.target.driveID.String()
	tm.logger.Debug("attempting upload session resume",
		slog.String("path", up.localPath),
		slog.String("item_id", rec.ItemID),
		slog.Int64("size", up.sent.size),
		slog.Time("expires", rec.ExpiresAt),
	)

	session := &graph.UploadSession{
		UploadURL: graph.UploadURL(rec.SessionURL), ExpirationTime: rec.ExpiresAt, ItemID: rec.ItemID,
	}

	item, resumeErr := tm.uploads.ResumeUpload(ctx, session, up.content, up.sent.size, up.opts.Progress)
	if resumeErr == nil {
		tm.deleteSession(driveStr, up.recordKey)
		return item, true, nil
	}
	tm.logger.Debug("the saved upload session did not finish the upload",
		slog.String("path", up.localPath),
		slog.Any("error", resumeErr),
	)

	if ctx.Err() != nil {
		// Shutting down: keep the record so the next run resumes.
		return nil, true, fmt.Errorf("resuming the upload: %w", resumeErr)
	}

	switch {
	case graph.IsFinalFragmentUncertain(resumeErr),
		errors.Is(resumeErr, graph.ErrUploadSessionExpired),
		errors.Is(resumeErr, graph.ErrUploadSessionComplete):
		// The session finished or is gone: it completed (a crash after
		// the final fragment, or a status with no range left to upload),
		// expired, or was invalidated by a concurrent change. Look before
		// deciding.
	case errors.Is(resumeErr, graph.ErrNotFound):
		// A fragment answered 404 mid-upload: invalidated (L-02).
		tm.deleteSession(driveStr, up.recordKey)
		return nil, true, fmt.Errorf("resuming the upload: %w", ErrUploadSessionInvalidated)
	case !graph.UploadSessionRefused(resumeErr):
		// The connection, a stall or the server ended the attempt, not the
		// session: it still holds every byte that arrived. The next attempt
		// resumes it again; a session that never finishes expires.
		return nil, true, fmt.Errorf("resuming the upload: %w", resumeErr)
	default:
		// The session refuses to go on, and would refuse again: drop it
		// (canceled on the server), so that the next attempt starts fresh.
		tm.dropSession(ctx, driveStr, up.recordKey, session.UploadURL)
		return nil, true, fmt.Errorf("resuming the upload: %w", resumeErr)
	}

	landed, adopted, lookupErr := tm.adoptLandedUpload(ctx, up.target, up.sent)
	if lookupErr != nil {
		// Unknown outcome: keep the record and retry; never conclude
		// "invalidated" from a lookup that failed.
		return nil, true, outcomeUnknownAfter("resuming the upload: "+resumeErr.Error(), lookupErr)
	}

	if adopted {
		tm.deleteSession(driveStr, up.recordKey)
		return landed, true, nil
	}

	if errors.Is(resumeErr, graph.ErrUploadSessionComplete) ||
		(graph.IsFinalFragmentUncertain(resumeErr) && !errors.Is(resumeErr, graph.ErrNotFound)) {
		// The session has nothing left to upload, or the final fragment
		// failed for another reason, and the item is not ours: drop the
		// session (canceled on the server) and start over.
		tm.logger.Debug("the finished session did not store this file, starting the upload over",
			slog.String("path", up.localPath),
		)
		tm.dropSession(ctx, driveStr, up.recordKey, session.UploadURL)
		return nil, false, nil
	}

	tm.deleteSession(driveStr, up.recordKey)

	if !rec.ExpiresAt.IsZero() && tm.now().Before(rec.ExpiresAt) {
		return nil, true, fmt.Errorf("resuming the upload: %w", ErrUploadSessionInvalidated)
	}

	tm.logger.Info("upload session expired, creating fresh session", slog.String("path", up.localPath))

	return nil, false, nil
}

// adoptLandedUpload looks the upload's item up after an uncertain outcome
// and reports whether it is provably the upload's own commit. A matching
// QuickXor proves it. Without one (a hashless item, or Business enrichment
// rewriting the bytes) a matching size proves nothing: the old version can
// have the same size. Then the evidence must be positive: the item carries
// the modification time the upload sent and an eTag other than the one the
// upload was planned against. A failed lookup is returned as an error: the
// caller retries, it does not conclude anything.
func (tm *TransferManager) adoptLandedUpload(
	ctx context.Context, target uploadTarget, sent uploadedContent,
) (*graph.Item, bool, error) {
	item, err := tm.lookupUploadTarget(ctx, target)
	if errors.Is(err, graph.ErrNotFound) {
		tm.logger.Debug("the uncertain upload's item is not on OneDrive", slog.String("name", sent.name), slog.Any("error", err))
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("looking up the item of an uncertain upload: %w", err)
	}

	adopted := false
	switch verdict := tm.verifyTransfer(sent, item); {
	case item.QuickXorHash != "" && verdict == transferVerified:
		adopted = true
	case verdict == transferVerified || verdict == transferEnrichedKnown:
		adopted = committedByThisUpload(sent, item)
	}

	outcome := "the stored item is not provably this upload's"
	if adopted {
		outcome = "upload had already committed; adopting the stored item"
	}
	tm.logger.Debug(outcome,
		slog.String("item_id", item.ID),
		slog.String("item_etag", item.ETag),
		slog.String("planned_etag", sent.planETag),
		slog.Int64("local_size", sent.size),
		slog.Int64("remote_size", item.Size),
		slog.String("local_hash", sent.quickXorHash),
		slog.String("remote_hash", item.QuickXorHash),
	)

	return item, adopted, nil
}

// committedByThisUpload is the positive evidence for an item whose bytes
// cannot be compared: OneDrive stores the sent time to the second (live
// probe 6), clamped to its earliest accepted time.
func committedByThisUpload(sent uploadedContent, item *graph.Item) bool {
	if sent.mtime.IsZero() || item.ModifiedAt.IsZero() || item.ETag == "" || item.ETag == sent.planETag {
		return false
	}

	wire := sent.mtime
	if wire.Before(graph.EarliestFileSystemTime()) {
		wire = graph.EarliestFileSystemTime()
	}

	return item.ModifiedAt.Unix() == wire.Unix()
}

// removePlaceholder removes the empty item a create made once its upload
// failed, through the uploader's RemoveEmptyItem: that reads the item and
// deletes it only while it is still empty, conditional on the eTag just read,
// and reads again when the delete answers 412 (R-5.6.14). The creation eTag
// does not work for this: opening and canceling an upload session on the
// empty item moves its eTag although no content landed (live, e2e
// TestE2E_SyncWatch_FileModification). The context is detached from the
// caller's, because the upload may be failing because that was canceled.
// It reports whether the item is gone, which the caller hands on in its
// *graph.CreatedItemError so sync ends its record of the item. Best effort: a
// leftover is an ordinary remote file, which sync's pending-create record
// identifies when one was written (R-5.6.15), and a removal that failed
// reports the item as not removed.
func (tm *TransferManager) removePlaceholder(ctx context.Context, driveID driveid.ID, itemID string) bool {
	if itemID == "" {
		return false
	}

	removeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), placeholderRemovalTimeout)
	defer cancel()

	removed, err := tm.uploads.RemoveEmptyItem(removeCtx, driveID, itemID)
	if err != nil {
		tm.logger.Debug("couldn't remove the empty file a failed upload created",
			slog.String("item_id", itemID),
			slog.Any("error", err),
		)
		return false
	}
	if !removed {
		tm.logger.Debug("left the file a failed upload created in place: it holds content, or has no eTag to delete it by",
			slog.String("item_id", itemID),
		)

		return false
	}
	tm.logger.Debug("the empty file a failed upload created is gone", slog.String("item_id", itemID))

	return true
}

// DropUploadSessions ends the uploads of localPaths (absolute paths) that the
// caller gave up: sync no longer wants them (a conflict took the path, the
// file moved or was deleted). The record of such an upload is deleted and its
// server session canceled best-effort (dropSession), so no session outlives
// its upload and a later upload of the path starts fresh
// (R-5.6.13). A failed cancel still drops the record: the session expires on
// its own. It returns how many records it dropped and the failures to read the
// store. It performs Graph calls, one bounded cancel per record, so it must
// never run under a store transaction.
func (tm *TransferManager) DropUploadSessions(ctx context.Context, localPaths []string) (int, error) {
	if tm.sessionStore == nil || len(localPaths) == 0 {
		return 0, nil
	}
	wanted := make(map[string]struct{}, len(localPaths))
	for _, localPath := range localPaths {
		wanted[localPath] = struct{}{}
	}

	records, err := tm.sessionStore.RecordsForLocalPaths(wanted)
	for i := range records {
		rec := &records[i]
		tm.dropSession(ctx, rec.DriveID, recordKey(rec.LocalPath, rec.ItemID), graph.UploadURL(rec.SessionURL))
	}
	tm.logger.Debug("dropped the upload sessions of files no longer uploaded",
		slog.Int("paths", len(localPaths)),
		slog.Int("dropped", len(records)),
	)
	if err != nil {
		return len(records), fmt.Errorf("read upload sessions to drop: %w", err)
	}

	return len(records), nil
}

// dropSession cancels a server session best-effort, on a context detached
// from the caller's (the upload may be failing because that was canceled),
// and deletes its record.
func (tm *TransferManager) dropSession(ctx context.Context, driveID, key string, uploadURL graph.UploadURL) {
	tm.deleteSession(driveID, key)

	if uploadURL == "" {
		return
	}

	cancelCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), graph.SessionCancelTimeout)
	defer cancel()

	if err := tm.uploads.CancelUploadSession(cancelCtx, &graph.UploadSession{UploadURL: uploadURL}); err != nil {
		// Debug only: the session expires on its own; the user cannot act.
		tm.logger.Debug("couldn't cancel a dropped upload session",
			slog.String("key", key),
			slog.Any("error", err),
		)

		return
	}
	tm.logger.Debug("canceled a dropped upload session", slog.String("key", key))
}
