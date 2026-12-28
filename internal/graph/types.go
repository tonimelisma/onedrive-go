package graph

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// DownloadURL is a pre-authenticated, ephemeral download URL returned by
// the Graph API. It implements slog.LogValuer to prevent accidental logging
// of embedded auth tokens.
type DownloadURL string

// LogValue redacts the URL content when passed to slog, preventing accidental
// exposure of embedded authentication tokens in log output.
func (DownloadURL) LogValue() slog.Value {
	return slog.StringValue("[REDACTED]")
}

// UploadURL is a pre-authenticated, ephemeral upload session URL returned by
// the Graph API. It implements slog.LogValuer to prevent accidental logging
// of embedded auth tokens, mirroring DownloadURL.
type UploadURL string

// LogValue redacts the URL content when passed to slog, preventing accidental
// exposure of embedded authentication tokens in log output.
func (UploadURL) LogValue() slog.Value {
	return slog.StringValue("[REDACTED]")
}

// SocketIONotificationURL is the Graph-returned Socket.IO callback URL used
// to establish outbound websocket monitoring. It carries embedded auth state
// and must never be logged verbatim.
type SocketIONotificationURL string

// LogValue redacts the URL content when passed to slog.
func (SocketIONotificationURL) LogValue() slog.Value {
	return slog.StringValue("[REDACTED]")
}

// Item represents a OneDrive drive item (file, folder, or package).
// Fields are normalized from the Graph API response — callers never see raw API data.
type Item struct {
	ID string
	// Name is as OneDrive has it, never URL-decoded: a file can be called
	// `a%20b.txt`, and `x%2Fy.txt` is no folder with a file.
	Name     string
	DriveID  driveid.ID // the drive the item and its parent are in; zero when Graph omits it
	ParentID string
	// ParentPath is the verbatim root-relative parent path from
	// parentReference.path (not URL-encoded, L-32); empty for root/unknown.
	ParentPath      string
	ParentPathKnown bool   // true when parentReference.path was present and valid, including root
	ParentDriveType string // parentReference.driveType: "personal", "business", "documentLibrary"; empty when Graph omits it
	Size            int64
	ETag            string
	IsFolder        bool
	IsRoot          bool // drive root folder (root facet present in API response)
	IsDeleted       bool
	IsPackage       bool // OneNote packages — sync should skip these
	IsBundle        bool // bundle facet (photo albums and other collections) — sync skips these too
	// TypeFacetMissing marks an item, deleted or not, that carries none of the
	// facets that say what it is (file, folder, root, package, bundle,
	// remoteItem). Its kind is unknown, never "file" by default.
	TypeFacetMissing bool
	MalwareDetected  bool // malware facet present: OneDrive flagged the content and will not serve it
	MimeType         string
	// QuickXorHash is the content hash, base64-encoded, or "" for an item
	// without one (some SharePoint files), whose size is then the evidence.
	// It is the one hash read: the SHA digests OneDrive may give beside it
	// can never equal a local QuickXorHash.
	QuickXorHash      string
	CreatedAt         time.Time
	ModifiedAt        time.Time
	DownloadURL       DownloadURL // pre-authenticated, ephemeral; redacted via LogValue
	SpecialFolderName string      // "vault", "documents", etc.; empty if not a special folder
	RemoteDriveID     string      // normalized owner-side driveId for embedded shared-folder items
	RemoteItemID      string      // from remoteItem.id for embedded shared-folder items
	RemoteIsFolder    bool        // true when remoteItem.folder is present, even if the local placeholder is not a folder
	SharedOwnerName   string      // sharer identity: remoteItem.shared.sharedBy → .owner → .createdBy → shared.owner
	SharedOwnerEmail  string      // sharer email via same fallback chain as SharedOwnerName
}

// HoldsItems reports whether other items can be in this one: the drive's root, a
// folder, or a package. A package, such as a OneNote notebook, has no folder
// facet, and what is in it names it as its parent all the same.
func (i *Item) HoldsItems() bool {
	return i.IsRoot || i.IsFolder || i.IsPackage
}

// kindVault is OneDrive's name of the special folder that is the Personal Vault,
// and the word SpecialKind has for it.
const kindVault = "vault"

// SpecialKind says in one word what an item is that is no ordinary file or
// folder, "" for one that is: "vault" for the Personal Vault, "package" such as a
// OneNote notebook, "bundle" such as an album, or "shortcut" to an item of another
// drive, whether or not OneDrive gives it a folder field too. The CLI prints the
// word.
func (i *Item) SpecialKind() string {
	switch {
	case i.SpecialFolderName == kindVault:
		return kindVault
	case i.IsPackage:
		return "package"
	case i.IsBundle:
		return "bundle"
	case i.IsShortcut():
		return "shortcut"
	default:
		return ""
	}
}

// IsShortcut reports whether an item is a shortcut to an item of another drive.
func (i *Item) IsShortcut() bool {
	return i.RemoteDriveID != "" || i.RemoteItemID != "" || i.RemoteIsFolder
}

// DeltaPage holds one page of delta query results.
type DeltaPage struct {
	Items     []Item
	NextLink  string // non-empty if more pages available
	DeltaLink string // non-empty on final page (use as token for next sync)
	// Path is the path the page was asked at, below the base URL, and
	// NextPath the path NextLink resolves to (empty when it does not): the
	// one key of a page however its link was spelled, which a caller that
	// follows the pages itself checks for a link back to a page it asked for.
	Path     string
	NextPath string
}

// User represents a Microsoft Graph user profile.
type User struct {
	ID          string
	DisplayName string
	// Email is populated from the Graph API `mail` field, falling back to
	// `userPrincipalName` when mail is empty (common on Personal accounts
	// where the mail field is often blank). Business accounts may have
	// different values for mail vs UPN.
	Email string
}

// Drive represents a OneDrive drive.
type Drive struct {
	ID         driveid.ID
	Name       string
	DriveType  string // "personal", "business", "documentLibrary"
	QuotaUsed  int64
	QuotaTotal int64
}

// Site represents a SharePoint site.
type Site struct {
	ID          string
	DisplayName string
	Name        string // URL slug (used in canonical ID construction)
	WebURL      string
}

// Organization represents a work or school account's organizational membership.
type Organization struct {
	DisplayName string
}

// UploadSession represents an in-progress resumable upload.
type UploadSession struct {
	UploadURL      UploadURL // pre-authenticated, ephemeral; redacted via LogValue
	ExpirationTime time.Time
	// ItemID is the item the session writes. CreatedETag is set when the
	// session belongs to a file this client just created (CreateUploadSession):
	// the eTag of that empty item, which a cleanup or a resume can condition on.
	ItemID      string
	CreatedETag string
}

// UploadSessionStatus represents the current state of a resumable upload session.
// Returned by QueryUploadSession to determine which byte ranges have been accepted.
type UploadSessionStatus struct {
	UploadURL          UploadURL // pre-authenticated, ephemeral; redacted via LogValue
	ExpirationTime     time.Time
	NextExpectedRanges []string // e.g., ["0-", "327680-"]
}

// SocketIOEndpoint is the Graph subscription/socketIo response used to start
// outbound near-real-time change monitoring for a drive root.
type SocketIOEndpoint struct {
	NotificationURL SocketIONotificationURL
	ExpirationTime  time.Time
}
