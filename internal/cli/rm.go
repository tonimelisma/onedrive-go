package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

func newRmCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "rm <path>",
		Short: "Delete a file or folder (moves to OneDrive recycle bin)",
		Long: `Delete a file or folder on OneDrive. Items are moved to the OneDrive
recycle bin by default and can be restored from the OneDrive web interface.

Folder deletion is recursive — all contents will be deleted.
Use --recursive (-r) to confirm intent when deleting folders.

Use --permanent for permanent deletion (bypasses the recycle bin).`,
		Args: cobra.ExactArgs(1),
		RunE: runRm,
	}

	cmd.Flags().BoolP("recursive", "r", false, "confirm recursive folder deletion")
	cmd.Flags().Bool("permanent", false, "permanently delete instead of moving to the recycle bin")

	return cmd
}

// rmJSONOutput is the JSON output schema for the rm command.
type rmJSONOutput struct {
	Deleted string `json:"deleted"`
}

func runRm(cmd *cobra.Command, args []string) error {
	remotePath := args[0]
	ctx := cmd.Context()
	cc := mustCLIContext(ctx)

	session, err := cc.Session(ctx)
	if err != nil {
		return err
	}

	logger := cc.Logger
	logger.Debug("rm", "path", remotePath)

	item, err := session.ResolveDeleteTarget(ctx, remotePath)
	if err != nil {
		return newRemoteOpError("resolving", remotePath, err)
	}

	// The drive root is never a delete target. Without this, "rm /" answered
	// that it needed -r, as if "rm -r /" were a way to empty the drive.
	if item.IsRoot {
		return fmt.Errorf("refusing to delete the drive root %q; delete the items inside it instead", remotePath)
	}

	// Require --recursive for folder deletion.
	recursive, err := cmd.Flags().GetBool("recursive")
	if err != nil {
		return fmt.Errorf("read --recursive flag: %w", err)
	}

	if item.IsFolder && !recursive {
		return fmt.Errorf("cannot delete folder %q without --recursive (-r) flag", remotePath)
	}

	permanent, err := cmd.Flags().GetBool("permanent")
	if err != nil {
		return fmt.Errorf("read --permanent flag: %w", err)
	}

	if err := executeRmDelete(ctx, session, item.ID, remotePath, permanent, logger); err != nil {
		return err
	}

	if err := confirmRmParentVisibility(ctx, cc, session, remotePath); err != nil {
		return err
	}

	if cc.Flags.JSON {
		return writeJSONDocument(cc.Output(), rmJSONOutput{Deleted: printedRemotePath(remotePath)})
	}

	writeRmStatus(cc, remotePath, permanent)

	return nil
}

type rmParentVisibilitySession interface {
	WaitPathVisible(context.Context, string) (*graph.Item, error)
}

func confirmRmParentVisibility(
	ctx context.Context,
	cc *CLIContext,
	session rmParentVisibilitySession,
	remotePath string,
) error {
	parentPath := parentRemotePath(remotePath)
	if parentPath == "" {
		return nil
	}

	if _, err := session.WaitPathVisible(ctx, parentPath); err != nil {
		var visibilityErr *driveops.PathNotVisibleError
		if errors.As(err, &visibilityErr) {
			cc.warnf("Note: deleted %s; OneDrive may take a moment to show the change in /%s.\n", remotePath, parentPath)

			return nil
		}

		return fmt.Errorf("confirming parent %q visibility after delete: %w", "/"+parentPath, err)
	}

	return nil
}

func executeRmDelete(
	ctx context.Context,
	session interface {
		DeleteResolvedPath(context.Context, string, string) error
		PermanentDeleteResolvedPath(context.Context, string, string) error
	},
	itemID, remotePath string,
	permanent bool,
	logger *slog.Logger,
) error {
	remove, action := session.DeleteResolvedPath, "deleting"
	if permanent {
		remove, action = session.PermanentDeleteResolvedPath, "permanently deleting"
	}
	if err := remove(ctx, remotePath, itemID); err != nil {
		return newRemoteOpError(action, remotePath, err)
	}
	logger.Debug("delete complete", "path", remotePath, "item_id", itemID, "permanent", permanent)

	return nil
}

func writeRmStatus(cc *CLIContext, remotePath string, permanent bool) {
	printed := printedRemotePath(remotePath)
	if permanent {
		cc.Statusf("Permanently deleted %s\n", printed)

		return
	}
	cc.Statusf("Deleted %s (moved to recycle bin)\n", printed)
}
