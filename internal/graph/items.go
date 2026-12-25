package graph

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// listChildrenPageSize is the $top value for ListChildren requests.
// 200 is the maximum allowed by the Graph API for drive item collections.
const listChildrenPageSize = 200

// Timestamp validation bounds — timestamps outside this range are treated as
// unknown and logged. Unknown is represented as the zero time so downstream
// sync code can persist NULL/0 instead of fabricating "now". The lower bound
// is the earliest time OneDrive stores (EarliestFileSystemTime, R-2.10.64):
// a 1901 file the client itself uploaded must read back with its date, not
// as unknown.
const (
	minValidYear = earliestFileSystemYear
	maxValidYear = 2100
)

// ErrInvalidPath is returned when a remote path is empty or has a leading slash.
// These indicate a caller bug — path-based API methods require a relative path
// without leading slashes. For root, callers should use the ID-based methods instead.
var ErrInvalidPath = errors.New("graph: invalid remote path (empty or has leading slash)")

// validateRemotePath rejects empty paths and paths with a leading slash.
// Both produce malformed Graph API URLs (e.g. "/drives/d/root:/:" or "/drives/d/root://foo:").
func validateRemotePath(remotePath string) error {
	if remotePath == "" || strings.HasPrefix(remotePath, "/") {
		return ErrInvalidPath
	}

	return nil
}

// encodePathSegments URL-encodes each segment of a slash-separated path.
// Characters like #, ?, %, and spaces are encoded per-segment so the
// resulting path is safe for interpolation into Graph API URLs.
func encodePathSegments(path string) string {
	segments := strings.Split(path, "/")
	for i, seg := range segments {
		segments[i] = url.PathEscape(seg)
	}

	return strings.Join(segments, "/")
}

// routeIDRefusedChars are the characters a drive or site ID may not hold to
// go into a route as it is: each would change the request it went into ("/"
// a segment, "?" the query, "#" the fragment, "%" an escape). The set does
// not start with "/", so the route-format source checks never read it as a
// route.
const routeIDRefusedChars = "?#%/"

// errRouteID is a drive or site ID a route cannot carry: empty, or holding
// one of routeIDRefusedChars. No ID OneDrive answers is known to be either,
// so a refusal is a bug or a malformed answer upstream, and no request is
// sent for it.
var errRouteID = errors.New("graph: ID cannot go into a route")

// checkRouteID refuses an ID that is empty or would change the request it
// goes into.
func checkRouteID(kind, id string) error {
	if id == "" {
		return fmt.Errorf("%w: empty %s ID", errRouteID, kind)
	}
	if strings.ContainsAny(id, routeIDRefusedChars) {
		return fmt.Errorf("%w: %s ID %q holds one of %q", errRouteID, kind, id, routeIDRefusedChars)
	}

	return nil
}

// driveRoute is the route of the drive driveID followed by rest. Every route
// of a drive starts here. The drive ID goes in as it is, never escaped: a
// Business drive ID holds "!", Graph's documentation shows drive IDs in paths
// only in that raw form, and what Graph does with "%21" in the drive segment
// is not known. An ID the raw form cannot carry safely is refused instead.
func driveRoute(driveID driveid.ID, rest string) (string, error) {
	if err := checkRouteID("drive", driveID.String()); err != nil {
		return "", err
	}

	return "/drives/" + driveID.String() + rest, nil
}

// siteRoute is the route of the SharePoint site siteID followed by rest. A
// site ID holds commas ("host,siteCollectionID,webID") and goes in as it is,
// by driveRoute's rule.
func siteRoute(siteID, rest string) (string, error) {
	if err := checkRouteID("site", siteID); err != nil {
		return "", err
	}

	return "/sites/" + siteID + rest, nil
}

// itemRoute is the route of the item itemID of driveID, followed by rest: an
// action ("/children", "/content"), a path below the item, or nothing. The
// item ID goes in escaped as one path segment, as a name does: a Personal item
// ID holds "!", and every route that names an item by its ID builds it here.
// The drive ID goes in by driveRoute's rule.
func itemRoute(driveID driveid.ID, itemID, rest string) (string, error) {
	return driveRoute(driveID, "/items/"+url.PathEscape(itemID)+rest)
}

// driveItemResponse mirrors the Graph API driveItem JSON exactly.
// Unexported — callers use Item via toItem() normalization.
type driveItemResponse struct {
	ID                   string               `json:"id"`
	Name                 string               `json:"name"`
	Size                 int64                `json:"size"`
	ETag                 string               `json:"eTag"`
	CreatedDateTime      string               `json:"createdDateTime"`
	LastModifiedDateTime string               `json:"lastModifiedDateTime"`
	FileSystemInfo       *fileSystemInfoFacet `json:"fileSystemInfo"`
	ParentReference      *parentRef           `json:"parentReference"`
	File                 *fileFacet           `json:"file"`
	Folder               *folderFacet         `json:"folder"`
	Root                 *json.RawMessage     `json:"root"`
	Deleted              *json.RawMessage     `json:"deleted"`
	Package              *json.RawMessage     `json:"package"`
	Bundle               *json.RawMessage     `json:"bundle"`
	Malware              *json.RawMessage     `json:"malware"`
	DownloadURL          string               `json:"@microsoft.graph.downloadUrl"`
	SpecialFolder        *specialFolderFacet  `json:"specialFolder"`
	RemoteItem           *remoteItemFacet     `json:"remoteItem"`
	Shared               *sharedFacet         `json:"shared"`
}

// fileSystemInfoFacet is the client-reported timestamps facet. Its
// lastModifiedDateTime is the file's own mtime; the top-level one is the
// server's, which a rename or move can bump.
type fileSystemInfoFacet struct {
	LastModifiedDateTime string `json:"lastModifiedDateTime"`
}

type specialFolderFacet struct {
	Name string `json:"name"`
}

type parentRef struct {
	ID        string `json:"id"`
	DriveID   string `json:"driveId"`
	DriveType string `json:"driveType"`
	Path      string `json:"path"`
}

type fileFacet struct {
	MimeType string     `json:"mimeType"`
	Hashes   *hashFacet `json:"hashes"`
}

type hashFacet struct {
	QuickXorHash string `json:"quickXorHash"`
}

// folderFacet says by its presence that the item is a folder.
type folderFacet struct{}

type remoteItemFacet struct {
	ID              string            `json:"id"`
	ParentReference *parentRef        `json:"parentReference"`
	Folder          *folderFacet      `json:"folder"`
	CreatedBy       *identitySetFacet `json:"createdBy"`
	Shared          *sharedFacet      `json:"shared"`
}

// identitySetFacet represents the createdBy/lastModifiedBy identity set
// in Graph API responses. Reuses sharedUserFacet for the user — the API
// returns displayName and email (undocumented but works on both personal
// and business accounts, confirmed via live testing 2026-03-06).
type identitySetFacet struct {
	User *sharedUserFacet `json:"user"`
}

type sharedFacet struct {
	Owner    *sharedOwnerFacet `json:"owner"`
	SharedBy *sharedOwnerFacet `json:"sharedBy"`
}

type sharedOwnerFacet struct {
	User *sharedUserFacet `json:"user"`
}

type sharedUserFacet struct {
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
}

type listChildrenResponse struct {
	Value    []driveItemResponse `json:"value"`
	NextLink string              `json:"@odata.nextLink"`
}

type createFolderRequest struct {
	Name             string      `json:"name"`
	Folder           folderFacet `json:"folder"`
	ConflictBehavior string      `json:"@microsoft.graph.conflictBehavior"`
}

type moveItemRequest struct {
	ParentReference *moveParentRef  `json:"parentReference,omitempty"`
	Name            string          `json:"name,omitempty"`
	FileSystemInfo  *fileSystemInfo `json:"fileSystemInfo,omitempty"`
}

type moveParentRef struct {
	ID string `json:"id"`
}

// personalItemID is an item ID of a Personal drive: the drive's ID, "!" and the item's own.
var personalItemID = regexp.MustCompile(`^[0-9A-Fa-f]{1,16}!`)

// itemID is an item ID as an answer spells it, in the one spelling the client knows it
// by. The drive ID at the front of a Personal item ID is reported to come in either
// letter case for the same item (graph-api-quirks.md). It goes in uppercase: every item
// ID recorded from OneDrive is spelled so, and every request known to work sent it so.
// The rest of the ID, and an ID of another form, stays as it is.
func itemID(answered string) string {
	drive := personalItemID.FindString(answered)

	return strings.ToUpper(drive) + answered[len(drive):]
}

// toItem normalizes a Graph API driveItem response into our Item type.
func (d *driveItemResponse) toItem(logger *slog.Logger) Item {
	item := Item{
		ID:        itemID(d.ID),
		Name:      d.Name,
		Size:      d.Size,
		ETag:      d.ETag,
		IsFolder:  d.Folder != nil,
		IsRoot:    d.Root != nil,
		IsDeleted: d.Deleted != nil,
		IsPackage: d.Package != nil,
		IsBundle:  d.Bundle != nil,
		// Delta may send a sparse update without the facet that says what the
		// item is; without this flag it read as a file, and a folder's sparse
		// update planned a folder-to-file type change.
		TypeFacetMissing: d.Deleted == nil && d.File == nil && d.Folder == nil && d.Root == nil &&
			d.Package == nil && d.Bundle == nil && d.RemoteItem == nil,
		// The facet's body (a description) is advisory; its presence is
		// the documented signal that OneDrive's scan flagged the content.
		MalwareDetected: d.Malware != nil,
		DownloadURL:     DownloadURL(d.DownloadURL),
	}

	if d.SpecialFolder != nil {
		item.SpecialFolderName = d.SpecialFolder.Name
	}

	// Normalize DriveID via driveid.New — lowercase + zero-pad for short IDs.
	// Graph API returns inconsistent casing across endpoints (graph-api-quirks.md).
	//
	// Both DriveID and ParentDriveID come from parentReference.driveId — the
	// Graph API only provides one drive identifier per item. For same-drive
	// items these are always equal. Cross-drive resolution (e.g. shared items)
	// happens at a higher layer (sync's resolveParentDriveID).
	if d.ParentReference != nil {
		item.DriveID = driveid.New(d.ParentReference.DriveID)
		item.ParentID = itemID(d.ParentReference.ID)
		item.ParentPath, item.ParentPathKnown = parseParentReferencePath(d.ParentReference.Path, logger)
		item.ParentDriveID = driveid.New(d.ParentReference.DriveID)
		item.ParentDriveType = d.ParentReference.DriveType
	}

	// File hashes — nil-safe at each level
	if d.File != nil {
		item.MimeType = d.File.MimeType

		if d.File.Hashes != nil {
			item.QuickXorHash = d.File.Hashes.QuickXorHash
		}
	}

	// Remote item metadata for embedded shared-folder items surfaced by Graph.
	if d.RemoteItem != nil {
		item.RemoteItemID = itemID(d.RemoteItem.ID)
		item.RemoteIsFolder = d.RemoteItem.Folder != nil
		if d.RemoteItem.ParentReference != nil {
			item.RemoteDriveID = driveid.New(d.RemoteItem.ParentReference.DriveID).String()
		}
	}

	// Shared owner identity — see resolveSharedOwner for fallback chain.
	item.SharedOwnerName, item.SharedOwnerEmail = d.resolveSharedOwner()

	// Timestamps: an empty or invalid one stays unknown, the zero time.
	// Deleted items routinely have empty timestamps (known OneDrive API behavior),
	// so we log at DEBUG instead of WARN to avoid noise.
	item.CreatedAt = parseTimestamp(d.CreatedDateTime, "createdDateTime", d.ID, logger)
	item.ModifiedAt = d.modifiedAt(logger)

	return item
}

// parseParentReferencePath converts Graph's parentReference.path into a path
// relative to the drive root, verbatim. Graph returns an absolute API prefix
// ("/drives/{id}/root:") followed by the parent's names exactly as stored:
// live probe L-32 (Personal) found folders named `a b`, `a%b`, `a%20b`,
// `a#b`, `ä`, `a+b`, `a&b` and `a'b` unencoded in the create answer, GET and
// delta alike. Decoding the path turned a folder literally named `a%20b`
// into `a b` and misplaced its children. ':' cannot occur in a OneDrive
// name, so the "/root:" marker is unambiguous.
func parseParentReferencePath(rawPath string, logger *slog.Logger) (string, bool) {
	if rawPath == "" {
		return "", false
	}

	_, rootRelativePath, found := strings.Cut(rawPath, "/root:")
	if !found {
		logger.Debug("parentReference.path missing root marker, ignoring",
			slog.String("path", redactShareLink(rawPath)),
		)

		return "", false
	}

	return strings.TrimPrefix(rootRelativePath, "/"), true
}

// resolveSharedOwner extracts sharer identity using a four-level fallback chain:
//  1. remoteItem.shared.sharedBy (correct semantics: who shared it)
//  2. remoteItem.shared.owner
//  3. remoteItem.createdBy
//  4. top-level shared.owner
//
// Graph shared-item responses return the most reliable identity under
// remoteItem.shared rather than the top-level shared facet, confirmed via
// live API testing on personal accounts (2026-03-06).
func (d *driveItemResponse) resolveSharedOwner() (name, email string) {
	switch {
	case d.RemoteItem != nil && d.RemoteItem.Shared != nil && d.RemoteItem.Shared.SharedBy != nil &&
		d.RemoteItem.Shared.SharedBy.User != nil:
		return d.RemoteItem.Shared.SharedBy.User.DisplayName, d.RemoteItem.Shared.SharedBy.User.Email
	case d.RemoteItem != nil && d.RemoteItem.Shared != nil && d.RemoteItem.Shared.Owner != nil &&
		d.RemoteItem.Shared.Owner.User != nil:
		return d.RemoteItem.Shared.Owner.User.DisplayName, d.RemoteItem.Shared.Owner.User.Email
	case d.RemoteItem != nil && d.RemoteItem.CreatedBy != nil && d.RemoteItem.CreatedBy.User != nil:
		return d.RemoteItem.CreatedBy.User.DisplayName, d.RemoteItem.CreatedBy.User.Email
	case d.Shared != nil && d.Shared.Owner != nil && d.Shared.Owner.User != nil:
		return d.Shared.Owner.User.DisplayName, d.Shared.Owner.User.Email
	default:
		return "", ""
	}
}

// modifiedAt prefers fileSystemInfo.lastModifiedDateTime, the file's own
// modification time, over the top-level lastModifiedDateTime, which records
// when the server last changed the item: renames and moves bump it, so a
// hashless item looked changed after every rename and a download stamped
// the server's time on the local file. The top level is the fallback
// for items without the facet.
func (d *driveItemResponse) modifiedAt(logger *slog.Logger) time.Time {
	if d.FileSystemInfo != nil && d.FileSystemInfo.LastModifiedDateTime != "" {
		if t := parseTimestamp(d.FileSystemInfo.LastModifiedDateTime, "fileSystemInfo.lastModifiedDateTime", d.ID, logger); !t.IsZero() {
			return t
		}
	}

	return parseTimestamp(d.LastModifiedDateTime, "lastModifiedDateTime", d.ID, logger)
}

// parseTimestamp parses an RFC3339 timestamp and validates the year range.
// Invalid, missing, JSON-null-decoded, or out-of-range timestamps remain
// unknown and are represented as the zero time instead of fabricating a
// current timestamp.
// Anomalies are logged at Debug for every item: the user cannot act on a
// field Microsoft returned, and the same unchanged item reappears in every
// delta or listing, so a Warn would repeat on each pass. Downstream sync
// already treats an unknown timestamp as unset state.
func parseTimestamp(raw, field, itemID string, logger *slog.Logger) time.Time {
	logFunc := logger.Debug

	if raw == "" {
		logFunc("empty timestamp, leaving unknown",
			slog.String("field", field),
			slog.String("item_id", itemID),
		)

		return time.Time{}
	}

	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		logFunc("invalid timestamp, leaving unknown",
			slog.String("field", field),
			slog.String("item_id", itemID),
			slog.String("raw", raw),
			slog.Any("error", err),
		)

		return time.Time{}
	}

	if t.Year() < minValidYear || t.Year() > maxValidYear {
		logFunc("timestamp out of valid range, leaving unknown",
			slog.String("field", field),
			slog.String("item_id", itemID),
			slog.String("raw", raw),
		)

		return time.Time{}
	}

	return t
}
