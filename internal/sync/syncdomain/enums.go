// Sync-domain enums and shared value vocabulary.

package syncdomain

import (
	"database/sql/driver"
	"fmt"
)

// string constants for enum serialization (shared by String() and Parse*).
// StrFile, StrFolder and StrRoot are exported for the packages that spell item
// types.
const (
	StrFile   = "file"
	StrFolder = "folder"
	StrRoot   = "root"
)

// ItemType classifies the kind of item (file, folder, or drive root).
// Stored as TEXT in SQLite ("file"/"folder"/"root").
type ItemType int

const (
	ItemTypeFile ItemType = iota
	ItemTypeFolder
	ItemTypeRoot
)

func (t ItemType) String() string {
	switch t {
	case ItemTypeFile:
		return StrFile
	case ItemTypeFolder:
		return StrFolder
	case ItemTypeRoot:
		return StrRoot
	default:
		return fmt.Sprintf("ItemType(%d)", int(t))
	}
}

// Scan implements sql.Scanner so database/sql can scan a TEXT column
// directly into an ItemType field. This eliminates manual ParseItemType
// calls at every consumption point.
func (t *ItemType) Scan(src any) error {
	s, ok := src.(string)
	if !ok {
		return fmt.Errorf("syncdomain: ItemType.Scan: expected string, got %T", src)
	}

	parsed, err := ParseItemType(s)
	if err != nil {
		return err
	}

	*t = parsed

	return nil
}

// Value implements driver.Valuer so database/sql can bind an ItemType
// field as a TEXT parameter in SQL statements.
func (t ItemType) Value() (driver.Value, error) {
	return t.String(), nil
}

// ParseItemType converts a database TEXT value to ItemType.
func ParseItemType(s string) (ItemType, error) {
	switch s {
	case StrFile:
		return ItemTypeFile, nil
	case StrFolder:
		return ItemTypeFolder, nil
	case StrRoot:
		return ItemTypeRoot, nil
	default:
		return ItemTypeFile, fmt.Errorf("syncdomain: unknown item type %q", s)
	}
}

// SyncMode controls the directionality of synchronization.
type SyncMode int

const (
	SyncBidirectional SyncMode = iota
	SyncDownloadOnly
	SyncUploadOnly
)

func (m SyncMode) String() string {
	switch m {
	case SyncBidirectional:
		return "bidirectional"
	case SyncDownloadOnly:
		return "download-only"
	case SyncUploadOnly:
		return "upload-only"
	default:
		return fmt.Sprintf("SyncMode(%d)", int(m))
	}
}
