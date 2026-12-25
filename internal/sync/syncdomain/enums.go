// Sync-domain enums and shared value vocabulary.

package syncdomain

import (
	"database/sql/driver"
	"fmt"
)

// string constants for enum serialization (shared by String() and Parse*).
// Most are used only in this file; StrFile, StrFolder and StrRoot are
// exported for the packages that spell item types, and StrDownload with them
// so the action-type group reads as one set.
const (
	StrFile         = "file"
	StrFolder       = "folder"
	StrRoot         = "root"
	StrDownload     = "download"
	strUpload       = "upload"
	strLocalDelete  = "local_delete"
	strRemoteDelete = "remote_delete"
	strLocalMove    = "local_move"
	strRemoteMove   = "remote_move"
	strFolderCreate = "folder_create"
	strConflictCopy = "conflict_copy"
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

// ActionType classifies what the executor should do for a given action.
type ActionType int

const (
	ActionDownload ActionType = iota
	ActionUpload
	ActionLocalDelete
	ActionRemoteDelete
	ActionLocalMove
	ActionRemoteMove
	ActionFolderCreate
	ActionConflictCopy
)

func (a ActionType) String() string {
	switch a {
	case ActionDownload:
		return StrDownload
	case ActionUpload:
		return strUpload
	case ActionLocalDelete:
		return strLocalDelete
	case ActionRemoteDelete:
		return strRemoteDelete
	case ActionLocalMove:
		return strLocalMove
	case ActionRemoteMove:
		return strRemoteMove
	case ActionFolderCreate:
		return strFolderCreate
	case ActionConflictCopy:
		return strConflictCopy
	default:
		return fmt.Sprintf("ActionType(%d)", int(a))
	}
}

// IsMember reports whether a is one of the constants above. The exhaustive
// linter holds this switch, like every other switch on the action type, to
// every member, so lint passes only once a new member is decided everywhere.
func (a ActionType) IsMember() bool {
	switch a {
	case ActionDownload, ActionUpload, ActionLocalDelete, ActionRemoteDelete,
		ActionLocalMove, ActionRemoteMove, ActionFolderCreate, ActionConflictCopy:
		return true
	default:
		return false
	}
}

// parseActionType converts the SQLite wire value back into an ActionType.
func parseActionType(s string) (ActionType, error) {
	switch s {
	case StrDownload:
		return ActionDownload, nil
	case strUpload:
		return ActionUpload, nil
	case strLocalDelete:
		return ActionLocalDelete, nil
	case strRemoteDelete:
		return ActionRemoteDelete, nil
	case strLocalMove:
		return ActionLocalMove, nil
	case strRemoteMove:
		return ActionRemoteMove, nil
	case strFolderCreate:
		return ActionFolderCreate, nil
	case strConflictCopy:
		return ActionConflictCopy, nil
	default:
		return 0, fmt.Errorf("syncdomain: invalid ActionType %q", s)
	}
}

// Scan implements sql.Scanner for ActionType TEXT columns.
func (a *ActionType) Scan(src any) error {
	s, ok := src.(string)
	if !ok {
		return fmt.Errorf("syncdomain: ActionType.Scan: expected string, got %T", src)
	}

	parsed, err := parseActionType(s)
	if err != nil {
		return err
	}

	*a = parsed

	return nil
}

// Value implements driver.Valuer for ActionType TEXT columns. A value outside
// the enum is refused, so no store row can carry one.
func (a ActionType) Value() (driver.Value, error) {
	if !a.IsMember() {
		return nil, fmt.Errorf("syncdomain: invalid ActionType %d", a)
	}

	return a.String(), nil
}
