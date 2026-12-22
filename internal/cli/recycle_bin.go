package cli

import (
	"fmt"
	"io"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
)

func newRecycleBinCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "recycle-bin",
		Short: "Manage OneDrive recycle bin",
		Long: "List, restore, and empty items in the OneDrive recycle bin.\n\n" +
			"Available for OneDrive for work or school and SharePoint. Microsoft Graph does not\n" +
			"offer the recycle bin for personal OneDrive accounts; use onedrive.live.com there.",
	}

	cmd.AddCommand(
		newRecycleBinListCmd(),
		newRecycleBinRestoreCmd(),
		newRecycleBinEmptyCmd(),
	)

	return cmd
}

func newRecycleBinListCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List items in the recycle bin",
		RunE:  runRecycleBinList,
	}
}

func newRecycleBinRestoreCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "restore <item-id>",
		Short: "Restore an item from the recycle bin",
		Args:  cobra.ExactArgs(1),
		RunE:  runRecycleBinRestore,
	}
}

func newRecycleBinEmptyCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "empty",
		Short: "Permanently delete all items in the recycle bin",
		Long: `Permanently delete all items in the recycle bin. This action cannot be undone.
Requires --confirm flag to proceed.`,
		RunE: runRecycleBinEmpty,
	}

	cmd.Flags().Bool("confirm", false, "confirm permanent deletion of all recycle bin items")

	return cmd
}

func runRecycleBinList(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()
	cc := mustCLIContext(ctx)
	return runRecycleBinListWithFactory(ctx, cc, defaultRecycleBinSessionFactory(cc))
}

func runRecycleBinRestore(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	cc := mustCLIContext(ctx)
	return runRecycleBinRestoreWithFactory(ctx, cc, args[0], defaultRecycleBinSessionFactory(cc))
}

func runRecycleBinEmpty(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()

	confirm, err := cmd.Flags().GetBool("confirm")
	if err != nil {
		return fmt.Errorf("read --confirm flag: %w", err)
	}

	cc := mustCLIContext(ctx)
	return runRecycleBinEmptyWithFactory(ctx, cc, confirm, defaultRecycleBinSessionFactory(cc))
}

// --- formatting ---

// recycleBinJSONItem is one recycled item. Graph reports when it was last
// modified; it has no field for when it was deleted.
type recycleBinJSONItem struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Type     string `json:"type"`
	Modified string `json:"modified"`
}

func recycleBinItemJSON(item *graph.Item) recycleBinJSONItem {
	return recycleBinJSONItem{
		ID:       item.ID,
		Name:     item.Name,
		Size:     item.Size,
		Type:     itemType(item),
		Modified: formatAPITime(item.ModifiedAt),
	}
}

func printRecycleBinTable(w io.Writer, items []graph.Item) error {
	if len(items) == 0 {
		return writeln(w, "Recycle bin is empty")
	}

	headers := []string{"NAME", "SIZE", "TYPE", "MODIFIED", "ID"}
	rows := make([][]string, 0, len(items))

	for i := range items {
		rows = append(rows, []string{
			items[i].Name,
			humanunit.Size(items[i].Size),
			itemType(&items[i]),
			formatTime(items[i].ModifiedAt),
			items[i].ID,
		})
	}

	return printTable(w, headers, rows)
}

// recycleBinListJSONOutput is `recycle-bin list --json`: one entry per item
// in the recycle bin.
type recycleBinListJSONOutput []recycleBinJSONItem

func (out recycleBinListJSONOutput) withEmptyLists() recycleBinListJSONOutput {
	return emptyIfNil(out)
}

func printRecycleBinJSON(w io.Writer, items []graph.Item) error {
	var out recycleBinListJSONOutput
	for i := range items {
		out = append(out, recycleBinItemJSON(&items[i]))
	}

	return writeJSONDocument(w, out.withEmptyLists())
}
