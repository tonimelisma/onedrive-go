package cli

import (
	"context"
	"errors"
	"fmt"

	"github.com/tonimelisma/onedrive-go/internal/graph"
)

type recycleBinSession interface {
	ListRecycleBinItems(ctx context.Context) ([]graph.Item, error)
	RestoreItem(ctx context.Context, itemID string) (*graph.Item, error)
	PermanentDeleteItem(ctx context.Context, itemID string) error
	DeleteItem(ctx context.Context, itemID string) error
}

type recycleBinSessionFactory func(context.Context) (recycleBinSession, error)

func defaultRecycleBinSessionFactory(cc *CLIContext) recycleBinSessionFactory {
	return func(ctx context.Context) (recycleBinSession, error) {
		return cc.Session(ctx)
	}
}

func runRecycleBinListWithFactory(
	ctx context.Context,
	cc *CLIContext,
	sessionFactory recycleBinSessionFactory,
) error {
	session, err := sessionFactory(ctx)
	if err != nil {
		return err
	}

	items, err := session.ListRecycleBinItems(ctx)
	if err != nil {
		if errors.Is(err, graph.ErrBadRequest) {
			cc.Logger.Debug("recycle bin listing refused", "error", err)
			return errors.New("recycle bin listing is not available on Personal OneDrive accounts")
		}

		return fmt.Errorf("listing recycle bin: %w", err)
	}

	cc.Logger.Debug("recycle bin listed", "items", len(items))

	if cc.Flags.JSON {
		return printRecycleBinJSON(cc.Output(), items)
	}

	return printRecycleBinTable(cc.Output(), items)
}

func runRecycleBinRestoreWithFactory(
	ctx context.Context,
	cc *CLIContext,
	itemID string,
	sessionFactory recycleBinSessionFactory,
) error {
	session, err := sessionFactory(ctx)
	if err != nil {
		return err
	}

	item, err := session.RestoreItem(ctx, itemID)
	if err != nil {
		if errors.Is(err, graph.ErrConflict) {
			cc.Logger.Debug("recycle bin restore refused", "item_id", itemID, "error", err)
			return fmt.Errorf("cannot restore %q: a file with the same name already exists at the original location", itemID)
		}

		return fmt.Errorf("restoring item: %w", err)
	}

	cc.Logger.Debug("recycle bin item restored", "item_id", item.ID, "name", item.Name)

	if cc.Flags.JSON {
		return writeJSONDocument(cc.Output(), recycleBinJSONItem{
			ID:      item.ID,
			Name:    item.Name,
			Size:    item.Size,
			Type:    itemType(item),
			Deleted: formatAPITime(item.ModifiedAt),
		})
	}

	cc.Statusf("Restored %q (id: %s)\n", item.Name, item.ID)

	return nil
}

func runRecycleBinEmptyWithFactory(
	ctx context.Context,
	cc *CLIContext,
	confirm bool,
	sessionFactory recycleBinSessionFactory,
) error {
	if !confirm {
		return errors.New("--confirm flag required to permanently delete all recycle bin items")
	}

	session, err := sessionFactory(ctx)
	if err != nil {
		return err
	}

	items, err := session.ListRecycleBinItems(ctx)
	if err != nil {
		if errors.Is(err, graph.ErrBadRequest) {
			cc.Logger.Debug("recycle bin listing refused", "error", err)
			return errors.New("recycle bin listing is not available on Personal OneDrive accounts")
		}

		return fmt.Errorf("listing recycle bin: %w", err)
	}

	var report recycleBinEmptyJSONOutput

	if len(items) == 0 {
		if cc.Flags.JSON {
			return writeJSONDocument(cc.Output(), report.withEmptyLists())
		}

		cc.Statusf("Recycle bin is already empty\n")
		return nil
	}

	if !cc.Flags.JSON {
		cc.Statusf("Permanently deleting %s...\n", countItems(len(items)))
	}

	deleteRecycleBinItems(ctx, cc, session, items, &report)
	cc.Logger.Info("recycle bin empty finished", "deleted", len(report.Deleted), "failed", len(report.Failed))

	if cc.Flags.JSON {
		if err := writeJSONDocument(cc.Output(), report.withEmptyLists()); err != nil {
			return err
		}
	}

	if failed := len(report.Failed); failed > 0 {
		return fmt.Errorf("%d of %s failed to delete", failed, countItems(len(items)))
	}

	if !cc.Flags.JSON {
		cc.Statusf("Recycle bin emptied\n")
	}

	return nil
}

// deleteRecycleBinItems permanently deletes each item (falling back to a
// plain delete where permanent delete is not allowed), recording the outcome
// in report. A failure is a warning in both modes; --json also records it.
func deleteRecycleBinItems(
	ctx context.Context,
	cc *CLIContext,
	session recycleBinSession,
	items []graph.Item,
	report *recycleBinEmptyJSONOutput,
) {
	for i := range items {
		deleteErr := session.PermanentDeleteItem(ctx, items[i].ID)
		if deleteErr != nil && errors.Is(deleteErr, graph.ErrMethodNotAllowed) {
			cc.Logger.Debug("permanent delete not offered here; using a plain delete", "item_id", items[i].ID, "error", deleteErr)
			deleteErr = session.DeleteItem(ctx, items[i].ID)
		}

		if deleteErr != nil {
			cc.Logger.Debug("recycle bin item not deleted", "item_id", items[i].ID, "name", items[i].Name, "error", deleteErr)
			cc.Statusf("  Failed to delete %q: %v\n", items[i].Name, deleteErr)
			report.Failed = append(report.Failed, recycleBinEmptyJSONItem{
				ID: items[i].ID, Name: items[i].Name, Error: deleteErr.Error(),
			})
			continue
		}

		cc.Logger.Debug("recycle bin item deleted", "item_id", items[i].ID, "name", items[i].Name)
		report.Deleted = append(report.Deleted, recycleBinEmptyJSONItem{ID: items[i].ID, Name: items[i].Name})
		if !cc.Flags.JSON {
			cc.Statusf("  Deleted %q\n", items[i].Name)
		}
	}
}

// recycleBinEmptyJSONOutput is `recycle-bin empty --json`: the items deleted
// and the ones that could not be. The document is printed even when some
// deletions failed; the exit status reports the failure.
type recycleBinEmptyJSONOutput struct {
	Deleted []recycleBinEmptyJSONItem `json:"deleted"`
	Failed  []recycleBinEmptyJSONItem `json:"failed"`
}

func (out recycleBinEmptyJSONOutput) withEmptyLists() recycleBinEmptyJSONOutput {
	out.Deleted = emptyIfNil(out.Deleted)
	out.Failed = emptyIfNil(out.Failed)

	return out
}

type recycleBinEmptyJSONItem struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Error string `json:"error,omitempty"`
}
