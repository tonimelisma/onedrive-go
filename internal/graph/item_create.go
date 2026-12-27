package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/retry"
)

// Creating a file is two requests: create the empty item with its name in a
// JSON body and conflictBehavior=fail, then send the content by item ID.
//
// The name never travels in a URL. Path routes (items/{parent}:/{name}:/...)
// hand the name to Graph's router: a file named `v1.0` uploaded that way
// created a folder `_api` holding a file `v2.0` (live probe 4), and a path
// route caps names near 291 characters through the URL length limit, where
// the body allows OneDrive's own 400 (L-05).
//
// fail, not replace: replace on create silently overwrote whatever already
// held the name, including a variant OneDrive treats as the same name
// (`STRASSE.txt` over `straße.txt`, `a.txt` over `a😀.txt`) or another
// device's new file. A name that exists answers 409 nameAlreadyExists
// (L-01), which callers turn into a replan.
//
// fail is also what makes the create safe to resend after a transient
// failure that does not say whether it committed (a 503, a dropped
// connection): a replay of a create that landed answers 409 and creates
// nothing, and every caller already takes a 409 as "look at what holds the
// name". CreateFile therefore marks its request retry.WithReplaySafe, and a
// retrying (CLI) transport resends it; sync's transport retries nothing
// (R-6.8.8), so there a transient answer still goes to the engine.
//
// That engine has to know which failures may have left a file behind. A
// CreateFile failure that does not say whether the create landed carries
// ErrCreateOutcomeUnknown: no answer at all (a dropped connection, a context
// that ended while the request was out), a 5xx, a 408, and any failure after
// a 2xx answer that did not yield the item. A definite refusal (409, 429, any
// other 4xx) does not, and neither does a create that was never sent (the
// token source failed, the context had already ended, the request could not
// be built, or the retry after a refusal never left). Sync keeps its record
// of the intended create through the first kind (R-5.6.15), so the empty file
// such a create left is recognized as its own.
//
// L-01 measured the cost: the POST makes an empty item that already carries
// the empty-content quickXorHash, and an upload session on that item with
// fileSystemInfo commits one version in total. A zero-byte file needs no
// content step at all.

// createFileFacet marks a JSON create body as a file: an empty "file" object.
type createFileFacet struct{}

type createFileRequest struct {
	Name             string          `json:"name"`
	File             createFileFacet `json:"file"`
	ConflictBehavior string          `json:"@microsoft.graph.conflictBehavior"`
}

// CreateFile creates an empty file named name under parentID. It never
// replaces: an existing item with that name, or with a name OneDrive treats
// as the same, fails with ErrConflict. A transient 404 for a just-created
// parent is retried (QuirkChildCreateTransient404). A failure that leaves open
// whether the file was created wraps ErrCreateOutcomeUnknown; one before the
// create left the client never does.
func (c *Client) CreateFile(ctx context.Context, driveID driveid.ID, parentID, name string) (*Item, error) {
	c.logger.Debug("creating file",
		slog.String("drive_id", driveID.String()),
		slog.String("parent_id", parentID),
		slog.String("name", name),
	)

	bodyBytes, err := json.Marshal(createFileRequest{Name: name, ConflictBehavior: "fail"})
	if err != nil {
		return nil, fmt.Errorf("graph: marshaling create file request: %w", err)
	}

	path, err := itemRoute(driveID, parentID, "/children")
	if err != nil {
		return nil, err
	}

	resp, err := c.postChild(ctx, path, bodyBytes)
	if err != nil {
		if createOutcomeUnknown(err) {
			return nil, fmt.Errorf("graph: creating file %q: %w: %w", name, ErrCreateOutcomeUnknown, err)
		}

		return nil, fmt.Errorf("graph: creating file %q: %w", name, err)
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	// From here on OneDrive has answered 2xx: the file exists, and a failure
	// to learn its item leaves the caller without the ID of a file it made.
	item, hasItem, err := c.decodeItemBody(resp.Body, "create file")
	if err != nil {
		return nil, fmt.Errorf("graph: reading the answer to creating file %q: %w: %w", name, ErrCreateOutcomeUnknown, err)
	}
	if hasItem {
		c.logItem("created file", item)
		return item, nil
	}

	return c.readCreatedFileByName(ctx, driveID, parentID, name)
}

type parentNotNewKey struct{}

// WithParentNotNew returns a context whose creates go into a folder the caller
// knows was not made just now. That such a folder is not there is the answer to
// the first create; without the mark the create waits out the time a new folder
// can answer so.
func WithParentNotNew(ctx context.Context) context.Context {
	return context.WithValue(ctx, parentNotNewKey{}, true)
}

// postChild sends the create of a file or a folder to its parent's children
// route. That route can answer for a while that a folder just made is not
// there, even when the folder can be read, so exactly that answer is retried,
// unless the folder is known not to be new (WithParentNotNew).
func (c *Client) postChild(ctx context.Context, path string, body []byte) (*http.Response, error) {
	if notNew, ok := ctx.Value(parentNotNewKey{}).(bool); ok && notNew {
		return c.do(retry.WithReplaySafe(ctx), http.MethodPost, path, body)
	}

	return doDocumentedGraphQuirkRetry(ctx, c, documentedGraphQuirkSpec{
		name:   QuirkChildCreateTransient404,
		policy: c.policies.freshParent,
		match:  isTransientItemNotFoundError,
	}, func() (*http.Response, error) {
		return c.do(retry.WithReplaySafe(ctx), http.MethodPost, path, body)
	})
}

// createOutcomeUnknown reports whether err, the failure of the request that
// creates a file, leaves open whether the file was created. A request that
// never left (errRequestNotSent) created nothing, and so did every attempt
// the graph client itself made before it in the same call: doOnce sends again
// only after a 401 and the quirk retry only after a 404 itemNotFound, both
// refusals. Any other answer short of a definite refusal leaves it open: no
// answer at all (a transport failure, a context that ended while the request
// was out: nothing that is a *GraphError), a 5xx, or a 408. A 4xx other than
// 408 is a refusal: nothing was created.
//
// Only the answers the graph client sees are judged. A retrying transport
// makes attempts of its own inside one dispatch, and CreateFile marks its
// request replay safe, so under the CLI's transport a 5xx attempt can sit
// unseen before the last refusal. Sync, the only reader of ErrCreateOutcomeUnknown, uses a transport that retries
// nothing (R-6.8.8), so there every attempt is one the client saw.
func createOutcomeUnknown(err error) bool {
	if errors.Is(err, errRequestNotSent) {
		return false
	}

	var graphErr *GraphError
	if !errors.As(err, &graphErr) {
		return true
	}

	return graphErr.StatusCode >= http.StatusInternalServerError || graphErr.StatusCode == http.StatusRequestTimeout
}

// readCreatedFileByName finds a file the create answered without an item: one
// read of its name (GetChildByName), and its folder's listing only when that
// read cannot settle the name (ReadCannotSettleName), a page at a time up to
// the page that holds it (listedChildNamed). A folder of the name is not the
// created file.
// The create itself succeeded, so every failure here wraps
// ErrCreateOutcomeUnknown: the file exists and the caller has no ID for it.
// A file the folder does not show yet is that failure too, and never
// ErrUploadCompletedWithoutItem: no content was sent, and the transfer layer
// answers that error by looking the name up and checking the file against the
// content, which fails an empty file as a bad upload and loses the mark.
func (c *Client) readCreatedFileByName(ctx context.Context, driveID driveid.ID, parentID, name string) (*Item, error) {
	item, err := c.GetChildByName(ctx, driveID, parentID, name)
	ambiguous := false
	if err != nil && ReadCannotSettleName(err) {
		c.logger.Debug("reading the name did not settle it, listing its folder",
			slog.String("parent_id", parentID),
			slog.String("name", name),
			slog.Any("error", err),
		)
		item, ambiguous, err = c.listedChildNamed(ctx, driveID, parentID, name)
	}
	if err != nil {
		return nil, fmt.Errorf("graph: reading back created file %q: %w: %w", name, ErrCreateOutcomeUnknown, err)
	}
	if ambiguous {
		return nil, fmt.Errorf("graph: reading back created file %q: its folder holds more than one item of that name: %w",
			name, ErrCreateOutcomeUnknown)
	}
	if item == nil || item.IsFolder || item.ID == "" {
		return nil, fmt.Errorf("graph: created file %q is not in its folder: %w", name, ErrCreateOutcomeUnknown)
	}
	c.logItem("created file", item)

	return item, nil
}

// ReadCannotSettleName reports whether a failed GetChildByName leaves the
// name to its folder's listing: the read found nothing (the path route can
// lag behind the listing), the route cannot carry the name, or Graph answered
// 400 (measured for a child named $value, which the listing holds). Every
// lookup of one name that falls back to a listing asks it here.
func ReadCannotSettleName(err error) bool {
	return errors.Is(err, ErrNotFound) || errors.Is(err, ErrNameNotPathAddressable) || errors.Is(err, ErrBadRequest)
}

// listedChildNamed is the child of the folder parentID that holds name, read
// a page at a time and no further than the page that holds it as spelled
// (NameSeek), or nil when no page holds it. ambiguous reports that more than
// one child holds a name OneDrive treats as the same and none is spelled as
// asked: none of them is taken for the created file.
func (c *Client) listedChildNamed(ctx context.Context, driveID driveid.ID, parentID, name string) (item *Item, ambiguous bool, err error) {
	seek := NewNameSeek(name)
	if err := c.ListChildrenPages(ctx, driveID, parentID, seek.Visit); err != nil {
		return nil, false, err
	}
	found, match := seek.Match()

	return found, match.Ambiguous, nil
}

// CreatedFunc is called after a new file's empty item exists and before any
// content is sent. Sync records the pending create durably there, so an
// interrupted upload's placeholder is recognized as its own (R-5.6.15). An
// error aborts the upload and removes the placeholder.
type CreatedFunc func(created *Item) error

// CreatedItemError reports a failure after the new file's item was created.
// Item is that item, so callers look the outcome up by its ID rather than by
// name.
type CreatedItemError struct {
	Item *Item
	Err  error
	// Removed reports that the cleanup after the failure removed Item: it was
	// still empty and is gone now, so it can never receive the content.
	Removed bool
}

func (e *CreatedItemError) Error() string { return e.Err.Error() }

func (e *CreatedItemError) Unwrap() error { return e.Err }

// Upload creates a new file under parentID and uploads its content (see the
// comment at the top of this file). It is UploadCreating without a hook.
func (c *Client) Upload(
	ctx context.Context, driveID driveid.ID, parentID, name string,
	content io.ReaderAt, size int64, mtime time.Time, progress ProgressFunc,
) (*Item, error) {
	return c.UploadCreating(ctx, driveID, parentID, name, content, size, mtime, progress, nil)
}

// UploadCreating creates a new file under parentID and uploads its content.
// A zero-byte file is the created item plus an mtime PATCH; any other size is
// sent through an upload session on the new item, conditional on the eTag it
// was created with, so a writer that replaced it in between gets a 412
// instead of being overwritten. onCreated (may be nil) runs between the two
// steps. When the content step fails before its final fragment, and not
// because the upload completed without returning the item, the empty item is
// removed again (RemoveEmptyItem), so a retry does not meet its own
// placeholder as a conflicting file; failures after the create are
// *CreatedItemError, whose Removed says whether that removal happened.
// content must be an io.ReaderAt so that retries can re-read from arbitrary
// offsets. progress may be nil.
//
// A zero-byte upload whose content landed but whose mtime PATCH failed
// returns the uploaded item together with a *MtimeNotAppliedError.
func (c *Client) UploadCreating(
	ctx context.Context, driveID driveid.ID, parentID, name string,
	content io.ReaderAt, size int64, mtime time.Time, progress ProgressFunc, onCreated CreatedFunc,
) (*Item, error) {
	created, err := c.CreateFile(ctx, driveID, parentID, name)
	if err != nil {
		return nil, err
	}

	if size == 0 {
		return c.finalizeSimpleUpload(ctx, driveID, created, mtime)
	}

	if onCreated != nil {
		if hookErr := onCreated(created); hookErr != nil {
			removed := c.removeCreatedPlaceholder(ctx, driveID, created, Place{ParentID: parentID, Name: name}, hookErr)
			return nil, &CreatedItemError{Item: created, Err: hookErr, Removed: removed}
		}
	}

	var item *Item
	if err = canFillConditionally(created); err == nil {
		item, err = c.chunkedUploadToExistingItem(ctx, driveID, created.ID, created.ETag, content, size, mtime, progress)
	}
	if err != nil {
		removed := c.removeCreatedPlaceholder(ctx, driveID, created, Place{ParentID: parentID, Name: name}, err)
		return nil, &CreatedItemError{Item: created, Err: err, Removed: removed}
	}

	return item, nil
}

// CreateUploadSession creates the file named name under parentID and opens a
// resumable upload session on it, for callers that persist the session.
// Like Upload it never replaces an existing name, and the session is
// conditional on the created item's eTag; the session names the created item
// (ItemID, CreatedETag) so the caller can record it before sending content.
func (c *Client) CreateUploadSession(
	ctx context.Context, driveID driveid.ID, parentID, name string, size int64, mtime time.Time,
) (*UploadSession, error) {
	created, err := c.CreateFile(ctx, driveID, parentID, name)
	if err != nil {
		return nil, err
	}

	var session *UploadSession
	if err = canFillConditionally(created); err == nil {
		session, err = c.CreateUploadSessionForItem(ctx, driveID, created.ID, created.ETag, size, mtime)
	}
	if err != nil {
		removed := c.removeCreatedPlaceholder(ctx, driveID, created, Place{ParentID: parentID, Name: name}, err)
		return nil, &CreatedItemError{Item: created, Err: err, Removed: removed}
	}
	session.CreatedETag = created.ETag

	return session, nil
}

// errCreatedWithoutETag reports a created file whose eTag OneDrive left out.
var errCreatedWithoutETag = errors.New("graph: OneDrive created the file without an eTag")

// canFillConditionally refuses to send content to a created file without an
// eTag: unconditional, it would replace what another device wrote since.
func canFillConditionally(created *Item) error {
	if created.ETag == "" {
		return errCreatedWithoutETag
	}

	return nil
}

// placeholderCleanupTimeout bounds the whole removal of the empty item a
// failed upload created: every read and delete of RemoveEmptyItem together,
// on a context detached from the upload's.
const placeholderCleanupTimeout = 10 * time.Second

// placeholderCleanupAttempts is how many times RemoveEmptyItem reads the item
// and tries its conditional delete before it leaves the item in place.
const placeholderCleanupAttempts = 3

// removeCreatedPlaceholder deletes the empty item a failed upload created
// and reports whether the item is gone. It leaves the item alone when the
// content may have landed: a failure on the final fragment (the caller looks
// before deciding) or an upload that completed without returning the item
// (that item holds the content; a read-back can still show it empty while
// OneDrive processes it). The removal itself is RemoveEmptyItem, on a context
// detached from the upload's (the upload may be failing because that was
// canceled) and bounded by placeholderCleanupTimeout. Best-effort: a leftover
// placeholder is an ordinary remote file the next pass sees, and a removal
// that failed reports the item as not removed.
func (c *Client) removeCreatedPlaceholder(ctx context.Context, driveID driveid.ID, created *Item, at Place, cause error) bool {
	if created.ID == "" {
		return false
	}
	if IsFinalFragmentUncertain(cause) || errors.Is(cause, ErrUploadCompletedWithoutItem) {
		c.logger.Debug("left the file a failed upload created in place: its content may have landed",
			slog.String("item_id", created.ID),
			slog.Any("error", cause),
		)

		return false
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), placeholderCleanupTimeout)
	defer cancel()

	removed, err := c.RemoveEmptyItem(cleanupCtx, driveID, created.ID, at)
	if err != nil {
		c.logger.Debug("failed to remove the empty file a failed upload created",
			slog.String("item_id", created.ID),
			slog.Any("error", err),
		)
		return false
	}
	if !removed {
		c.logger.Debug("left the file a failed upload created in place: it holds content, sits elsewhere, or has no eTag to delete it by",
			slog.String("item_id", created.ID),
		)

		return false
	}
	c.logger.Debug("removed the empty file a failed upload created",
		slog.String("item_id", created.ID),
	)

	return true
}

// Place is where a create puts its item: the name in the folder ParentID, the
// folder's item ID or the drive root's alias.
type Place struct {
	ParentID string
	Name     string
}

// SitsAt reports whether the item has the place at. Names compare in NFC, so an
// NFD spelling (L-04) is no other name. No answer carries the drive root's
// alias, so there the parent's path decides. What the answer or at leaves out
// differs from nothing.
func (i *Item) SitsAt(at Place) bool {
	if i.Name != "" && at.Name != "" && namekey.Stored(i.Name) != namekey.Stored(at.Name) {
		return false
	}
	if at.ParentID == driveRootAlias {
		return !i.ParentPathKnown || i.ParentPath == ""
	}

	return i.ParentID == "" || at.ParentID == "" || i.ParentID == at.ParentID
}

// IsEmptyFile reports whether the item is a plain file holding no bytes, which
// is all a create leaves before its content is there. The negative size Graph
// sometimes reports (R-2.4.16) is unknown, not empty.
func (i *Item) IsEmptyFile() bool {
	return i.ID != "" && !i.IsDeleted && !i.IsFolder && !i.IsRoot &&
		!i.IsPackage && !i.IsBundle && !i.TypeFacetMissing && i.Size == 0
}

// IsUnfilledCreate reports whether the item, read by the ID a create at the
// place at was given, is still that create's alone: empty, and where it was
// made. Whoever renamed or moved it has made it theirs, as whoever wrote into
// it has. The create then neither fills nor removes it.
func (i *Item) IsUnfilledCreate(at Place) bool { return i.IsEmptyFile() && i.SitsAt(at) }

// RemoveEmptyItem deletes itemID while it is still the empty file a create made
// at the place at (IsUnfilledCreate). Each attempt
// reads the item and deletes it conditional on the eTag just read; a 412 is
// answered by reading again, at most placeholderCleanupAttempts times.
// removed is true when the item is gone (deleted here, or already 404). An
// item that holds content or sits elsewhere, or that reads back without an
// eTag, is never deleted: removed is false and err is nil.
//
// One read and one delete are not enough. An upload session opened on the
// empty item moves its eTag although no content landed (live, e2e
// TestE2E_SyncWatch_FileModification), so the creation eTag never matches;
// and the eTag can still move after the read, which the delete then answers
// with 412 and which left the empty file behind (live, e2e
// TestE2E_SyncWatch_PauseResume). The caller bounds the whole call through
// ctx.
func (c *Client) RemoveEmptyItem(
	ctx context.Context, driveID driveid.ID, itemID string, at Place,
) (removed bool, err error) {
	var refused error

	for attempt := range placeholderCleanupAttempts {
		current, readErr := c.GetItem(ctx, driveID, itemID)
		if errors.Is(readErr, ErrNotFound) {
			return true, nil
		}
		if readErr != nil {
			return false, fmt.Errorf("graph: reading empty item %s: %w", itemID, readErr)
		}
		if !current.IsUnfilledCreate(at) || current.ETag == "" {
			return false, nil
		}

		deleteErr := c.DeleteItemIfMatch(ctx, driveID, itemID, current.ETag)
		if deleteErr == nil || errors.Is(deleteErr, ErrNotFound) {
			return true, nil
		}
		if !errors.Is(deleteErr, ErrPreconditionFailed) {
			return false, fmt.Errorf("graph: deleting empty item %s: %w", itemID, deleteErr)
		}

		// The eTag moved between the read and the delete: read again.
		c.logger.Debug("the empty file changed before its delete, reading it again",
			slog.String("item_id", itemID),
			slog.String("if_match_etag", current.ETag),
			slog.Int("attempt", attempt+1),
			slog.Int("max_attempts", placeholderCleanupAttempts),
		)
		refused = deleteErr
	}

	return false, fmt.Errorf("graph: removing empty item %s: %w", itemID, refused)
}
