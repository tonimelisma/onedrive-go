package cli

import (
	"context"
	"fmt"
	"io"

	"github.com/spf13/cobra"
)

type sharedListItem struct {
	Selector            string                    `json:"selector"`
	Type                string                    `json:"type"`
	Name                string                    `json:"name"`
	AccountEmail        string                    `json:"account_email"`
	SharedByName        string                    `json:"shared_by_name,omitempty"`
	SharedByEmail       string                    `json:"shared_by_email,omitempty"`
	OwnerIdentityStatus sharedOwnerIdentityStatus `json:"owner_identity_status,omitempty"`
	ModifiedAt          string                    `json:"modified_at"`
	Size                int64                     `json:"size,omitempty"`
	RemoteDriveID       string                    `json:"remote_drive_id"`
	RemoteItemID        string                    `json:"remote_item_id"`
}

type sharedListJSONOutput struct {
	Items                 []sharedListItem         `json:"items"`
	AccountsRequiringAuth []accountAuthRequirement `json:"accounts_requiring_auth"`
	AccountsDegraded      []accountDegradedNotice  `json:"accounts_degraded,omitempty"`
}

func (out sharedListJSONOutput) withEmptyLists() sharedListJSONOutput {
	out.Items = emptyIfNil(out.Items)
	out.AccountsRequiringAuth = emptyIfNil(out.AccountsRequiringAuth)

	return out
}

func newSharedCmd() *cobra.Command {
	return &cobra.Command{
		Use:         "shared",
		Short:       "List files and folders shared with you",
		Annotations: map[string]string{skipConfigAnnotation: "true"},
		RunE:        runShared,
		Args:        cobra.NoArgs,
	}
}

func runShared(cmd *cobra.Command, _ []string) error {
	return runSharedList(cmd.Context(), mustCLIContext(cmd.Context()))
}

func runSharedList(ctx context.Context, cc *CLIContext) error {
	discovery, err := discoverSelectedSharedTargets(ctx, cc, "list shared items of")
	if err != nil {
		return err
	}
	if cc.Flags.JSON {
		return printSharedJSON(cc.Output(), sharedListItemsFromTargets(discovery.Targets),
			discovery.AccountsRequiringAuth, discovery.AccountsDegraded)
	}

	return printSharedText(cc.Output(), discovery.Targets, discovery.AccountsRequiringAuth, discovery.AccountsDegraded)
}

func sharedListItemsFromTargets(targets []sharedDiscoveryTarget) []sharedListItem {
	items := make([]sharedListItem, 0, len(targets))

	for i := range targets {
		items = append(items, sharedListItem{
			Selector:            targets[i].ID.String(),
			Type:                folderOrFile(targets[i].IsFolder),
			Name:                targets[i].Name,
			AccountEmail:        targets[i].AccountEmail,
			SharedByName:        targets[i].SharedByName,
			SharedByEmail:       targets[i].SharedByEmail,
			OwnerIdentityStatus: targets[i].ownerIdentityStatus(),
			ModifiedAt:          formatAPITime(targets[i].ModifiedAt),
			Size:                targets[i].Size,
			RemoteDriveID:       targets[i].ID.SourceDriveID(),
			RemoteItemID:        targets[i].ID.SourceItemID(),
		})
	}

	return items
}

func printSharedJSON(
	w io.Writer,
	items []sharedListItem,
	authRequired []accountAuthRequirement,
	degraded []accountDegradedNotice,
) error {
	out := sharedListJSONOutput{
		Items:                 items,
		AccountsRequiringAuth: authRequired,
		AccountsDegraded:      degraded,
	}

	return writeJSONDocument(w, out.withEmptyLists())
}

func printSharedText(
	w io.Writer,
	items []sharedDiscoveryTarget,
	authRequired []accountAuthRequirement,
	degraded []accountDegradedNotice,
) error {
	if len(items) == 0 && len(authRequired) == 0 && len(degraded) == 0 {
		return writeln(w, "No shared items found.")
	}

	return printTextSections(w,
		textSection{items: len(items), print: func(w io.Writer) error { return printSharedItemsSection(w, items) }},
		textSection{items: len(degraded), print: func(w io.Writer) error {
			return printAccountDegradedText(w, "Accounts with degraded shared discovery:", degraded)
		}},
		textSection{items: len(authRequired), print: func(w io.Writer) error {
			return printAccountAuthRequirementsText(w, authRequired)
		}},
	)
}

// filterAccountViews keeps the views of the account --account names, or
// every view when account is nil.
func filterAccountViews(views []accountView, account *accountTarget) []accountView {
	if account == nil {
		return views
	}

	filtered := make([]accountView, 0, len(views))
	for i := range views {
		if !account.includesView(&views[i]) {
			continue
		}
		filtered = append(filtered, views[i])
	}

	return filtered
}

func printSharedItemsSection(w io.Writer, items []sharedDiscoveryTarget) error {
	if err := writeln(w, "Shared items:"); err != nil {
		return err
	}

	maxType, maxName, maxOwner := len("TYPE"), len("NAME"), len("SHARED BY")
	for i := range items {
		maxType = max(maxType, len(folderOrFile(items[i].IsFolder)))
		maxName = max(maxName, len(items[i].Name))
		owner := sharedOwnerLabel(&items[i])
		maxOwner = max(maxOwner, len(owner))
	}

	format := fmt.Sprintf("  %%-%ds  %%-%ds  %%-%ds  %%s\n", maxType, maxName, maxOwner)
	if err := writef(w, format, "TYPE", "NAME", "SHARED BY", "MODIFIED"); err != nil {
		return err
	}

	for i := range items {
		owner := sharedOwnerLabel(&items[i])
		if err := writef(w, format, folderOrFile(items[i].IsFolder), items[i].Name, owner, formatTime(items[i].ModifiedAt)); err != nil {
			return err
		}
		if err := writef(w, "    target: %s\n", items[i].ID.String()); err != nil {
			return err
		}
	}

	return nil
}

func sharedOwnerLabel(item *sharedDiscoveryTarget) string {
	if item.SharedByEmail != "" {
		return item.SharedByEmail
	}
	if item.SharedByName != "" {
		return item.SharedByName
	}

	return sharedOwnerUnavailableRetryLaterText
}
