package cli

import (
	"io"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
)

func newStatCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "stat <path>",
		Short:       "Display file or folder metadata",
		Args:        cobra.ExactArgs(1),
		RunE:        runStat,
		Annotations: map[string]string{sharedTargetArgAnnotation: "0"},
	}
}

func runStat(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	cc := mustCLIContext(ctx)

	if cc.SharedTarget != nil {
		item, _, err := cc.resolveSharedItem(ctx)
		if err != nil {
			return err
		}

		opts := statPrintOptions{
			SharedSelector: cc.SharedTarget.ID.String(),
			AccountEmail:   cc.SharedTarget.Email,
			RemoteDriveID:  cc.SharedTarget.ID.SourceDriveID(),
			RemoteItemID:   cc.SharedTarget.ID.SourceItemID(),
		}

		if cc.Flags.JSON {
			return printStatJSON(cc.Output(), item, opts)
		}

		return printStatText(cc.Output(), item, opts)
	}

	remotePath := args[0]

	session, err := cc.Session(ctx)
	if err != nil {
		return err
	}

	cc.Logger.Debug("stat", "path", remotePath)

	item, err := session.ResolveItem(ctx, remotePath)
	if err != nil {
		return newRemoteOpError("resolving", remotePath, err)
	}

	cc.Logger.Debug("stat complete", "path", remotePath, "item_id", item.ID, "is_folder", item.IsFolder, "size", item.Size)
	if cc.Flags.JSON {
		return printStatJSON(cc.Output(), item, statPrintOptions{})
	}

	return printStatText(cc.Output(), item, statPrintOptions{})
}

// statJSONOutput is the JSON output schema for the stat command.
type statJSONOutput struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Size           int64  `json:"size"`
	IsFolder       bool   `json:"is_folder"`
	ModifiedAt     string `json:"modified_at"`
	CreatedAt      string `json:"created_at"`
	MimeType       string `json:"mime_type,omitempty"`
	ETag           string `json:"etag"`
	AccountEmail   string `json:"account_email,omitempty"`
	RemoteDriveID  string `json:"remote_drive_id,omitempty"`
	RemoteItemID   string `json:"remote_item_id,omitempty"`
	SharedSelector string `json:"shared_selector,omitempty"`
}

// statPrintOptions carries what stat prints for an item reached through a
// shared-item selector; it is empty for a drive path.
type statPrintOptions struct {
	SharedSelector string
	AccountEmail   string
	RemoteDriveID  string
	RemoteItemID   string
}

func printStatJSON(w io.Writer, item *graph.Item, opts statPrintOptions) error {
	out := statJSONOutput{
		ID:             item.ID,
		Name:           item.Name,
		Size:           item.Size,
		IsFolder:       item.IsFolder,
		ModifiedAt:     formatAPITime(item.ModifiedAt),
		CreatedAt:      formatAPITime(item.CreatedAt),
		MimeType:       item.MimeType,
		ETag:           item.ETag,
		AccountEmail:   opts.AccountEmail,
		RemoteDriveID:  opts.RemoteDriveID,
		RemoteItemID:   opts.RemoteItemID,
		SharedSelector: opts.SharedSelector,
	}

	return writeJSONDocument(w, out)
}

func printStatText(w io.Writer, item *graph.Item, opts statPrintOptions) error {
	if err := writef(w, "Name:     %s\n", item.Name); err != nil {
		return err
	}
	if err := writef(w, "Type:     %s\n", itemType(item)); err != nil {
		return err
	}
	if err := writef(w, "Size:     %s (%s)\n", humanunit.Size(item.Size), humanunit.Count(item.Size, "byte")); err != nil {
		return err
	}
	if err := writef(w, "Modified: %s\n", formatExactTime(item.ModifiedAt)); err != nil {
		return err
	}
	if err := writef(w, "Created:  %s\n", formatExactTime(item.CreatedAt)); err != nil {
		return err
	}
	if err := writef(w, "ID:       %s\n", item.ID); err != nil {
		return err
	}

	if item.MimeType != "" {
		if err := writef(w, "MIME:     %s\n", item.MimeType); err != nil {
			return err
		}
	}

	if opts.SharedSelector != "" {
		if err := writef(w, "Shared:   %s\n", opts.SharedSelector); err != nil {
			return err
		}
	}

	return nil
}
