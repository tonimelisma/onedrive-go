package driveops

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
)

// ErrUploadVerificationFailed reports an upload whose stored item does not
// match the bytes that were sent, outside the known server-enrichment class.
// It used to be logged at Info and the upload reported as a success, so the
// baseline recorded "local = what we sent, remote = what OneDrive stored" and
// neither side ever differed from its half again: a silent, permanent
// divergence (D-035). Interactive put/cp now fails, and sync keeps the action
// as retry work without committing a converged baseline.
var ErrUploadVerificationFailed = errors.New("OneDrive stored different content than was uploaded")

// ItemReader reads remote items back after a transfer: by ID, or by name in
// a folder (ChildLookup). Satisfied by *graph.Client and type-asserted from
// the Uploader, like the other optional transfer capabilities.
type ItemReader interface {
	GetItem(ctx context.Context, driveID driveid.ID, itemID string) (*graph.Item, error)
	ChildLookup
}

// uploadTarget names where an upload's item lives: by item ID for an
// overwrite, by parent ID plus name for a create.
type uploadTarget struct {
	driveID  driveid.ID
	itemID   string
	parentID string
	name     string
}

// uploadedContent is what the upload sent.
type uploadedContent struct {
	size         int64
	quickXorHash string
	name         string
	// mtime is the modification time the upload carried, and planETag the
	// eTag the item had when the upload was planned (empty for a create).
	// Together they are the evidence that a hashless or enriched item an
	// uncertain upload left behind is ours.
	mtime    time.Time
	planETag string
}

type transferVerdict int

const (
	transferVerified transferVerdict = iota
	transferEnrichedKnown
	transferMismatch
)

// verifyTransfer is the one decision for "did OneDrive store what we sent".
// Only QuickXorHash is comparable: it is the only digest computed locally,
// and it covers the length, so a matching hash with stale size metadata is
// still verified. Without one, the size is the only evidence. A difference
// is accepted only for the documented SharePoint/Business enrichment class
// (Office documents and media get server-side metadata); anything else is a
// mismatch.
func verifyTransfer(sent uploadedContent, item *graph.Item) transferVerdict {
	switch {
	case item.QuickXorHash != "" && item.QuickXorHash == sent.quickXorHash:
		return transferVerified
	case item.QuickXorHash == "" && item.Size == sent.size:
		return transferVerified
	case serverEnrichesContent(item, sent.name) && item.Size > 0 && item.Size >= sent.size:
		// Enrichment adds metadata: it never empties or shrinks the file.
		// An empty or smaller answer gets the single read-back a mismatch
		// gets.
		return transferEnrichedKnown
	default:
		return transferMismatch
	}
}

// Business and SharePoint parentReference.driveType values: drives whose
// server rewrites uploaded Office and media files.
const (
	driveTypeBusiness        = "business"
	driveTypeDocumentLibrary = "documentLibrary"
)

// businessDriveIDPrefix starts every Business and SharePoint drive ID; a
// Personal drive ID is hex. It identifies the drive when Graph omits
// parentReference.driveType.
const businessDriveIDPrefix = "b!"

// isEnrichedExtension reports the file types SharePoint/Business is known to
// rewrite after upload (property promotion into Office documents, metadata
// into media), changing their hash and size.
func isEnrichedExtension(ext string) bool {
	switch ext {
	case
		".doc", ".docx", ".docm", ".dot", ".dotx", ".dotm",
		".xls", ".xlsx", ".xlsm", ".xlsb", ".xlt", ".xltx", ".xltm",
		".ppt", ".pptx", ".pptm", ".pot", ".potx", ".potm", ".pps", ".ppsx", ".ppsm",
		".vsd", ".vsdx", ".vsdm", ".one", ".pdf",
		".jpg", ".jpeg", ".png", ".gif", ".tif", ".tiff", ".heic", ".heif",
		".mp3", ".m4a", ".mp4", ".mov", ".m4v", ".wmv", ".avi":
		return true
	default:
		return false
	}
}

func serverEnrichesContent(item *graph.Item, name string) bool {
	if !isBusinessLikeDrive(item) {
		return false
	}

	return isEnrichedExtension(strings.ToLower(filepath.Ext(name)))
}

func isBusinessLikeDrive(item *graph.Item) bool {
	if item.ParentDriveType != "" {
		return strings.EqualFold(item.ParentDriveType, driveTypeBusiness) ||
			strings.EqualFold(item.ParentDriveType, driveTypeDocumentLibrary)
	}

	return isBusinessLikeDriveID(item.DriveID)
}

// isBusinessLikeDriveID tells a Business or SharePoint drive from a personal
// one by its ID alone, for callers that have no item to read the drive type
// from.
func isBusinessLikeDriveID(driveID driveid.ID) bool {
	return strings.HasPrefix(driveID.String(), businessDriveIDPrefix)
}

// uploadOutcomeUnknownError is an upload whose answer left its outcome open
// (a final fragment that may have committed, a session that is gone) and
// whose lookup of the item then failed. Only the lookup's failure is in the
// chain, so callers classify it by its own answer (an outage, a throttle, a
// shutdown). The answer it followed is kept as text for the log: in the
// chain, a final fragment's 409 or 412 read in sync as a stale plan,
// replanned at once, and hid the lookup's failure behind its status.
type uploadOutcomeUnknownError struct {
	answer    string
	lookupErr error
}

// outcomeUnknownAfter is the failure of an upload answered with answer (the
// text the caller has, its context included) whose lookup then failed.
func outcomeUnknownAfter(answer string, lookupErr error) error {
	return &uploadOutcomeUnknownError{answer: answer, lookupErr: lookupErr}
}

func (e *uploadOutcomeUnknownError) Error() string {
	return e.answer + "; the upload's outcome is unknown, and looking the item up failed: " + e.lookupErr.Error()
}

func (e *uploadOutcomeUnknownError) Unwrap() error { return e.lookupErr }

// settleUncertainFinalFragment handles an upload whose last fragment may
// have committed: the encapsulated small-file session canceled itself, but
// the item is adopted if it is provably ours (D-036). When it is not, the
// create made it and the lookup shows it still empty, the content provably
// did not land: the empty item is removed now, by its ID (removePlaceholder),
// and the failure, still the one *graph.CreatedItemError naming the item,
// says whether the removal worked. The removal reads the eTag it is
// conditional on itself. The creation eTag no longer matches by then: opening
// and canceling the session moved it, so that delete always failed with 412
// and left the placeholder behind. A failed lookup leaves the outcome
// unknown; the failure still names the item the create made.
func (tm *TransferManager) settleUncertainFinalFragment(
	ctx context.Context, target uploadTarget, sent uploadedContent, created *graph.CreatedItemError, uploadErr error,
) (*graph.Item, error) {
	landed, adopted, lookupErr := tm.adoptLandedUpload(ctx, target, sent)
	if lookupErr != nil {
		return nil, keepCreateMark(created, outcomeUnknownAfter(uploadErr.Error(), lookupErr))
	}
	if adopted {
		return landed, nil
	}
	if created != nil && created.Item != nil && landed != nil && landed.ID == created.Item.ID && landed.Size == 0 {
		removed := tm.removePlaceholder(ctx, target.driveID, landed.ID)
		return nil, &graph.CreatedItemError{Item: created.Item, Err: created.Err, Removed: removed}
	}

	return nil, uploadErr
}

// keepCreateMark returns err as the failure of the create created names, or
// err itself when there was no create. The item stays named, so the caller
// still looks the outcome up by its ID and never reads a failed lookup as
// something else's absence.
func keepCreateMark(created *graph.CreatedItemError, err error) error {
	if created == nil || created.Item == nil || created.Item.ID == "" {
		return err
	}

	return &graph.CreatedItemError{Item: created.Item, Err: err}
}

// settleUploadedItem turns an upload call's answer into a verified item.
// A completion that carried no item is looked up at the target, because the
// content has landed; an item that does not match what was sent is read back
// once (server processing can briefly show pre-commit facts) and the upload
// fails if it still does not match. A lookup that fails leaves the outcome
// unknown (uploadOutcomeUnknownError), and after a create the failure still
// names the created item: without the mark, a 404 from that lookup read in
// sync as the create's parent being gone.
func (tm *TransferManager) settleUploadedItem(
	ctx context.Context, target uploadTarget, sent uploadedContent, localPath string, item *graph.Item, uploadErr error,
) (*graph.Item, error) {
	var created *graph.CreatedItemError
	if errors.As(uploadErr, &created) && created.Item != nil && created.Item.ID != "" {
		// The create made this item: look the outcome up by its ID, never
		// by a name that a variant spelling could also match (M2).
		target = uploadTarget{driveID: target.driveID, itemID: created.Item.ID}
	}

	if uploadErr != nil {
		if graph.IsFinalFragmentUncertain(uploadErr) {
			return tm.settleUncertainFinalFragment(ctx, target, sent, created, uploadErr)
		}

		if !errors.Is(uploadErr, graph.ErrUploadCompletedWithoutItem) {
			return nil, uploadErr
		}

		item = nil
	}

	if item == nil || item.ID == "" {
		looked, err := tm.lookupUploadTarget(ctx, target)
		tm.logger.Debug("the upload completed without its item, looked it up",
			slog.String("path", localPath),
			slog.Bool("found", err == nil),
		)
		if err != nil {
			const answer = "sending the file: the upload completed without the item"
			return nil, keepCreateMark(created, outcomeUnknownAfter(answer, err))
		}

		item = looked
	}

	switch verifyTransfer(sent, item) {
	case transferVerified:
		return item, nil
	case transferEnrichedKnown:
		// Debug only: SharePoint rewrites these on every upload, with
		// nothing for the user to do. The baseline records the stored facts
		// per side, so the next pass is quiet.
		tm.logger.Debug("OneDrive enriched the uploaded file",
			slog.String("path", localPath),
			slog.String("local_hash", sent.quickXorHash),
			slog.String("remote_hash", item.QuickXorHash),
		)

		return item, nil
	case transferMismatch:
	}

	reread, err := tm.lookupUploadTarget(ctx, uploadTarget{driveID: target.driveID, itemID: item.ID})
	if err == nil && verifyTransfer(sent, reread) != transferMismatch {
		tm.logger.Debug("the uploaded file matches on a second read",
			slog.String("path", localPath),
			slog.String("item_id", reread.ID),
			slog.String("first_hash", item.QuickXorHash),
			slog.String("remote_hash", reread.QuickXorHash),
		)

		return reread, nil
	}

	tm.logger.Debug("upload verification failed",
		slog.String("path", localPath),
		slog.Int64("local_size", sent.size),
		slog.Int64("remote_size", item.Size),
		slog.String("local_hash", sent.quickXorHash),
		slog.String("remote_hash", item.QuickXorHash),
		slog.Any("reread_error", err),
	)

	return nil, fmt.Errorf("%w (sent %s, OneDrive has %s)",
		ErrUploadVerificationFailed, humanunit.Size(sent.size), humanunit.Size(item.Size))
}

// lookupUploadTarget reads the item an upload wrote: by ID, or, for a create,
// by its name in the parent (FindExistingChild: one read of the name, the
// parent's listing only when the read cannot settle it). From the listing it
// takes the child spelled as the upload named it, else the only child of a
// name OneDrive treats as the same; two such children and none spelled so are
// not found. A folder that holds the name is not the upload's file.
func (tm *TransferManager) lookupUploadTarget(ctx context.Context, target uploadTarget) (*graph.Item, error) {
	reader, ok := tm.uploads.(ItemReader)
	if !ok {
		return nil, errors.New("uploader cannot read items back")
	}

	if target.itemID != "" {
		item, err := reader.GetItem(ctx, target.driveID, target.itemID)
		if err != nil {
			return nil, fmt.Errorf("reading item %s: %w", target.itemID, err)
		}

		return item, nil
	}

	child, err := FindExistingChild(ctx, reader, target.driveID, target.parentID, target.name)
	switch {
	case err != nil:
		return nil, fmt.Errorf("looking %q up in parent %s: %w", target.name, target.parentID, err)
	case child.Item == nil:
		return nil, fmt.Errorf("%q is not in its parent folder%s: %w", target.name, child.ambiguity(), graph.ErrNotFound)
	case child.Item.IsFolder:
		return nil, fmt.Errorf("%q is not in its parent folder: %w", target.name, graph.ErrNotFound)
	}

	return child.Item, nil
}
