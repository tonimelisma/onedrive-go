package cli

import (
	"errors"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
)

func runSharedPut(cmd *cobra.Command, args []string, cc *CLIContext, fi os.FileInfo) error {
	ctx := cmd.Context()

	if fi.IsDir() {
		return errors.New("shared file targets accept one local file, not a directory")
	}

	item, clients, err := cc.resolveSharedItem(ctx)
	if err != nil {
		return err
	}

	if item.IsFolder {
		return fmt.Errorf(
			"shared folder targets are not direct upload destinations — run 'onedrive-go drive add %s' first, then use normal drive/path commands",
			cc.SharedTarget.ID.String(),
		)
	}

	store := driveops.NewSessionStore(config.DefaultDataDir(), cc.Logger)
	tm := driveops.NewTransferManager(clients.Transfer, clients.Transfer, store, cc.Logger)

	result, err := tm.UploadFileToItem(
		ctx,
		driveid.New(cc.SharedTarget.ID.SourceDriveID()),
		cc.SharedTarget.ID.SourceItemID(),
		args[0],
		driveops.UploadOpts{
			Mtime:    fi.ModTime(),
			Progress: cc.fileProgress("Uploading"),
		},
	)
	if err != nil {
		return newRemoteOpError("uploading", cc.SharedTarget.ID.String(), err)
	}

	cc.Logger.Debug("shared file replaced", "local_path", args[0], "item_id", result.Item.ID, "size", fi.Size())

	if cc.Flags.JSON {
		return writeJSONDocument(cc.Output(), putJSONOutput{
			Path: cc.SharedTarget.ID.String(),
			ID:   result.Item.ID,
			Size: fi.Size(),
		})
	}

	cc.Statusf("Uploaded %s (%s)\n", cc.SharedTarget.ID.String(), humanunit.Size(fi.Size()))

	return nil
}
