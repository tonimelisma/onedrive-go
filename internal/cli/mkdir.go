package cli

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
)

func newMkdirCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "mkdir <path>",
		Short: "Create a folder (recursive)",
		Args:  cobra.ExactArgs(1),
		RunE:  runMkdir,
	}
}

// mkdirJSONOutput is the JSON output schema for the mkdir command.
type mkdirJSONOutput struct {
	Created string `json:"created"`
	ID      string `json:"id"`
}

func runMkdir(cmd *cobra.Command, args []string) error {
	remotePath := driveops.CleanRemotePath(args[0])
	if remotePath == "" {
		return errors.New("cannot create root folder")
	}

	ctx := cmd.Context()
	cc := mustCLIContext(ctx)

	session, err := cc.Session(ctx)
	if err != nil {
		return err
	}

	logger := cc.Logger
	logger.Debug("mkdir", "path", remotePath)

	// An existing folder is success, like mkdir -p, but say so instead of
	// claiming to have created it.
	existing, resolveErr := session.ResolveItem(ctx, remotePath)
	if resolveErr == nil && existing.IsFolder {
		logger.Debug("mkdir: the folder already exists", "path", remotePath, "folder_id", existing.ID)
		if cc.Flags.JSON {
			return writeJSONDocument(cc.Output(), mkdirJSONOutput{Created: "/" + remotePath, ID: existing.ID})
		}
		cc.Statusf("Folder /%s already exists\n", remotePath)
		return nil
	}

	// Walk path segments, creating each missing folder. The cleaned path
	// holds no empty name.
	// What stands in the way, if anything, fails the creation below.
	logger.Debug("mkdir: creating the folder", "path", remotePath, "error", resolveErr)

	segments := strings.Split(remotePath, "/")
	parentID := mkdirStartParentID(session)

	created := ""
	for _, seg := range segments {
		created += "/" + seg
		item, createErr := session.EnsureFolder(ctx, parentID, seg)
		if createErr != nil {
			return newRemoteOpError("creating folder", created, createErr)
		}

		parentID = item.ID
	}

	item, err := session.WaitPathVisible(ctx, remotePath)
	if err != nil {
		return fmt.Errorf("confirming folder %q visibility: %w", remotePath, err)
	}

	logger.Debug("mkdir complete", "path", remotePath, "folder_id", parentID)

	if cc.Flags.JSON {
		return writeJSONDocument(cc.Output(), mkdirJSONOutput{Created: "/" + remotePath, ID: item.ID})
	}

	cc.Statusf("Created /%s\n", remotePath)

	return nil
}

func mkdirStartParentID(session *driveops.MountSession) string {
	if session == nil || session.RemoteRootItemID == "" {
		return "root"
	}

	return session.RemoteRootItemID
}
