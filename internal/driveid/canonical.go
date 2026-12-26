package driveid

import (
	"encoding"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Drive type constants used in canonical IDs.
const (
	DriveTypePersonal   = "personal"
	DriveTypeBusiness   = "business"
	DriveTypeSharePoint = "sharepoint"
	DriveTypeShared     = "shared"
)

// canonicalIDMaxParts is the maximum number of colon-separated segments in any
// canonical ID format. Both SharePoint (type:account:site:library) and shared
// (type:account:sourceDriveID:sourceItemID) use 4 parts.
const canonicalIDMaxParts = 4

// driveTypes are the type prefixes a canonical ID can have.
func driveTypes() []string {
	return []string{DriveTypeBusiness, DriveTypePersonal, DriveTypeSharePoint, DriveTypeShared}
}

// CanonicalID is a config-level drive identifier with one of four formats:
//
//   - "personal:account"
//   - "business:account"
//   - "sharepoint:account:site:library"
//   - "shared:account:sourceDriveID:sourceItemID"
//
// account is the permanent ID of the account the drive is reached through
// (AccountID).
//
// The zero value (CanonicalID{}) represents an absent canonical ID. Two IDs
// are the same drive exactly when they are ==.
//
// Fields are parsed once at construction time and routed to type-specific
// struct fields — accessors return stored values without re-splitting.
// SharePoint and shared types use different field sets for parts 3-4.
type CanonicalID struct {
	driveType     string // "personal", "business", "sharepoint", "shared"
	accountID     string // permanent account ID (all types)
	site          string // SharePoint only: site name
	library       string // SharePoint only: document library name
	sourceDriveID string // Shared only: source drive ID (e.g., "b!TG9yZW0")
	sourceItemID  string // Shared only: source item ID (e.g., "01ABCDEF")
}

// NewCanonicalID parses and validates a raw canonical ID string. Returns
// an error if the format is invalid (unknown type, no account ID, or wrong
// number of parts for the given type).
//
// Personal and business IDs have exactly two parts; SharePoint and shared ones
// have four, none of them empty. The last part may hold colons itself. Every
// accepted string renders back unchanged (String).
func NewCanonicalID(raw string) (CanonicalID, error) {
	parts := strings.SplitN(raw, ":", canonicalIDMaxParts)
	if len(parts) < 2 || parts[1] == "" {
		return CanonicalID{}, fmt.Errorf("driveid: canonical ID %q must be \"type:account\" format", raw)
	}

	driveType := parts[0]
	if !slices.Contains(driveTypes(), driveType) {
		return CanonicalID{}, fmt.Errorf(
			"driveid: canonical ID %q has unknown type %q (valid: %s)", raw, driveType, strings.Join(driveTypes(), ", "))
	}

	if err := checkAccountID(parts[1]); err != nil {
		return CanonicalID{}, fmt.Errorf("driveid: canonical ID %q: %w", raw, err)
	}

	cid := CanonicalID{
		driveType: driveType,
		accountID: parts[1],
	}

	// Route remaining parts to type-specific fields.
	switch driveType {
	case DriveTypePersonal, DriveTypeBusiness:
		if len(parts) > 2 {
			return CanonicalID{}, fmt.Errorf(
				"driveid: %s canonical ID %q must have exactly 2 parts (type:account), got %d",
				driveType, raw, len(parts))
		}

	case DriveTypeSharePoint:
		if len(parts) != canonicalIDMaxParts || parts[2] == "" || parts[3] == "" {
			return CanonicalID{}, fmt.Errorf(
				"driveid: SharePoint canonical ID %q must name its site and library (sharepoint:account:site:library)", raw)
		}
		cid.site, cid.library = parts[2], parts[3]

	case DriveTypeShared:
		if len(parts) != canonicalIDMaxParts || parts[2] == "" || parts[3] == "" {
			return CanonicalID{}, fmt.Errorf(
				"driveid: shared drive canonical ID %q must name its source "+
					"(shared:account:sourceDriveID:sourceItemID)", raw)
		}
		cid.sourceDriveID, cid.sourceItemID = parts[2], parts[3]
	}

	return cid, nil
}

// MustCanonicalID is like NewCanonicalID but panics on invalid input.
// It panics if the format is invalid (no colon, unknown type, or no account ID).
// Use only in tests and initialization code where the value is known-good.
func MustCanonicalID(raw string) CanonicalID {
	cid, err := NewCanonicalID(raw)
	if err != nil {
		panic(err)
	}

	return cid
}

// Construct builds a canonical ID from separate drive type and account ID parts.
// Returns an error if the resulting ID is invalid.
//
// For SharePoint drives, use ConstructSharePoint() instead — it enforces
// required site and library fields. For shared drives, use ConstructShared().
func Construct(driveType, accountID string) (CanonicalID, error) {
	if driveType == DriveTypeSharePoint {
		return CanonicalID{}, errors.New("driveid: use ConstructSharePoint() for SharePoint drives")
	}

	if driveType == DriveTypeShared {
		return CanonicalID{}, errors.New("driveid: use ConstructShared() for shared drives")
	}

	return NewCanonicalID(driveType + ":" + accountID)
}

// ConstructSharePoint builds a SharePoint canonical ID from separate parts.
// Returns an error if any required field is empty or the type is invalid.
func ConstructSharePoint(accountID, site, library string) (CanonicalID, error) {
	if err := checkAccountID(accountID); err != nil {
		return CanonicalID{}, fmt.Errorf("driveid: SharePoint canonical ID: %w", err)
	}

	if site == "" || library == "" {
		return CanonicalID{}, errors.New("driveid: SharePoint canonical ID requires non-empty site and library")
	}

	return CanonicalID{
		driveType: DriveTypeSharePoint,
		accountID: accountID,
		site:      site,
		library:   library,
	}, nil
}

// ConstructShared builds a shared drive canonical ID from separate parts.
// Returns an error if any required field is empty.
func ConstructShared(accountID, sourceDriveID, sourceItemID string) (CanonicalID, error) {
	if err := checkAccountID(accountID); err != nil {
		return CanonicalID{}, fmt.Errorf("driveid: shared drive canonical ID: %w", err)
	}

	if sourceDriveID == "" || sourceItemID == "" {
		return CanonicalID{}, errors.New("driveid: shared drive canonical ID requires non-empty source drive ID and item ID")
	}

	return CanonicalID{
		driveType:     DriveTypeShared,
		accountID:     accountID,
		sourceDriveID: sourceDriveID,
		sourceItemID:  sourceItemID,
	}, nil
}

// String returns the canonical ID string. The format depends on drive type:
//
//   - personal/business: "type:account"
//   - sharepoint: "type:account:site:library"
//   - shared: "type:account:sourceDriveID:sourceItemID"
func (c CanonicalID) String() string {
	switch c.driveType {
	case "":
		return ""
	case DriveTypeSharePoint:
		return c.driveType + ":" + c.accountID + ":" + c.site + ":" + c.library
	case DriveTypeShared:
		return c.driveType + ":" + c.accountID + ":" + c.sourceDriveID + ":" + c.sourceItemID
	default:
		return c.driveType + ":" + c.accountID
	}
}

// IsZero reports whether this is the zero-value CanonicalID.
func (c CanonicalID) IsZero() bool {
	return c.driveType == ""
}

// DriveType returns the type prefix (e.g., "personal", "business", "sharepoint", "shared").
// Returns empty string for zero-value CanonicalID.
func (c CanonicalID) DriveType() string {
	return c.driveType
}

// AccountID returns the ID of the account the drive is reached through.
// Returns empty string for zero-value CanonicalID.
func (c CanonicalID) AccountID() string {
	return c.accountID
}

// IsPersonal reports whether this is a personal drive.
func (c CanonicalID) IsPersonal() bool {
	return c.driveType == DriveTypePersonal
}

// IsBusiness reports whether this is a business drive.
func (c CanonicalID) IsBusiness() bool {
	return c.driveType == DriveTypeBusiness
}

// IsSharePoint reports whether this is a SharePoint drive.
func (c CanonicalID) IsSharePoint() bool {
	return c.driveType == DriveTypeSharePoint
}

// IsShared reports whether this is a shared drive (folder/item from another user's drive).
func (c CanonicalID) IsShared() bool {
	return c.driveType == DriveTypeShared
}

// Site returns the SharePoint site name from the canonical ID.
// Returns empty string for non-SharePoint drives or zero-value CanonicalID.
func (c CanonicalID) Site() string {
	return c.site
}

// Library returns the SharePoint document library name from the canonical ID.
// Returns empty string for non-SharePoint drives or zero-value CanonicalID.
func (c CanonicalID) Library() string {
	return c.library
}

// SourceDriveID returns the source drive ID for shared drives.
// For "shared:4x4liijxfons:b!TG9yZW0:01ABCDEF" returns "b!TG9yZW0".
// Returns empty string for non-shared drives or zero-value CanonicalID.
func (c CanonicalID) SourceDriveID() string {
	return c.sourceDriveID
}

// SourceItemID returns the source item ID for shared drives.
// For "shared:4x4liijxfons:b!TG9yZW0:01ABCDEF" returns "01ABCDEF".
// Returns empty string for non-shared drives or zero-value CanonicalID.
func (c CanonicalID) SourceItemID() string {
	return c.sourceItemID
}

// MarshalText implements encoding.TextMarshaler.
func (c CanonicalID) MarshalText() ([]byte, error) {
	return []byte(c.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler. The input is validated
// just like NewCanonicalID().
func (c *CanonicalID) UnmarshalText(text []byte) error {
	cid, err := NewCanonicalID(string(text))
	if err != nil {
		return err
	}

	*c = cid

	return nil
}

// Compile-time interface assertions.
var (
	_ encoding.TextMarshaler   = CanonicalID{}
	_ encoding.TextUnmarshaler = (*CanonicalID)(nil)
	_ fmt.Stringer             = CanonicalID{}
)
