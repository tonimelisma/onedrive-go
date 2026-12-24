package e2e

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// This file has no build tags, so its rules are tested in the untagged quick
// lane against a fake server; requireShortcutFixture runs them live.
//
// A live test of a shared folder needs a shortcut to it ("Add shortcut to My
// files"): an item of the user's own drive whose remoteItem names the shared
// folder. OneDrive makes none on request on a personal account
// (graph-api-quirks.md, "Making A Shortcut"), so a person adds each once and
// the suite must never lose it: shortcutKeeper only moves and renames it.

const (
	// movedShortcutPrefix starts the name a test renames the shortcut to, and
	// shortcutFolderPrefix that of the folder a test moves it into. Neither is
	// a name the preflight scrub deletes (isE2EArtifactName).
	movedShortcutPrefix  = "test-shortcut-"
	shortcutFolderPrefix = "test-folder-of-shortcut-"

	// shortcutLooks looks at the drive, shortcutLookPause apart, are how long
	// a listing may lag: two minutes and what the requests take, since one has
	// missed a shortcut that was there for minutes (LI-20260425-01).
	shortcutLooks     = 24
	shortcutLookPause = 5 * time.Second
)

var (
	errShortcutMissing    = errors.New("the shortcut is missing from the test drive")
	errShortcutNotBack    = errors.New("the shortcut is not confirmed back in the drive's root")
	errShortcutFolderKept = errors.New("a folder a test moved the shortcut into is kept: it is not confirmed empty")
)

func newMovedShortcutName() string {
	return fmt.Sprintf("%s%d", movedShortcutPrefix, time.Now().UnixNano())
}

func newShortcutFolderName() string {
	return fmt.Sprintf("%s%d", shortcutFolderPrefix, time.Now().UnixNano())
}

// shortcutTarget is the shared folder on its owner's drive.
type shortcutTarget struct {
	driveID string
	itemID  string
}

// shortcutKeeper keeps the one shortcut to a shared folder in the root of the
// user's own drive, under its fixture's name. It knows the shortcut by its
// target, never by a name, and changes it only by its own item ID. The one
// thing it deletes is an empty folder a test had moved the shortcut into.
type shortcutKeeper struct {
	drive  *ownDrive
	target shortcutTarget
	name   string
}

// keptShortcut is the shortcut, in its place.
type keptShortcut struct {
	id     string
	rootID string
	// isMoved says that OneDrive answered a move to its place with success.
	isMoved bool
	// answers are the errors met on the way, for the test's debug log.
	answers []string
}

// isShortcut reports a shortcut to the shared folder. An item with its
// target's ID is none to touch: a request for it could reach the folder.
func (k *shortcutKeeper) isShortcut(item *ownDriveItem) bool {
	remote := item.RemoteItem

	return remote != nil && item.ID != "" && !strings.EqualFold(item.ID, remote.ID) &&
		strings.EqualFold(remote.ID, k.target.itemID) &&
		driveid.New(remote.ParentReference.DriveID).Equal(driveid.New(k.target.driveID))
}

func (k *shortcutKeeper) pick(items []ownDriveItem) *ownDriveItem {
	for i := range items {
		if k.isShortcut(&items[i]) {
			return &items[i]
		}
	}

	return nil
}

// restore finds the shortcut wherever it is on the drive, puts it in the root
// under its name if it is not there, and returns once the root's listing shows
// it so. The delta and the listing can each lag: the shortcut is missing only
// when neither has shown it, and in its place only when the delta does not say
// otherwise or OneDrive has answered the move with success.
func (k *shortcutKeeper) restore(ctx context.Context) (keptShortcut, error) {
	var kept keptShortcut
	var lastErr error
	for look := range shortcutLooks {
		if look > 0 {
			if err := k.drive.pause(ctx, shortcutLookPause); err != nil {
				return kept, fmt.Errorf("%w: %w", errShortcutNotBack, errors.Join(lastErr, err))
			}
		}
		isBack, err := k.restoreOnce(ctx, &kept)
		if isBack {
			return kept, nil
		}
		lastErr = err
		if err != nil {
			kept.answers = append(kept.answers, err.Error())
		}
	}
	if kept.id == "" && lastErr == nil {
		return kept, errShortcutMissing
	}
	if lastErr != nil {
		return kept, fmt.Errorf("%w: %w", errShortcutNotBack, lastErr)
	}

	return kept, errShortcutNotBack
}

func (k *shortcutKeeper) restoreOnce(ctx context.Context, kept *keptShortcut) (bool, error) {
	if kept.rootID == "" {
		rootID, err := k.drive.rootID(ctx)
		if err != nil {
			return false, err
		}
		kept.rootID = rootID
	}
	everything, err := k.drive.everything(ctx)
	if err != nil {
		return false, err
	}
	root, err := k.drive.children(ctx, "root")
	if err != nil {
		return false, err
	}

	inDelta, inRoot := k.pick(everything), k.pick(root)
	switch {
	case inDelta != nil:
		kept.id = inDelta.ID
	case inRoot != nil:
		kept.id = inRoot.ID
	default:
		return false, nil
	}

	isMisplaced := inDelta != nil && !strings.EqualFold(inDelta.ParentReference.ID, kept.rootID) ||
		k.isMisnamed(inDelta) || k.isMisnamed(inRoot)
	if isMisplaced && !kept.isMoved {
		return false, k.move(ctx, kept)
	}

	return inRoot != nil && !k.isMisnamed(inRoot), nil
}

func (k *shortcutKeeper) isMisnamed(item *ownDriveItem) bool {
	return item != nil && item.Name != k.name
}

func (k *shortcutKeeper) move(ctx context.Context, kept *keptShortcut) error {
	if err := k.drive.moveToRoot(ctx, kept.id, kept.rootID, k.name); err != nil {
		return fmt.Errorf("put the shortcut back: %w", err)
	}
	kept.isMoved = true

	return nil
}

// tidy is a test's cleanup: restore, then the removal of every folder tests
// moved the shortcut into, a killed run's included.
func (k *shortcutKeeper) tidy(ctx context.Context) error {
	kept, err := k.restore(ctx)
	if err != nil {
		return err
	}

	var lastErr error
	for look := range shortcutLooks {
		if look > 0 {
			if err := k.drive.pause(ctx, shortcutLookPause); err != nil {
				return fmt.Errorf("%w: %w", errShortcutFolderKept, errors.Join(lastErr, err))
			}
		}
		var isTidy bool
		isTidy, lastErr = k.tidyOnce(ctx, &kept)
		if isTidy {
			return nil
		}
	}
	if lastErr != nil {
		return fmt.Errorf("%w: %w", errShortcutFolderKept, lastErr)
	}

	return errShortcutFolderKept
}

// tidyOnce reports whether the root's listing shows no such folder, and
// deletes those a listing shows empty. That listing alone is no proof, since
// it can lag behind a move into the folder, so OneDrive must first have
// answered a move of the shortcut to the root with success.
func (k *shortcutKeeper) tidyOnce(ctx context.Context, kept *keptShortcut) (bool, error) {
	root, err := k.drive.children(ctx, "root")
	if err != nil {
		return false, err
	}
	isTidy := true
	for i := range root {
		folder := &root[i]
		if folder.Folder == nil || folder.RemoteItem != nil || !strings.HasPrefix(folder.Name, shortcutFolderPrefix) {
			continue
		}
		isTidy = false
		if !kept.isMoved {
			if err := k.move(ctx, kept); err != nil {
				return false, err
			}
		}
		held, err := k.drive.children(ctx, itemRoute(folder.ID))
		if err != nil {
			return false, err
		}
		if len(held) > 0 {
			continue
		}
		if err := k.drive.remove(ctx, folder.ID); err != nil {
			return false, fmt.Errorf("remove an empty folder: %w", err)
		}
	}

	return isTidy, nil
}

// missingShortcutText says what a person has to do about a missing shortcut.
// parentRole is the role of the drive it belongs in.
func missingShortcutText(kind shortcutFixtureKind, parentRole string) string {
	stem := shortcutFixtureEnvStem(kind)

	return fmt.Sprintf("the %s shortcut is missing and only a person can add it: signed in to OneDrive's web page as "+
		"%s's account (ONEDRIVE_TEST_SHORTCUT_%s_PARENT_DRIVE), use \"Add shortcut to My files\" on the %s shared folder "+
		"and give the shortcut the name in ONEDRIVE_TEST_SHORTCUT_%s_NAME",
		kind, parentRole, stem, kind, stem)
}

func shortcutFixtureEnvStem(kind shortcutFixtureKind) string {
	switch kind {
	case shortcutFixtureWritable:
		return "WRITABLE"
	case shortcutFixtureReadOnly:
		return "READONLY"
	default:
		return strings.ToUpper(string(kind))
	}
}
