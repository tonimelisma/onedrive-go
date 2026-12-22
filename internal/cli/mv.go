package cli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
)

func newMvCmd() *cobra.Command {
	var force bool

	cmd := &cobra.Command{
		Use:   "mv <source> <dest>",
		Short: "Move or rename a file or folder",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runMv(cmd, args, force)
		},
	}

	cmd.Flags().BoolVarP(&force, "force", "f", false, "overwrite existing file at destination")

	return cmd
}

// mvJSONOutput is the JSON output schema for the mv command.
type mvJSONOutput struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	ID          string `json:"id"`
}

// destInfo holds the result of resolving a destination path.
type destInfo struct {
	parentID   string
	newName    string
	existingID string // non-empty when force=true and an existing file holds the name
	destIsDir  bool   // true when dest resolved to an existing folder
	// sameItem is true when the destination resolved to the source itself: a
	// rename that changes only letter case or Unicode form (R-1.7.5).
	sameItem bool

	// existingModified is the existing file's modification time, kept when it
	// is renamed aside and back.
	existingModified time.Time
}

// resolveDest resolves a destination path to a destInfo.
// If dest exists and is a folder, the item moves into it keeping sourceName,
// and what holds that name in the folder is what the item would replace.
// If dest doesn't exist, the parent must exist — the item moves there with the new name.
// If a file holds the name, returns an error unless force is true. When force
// is true, existingID is set to the file's ID so the caller can set it aside
// for the operation (replaceDestination).
func resolveDest(
	ctx context.Context,
	session *driveops.MountSession,
	destPath, sourceID, sourceName string,
	force bool,
) (info destInfo, err error) {
	// Attempt 1: does the dest path already exist?
	item, resolveErr := session.ResolveItem(ctx, destPath)
	if resolveErr == nil {
		// OneDrive resolves names without regard to letter case or Unicode
		// form, so `mv Report.txt report.txt` finds the source itself at the
		// destination. That is a rename in place to the requested spelling,
		// not a collision, and needs no --force (R-1.7.5).
		if item.ID == sourceID {
			_, destName := driveops.SplitParentAndName(destPath)
			if destName == "" {
				destName = sourceName
			}

			return destInfo{parentID: item.ParentID, newName: destName, sameItem: true}, nil
		}

		if item.IsFolder {
			return resolveDestInFolder(ctx, session, item.ID, destPath, sourceID, sourceName, force)
		}

		return replaceExistingFile(item, item.ParentID, destPath, force)
	}

	// Attempt 2: if not found, split into parent + name and resolve parent.
	if !errors.Is(resolveErr, graph.ErrNotFound) {
		return destInfo{}, newRemoteOpError("resolving destination", destPath, resolveErr)
	}

	parentPath, destName := driveops.SplitParentAndName(destPath)

	parentItem, parentErr := session.ResolveItem(ctx, parentPath)
	if parentErr != nil {
		return destInfo{}, newRemoteOpError("resolving destination parent", parentPath, parentErr)
	}

	if !parentItem.IsFolder {
		return destInfo{}, fmt.Errorf("destination parent %q is not a folder", parentPath)
	}

	return destInfo{parentID: parentItem.ID, newName: destName}, nil
}

// resolveDestInFolder resolves a move or copy into the folder folderPath. A
// lookup that finds nothing there leaves the name to OneDrive, whose answer is
// the last word anyway.
func resolveDestInFolder(
	ctx context.Context, session *driveops.MountSession, folderID, folderPath, sourceID, sourceName string, force bool,
) (destInfo, error) {
	into := destInfo{parentID: folderID, newName: sourceName, destIsDir: true}
	childPath := joinDisplayPath(folderPath, sourceName)
	child, err := session.ResolveItem(ctx, childPath)
	switch {
	case errors.Is(err, graph.ErrNotFound):
		return into, nil
	case err != nil:
		return destInfo{}, newRemoteOpError("resolving destination", childPath, err)
	case child.ID == sourceID:
		// Already there: a move that changes nothing.
		return into, nil
	case child.IsFolder:
		return destInfo{}, fmt.Errorf("destination %q already exists (folder)", childPath)
	}

	dest, err := replaceExistingFile(child, folderID, childPath, force)
	dest.destIsDir = err == nil

	return dest, err
}

// replaceExistingFile is the destination that replaces existing, the file at
// existingPath in the folder parentID, which takes force.
func replaceExistingFile(existing *graph.Item, parentID, existingPath string, force bool) (destInfo, error) {
	if !force {
		return destInfo{}, fmt.Errorf("destination %q already exists (file); use --force to overwrite", existingPath)
	}
	if parentID == "" {
		return destInfo{}, fmt.Errorf("destination %q has no parent reference; cannot overwrite", existingPath)
	}

	return destInfo{
		parentID: parentID, newName: existing.Name, existingID: existing.ID, existingModified: existing.ModifiedAt,
	}, nil
}

// movesFolderIntoItself reports whether the move would put a folder inside
// its own subtree. A destination that resolved to the folder itself is a
// rename in place, which the name-equivalent path check would otherwise
// mistake for a move into itself (R-1.7.5).
func movesFolderIntoItself(sourceItem *graph.Item, sourcePath, destPath string, dest destInfo) bool {
	return sourceItem.IsFolder && !dest.sameItem && isWithinRemotePath(moveTargetPath(destPath, dest), sourcePath)
}

// isSelfReference returns true when --force resolved to the source item itself.
func isSelfReference(sourceID string, dest destInfo) bool {
	return dest.existingID != "" && dest.existingID == sourceID
}

// isNoOpMove returns true when the resolved destination is the same as the source.
func isNoOpMove(dest destInfo, sourceParentID, sourceName string) bool {
	return dest.parentID == sourceParentID && dest.newName == sourceName
}

// emitMoveResult writes the move result as JSON or status text.
func emitMoveResult(cc *CLIContext, sourcePath, displayDest, itemID string) error {
	if cc.Flags.JSON {
		return writeJSONDocument(cc.Output(), mvJSONOutput{
			Source:      printedRemotePath(sourcePath),
			Destination: displayDest,
			ID:          itemID,
		})
	}

	cc.Statusf("Moved %s → %s\n", printedRemotePath(sourcePath), displayDest)

	return nil
}

func runMv(cmd *cobra.Command, args []string, force bool) error {
	sourcePath := args[0]
	destPath := args[1]
	ctx := cmd.Context()
	cc := mustCLIContext(ctx)

	session, err := cc.Session(ctx)
	if err != nil {
		return err
	}

	logger := cc.Logger
	logger.Debug("mv", "source", sourcePath, "dest", destPath)

	sourceItem, err := session.ResolveItem(ctx, sourcePath)
	if err != nil {
		return newRemoteOpError("resolving source", sourcePath, err)
	}

	dest, err := resolveDest(ctx, session, destPath, sourceItem.ID, sourceItem.Name, force)
	if err != nil {
		return err
	}

	// A folder cannot move into itself or its own subtree. Graph rejects it
	// with a bare 400, and with --force the replacement below would first set aside an
	// existing destination inside the source, so refuse before anything runs.
	logger.Debug("mv: destination resolved",
		"source_id", sourceItem.ID,
		"is_folder", sourceItem.IsFolder,
		"dest_parent_id", dest.parentID,
		"dest_name", dest.newName,
		"replaces_id", dest.existingID,
		"into_folder", dest.destIsDir,
		"same_item", dest.sameItem,
		"force", force,
	)
	if movesFolderIntoItself(sourceItem, sourcePath, destPath, dest) {
		return fmt.Errorf("cannot move %s into itself", sourcePath)
	}

	// Check for no-op BEFORE any destructive action (delete or move).
	if isNoOpMove(dest, sourceItem.ParentID, sourceItem.Name) {
		logger.Debug("mv: no-op, source and dest are the same")

		return emitMoveResult(cc, sourcePath, moveTargetPath(destPath, dest), sourceItem.ID)
	}

	// Determine what changed — MoveItem requires at least one of parentID or newName.
	moveParentID := dest.parentID
	moveName := dest.newName

	// If the parent didn't change, don't send it (avoids unnecessary API field).
	if moveParentID == sourceItem.ParentID {
		moveParentID = ""
	}

	// If the name didn't change, don't send it.
	if moveName == sourceItem.Name {
		moveName = ""
	}

	// With --force, an existing destination is set aside, not deleted, until
	// the move has landed. When the existing file is the source itself
	// (two paths to one item) there is nothing to set aside.
	replaced := dest
	if isSelfReference(sourceItem.ID, dest) {
		replaced.existingID = ""
	}

	displayDest := moveTargetPath(destPath, dest)
	var moved *graph.Item
	if force {
		hintAboutLeftoverAside(ctx, cc, session, destPath, dest)
	}

	err = replaceDestination(ctx, cc, session, displayDest, replaced, time.Now(), func() error {
		var moveErr error
		moved, moveErr = session.MoveItem(ctx, sourceItem.ID, moveParentID, moveName, sourceItem.ModifiedAt)
		if moveErr != nil {
			return newRemoteOpError("moving", sourcePath, moveErr)
		}
		return nil
	})
	if err != nil {
		return err
	}

	if _, err := session.WaitPathVisible(ctx, displayDest); err != nil {
		return fmt.Errorf("confirming move to %q visibility: %w", displayDest, err)
	}

	logger.Debug("mv complete", "source", sourcePath, "dest", displayDest, "item_id", moved.ID)

	return emitMoveResult(cc, sourcePath, displayDest, moved.ID)
}

// moveTargetPath is the path the moved item ends up at.
func moveTargetPath(destPath string, dest destInfo) string {
	if dest.destIsDir {
		return joinDisplayPath(destPath, dest.newName)
	}

	return printedRemotePath(destPath)
}

// isWithinRemotePath reports whether target is root or inside it, comparing
// segments under OneDrive's name equivalence (namekey). An empty root is the
// drive root, which holds every path.
func isWithinRemotePath(target, root string) bool {
	r := driveops.CleanRemotePath(root)
	if r == "" {
		return true
	}

	return namekey.OfPath(driveops.CleanRemotePath(target)).HasPrefix(namekey.OfPath(r))
}

// printedRemotePath is the one form in which the file commands print a remote
// path, as text and under --json: cleaned, with one leading slash, whatever
// form it was typed in.
func printedRemotePath(remotePath string) string {
	return "/" + driveops.CleanRemotePath(remotePath)
}

// joinDisplayPath names child inside the remote folder dir with the leading
// slash every other command prints ("/docs/a.txt", never "docs/a.txt").
func joinDisplayPath(dir, child string) string {
	clean := driveops.CleanRemotePath(dir)
	if clean == "" {
		return "/" + child
	}

	return "/" + clean + "/" + child
}
