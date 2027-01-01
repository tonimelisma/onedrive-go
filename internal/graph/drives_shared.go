package graph

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"net/url"
)

// SearchDriveItems searches the user's drive using GET /me/drive/root/search(q='{query}').
// Returns items including shared content (items with remoteItem facets).
// Identity data in search results is incomplete (no email); callers should
// enrich shared items via GetItem if owner email is needed.
func (c *Client) SearchDriveItems(ctx context.Context, query string) ([]Item, error) {
	c.logger.Info("searching drive items", slog.String("query", query))

	path := fmt.Sprintf("/me/drive/root/search(q='%s')", url.QueryEscape(query))
	found, _, err := listPages[driveItemResponse](ctx, c, path, "drive item search", "search", math.MaxInt)
	if err != nil {
		return nil, err
	}

	var items []Item
	for i := range found {
		items = append(items, found[i].toItem(c.logger))
	}

	c.logger.Info("search returned items", slog.Int("count", len(items)))

	return items, nil
}
