package graph

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
)

// SearchSites searches for SharePoint sites matching a query string and
// returns at most limit of them.
// Uses GET /sites?search={query}&$top={limit}&$select=id,displayName,name,webUrl.
// Graph treats $top as a page size and may continue with @odata.nextLink, so
// the walk follows the continuation until limit sites are in hand or the
// pages run out (listPages). Personal accounts have no SharePoint — the caller
// should only call this for business accounts.
func (c *Client) SearchSites(ctx context.Context, query string, limit int) ([]Site, error) {
	c.logger.Info("searching SharePoint sites", slog.String("query", query), slog.Int("limit", limit))

	path := fmt.Sprintf("/sites?search=%s&$top=%d&$select=id,displayName,name,webUrl", url.QueryEscape(query), limit)

	found, more, err := listPages[siteResponse](ctx, c, path, "site search", "sites", limit)
	if err != nil {
		return nil, err
	}

	truncated := more || len(found) > limit
	found = found[:min(len(found), limit)]
	sites := make([]Site, 0, len(found))
	for i := range found {
		sites = append(sites, found[i].toSite())
	}

	c.logger.Info("found SharePoint sites", slog.Int("count", len(sites)), slog.Bool("truncated", truncated))

	return sites, nil
}

// SitesAtName reads the sites whose URL name is name directly under one of
// the two paths SharePoint creates sites at (/sites/{name} and /teams/{name}) on the
// organization's host, which the root site's address gives. Uses
// GET /sites/root and GET /sites/{hostname}:/{path}. A site that is not there,
// or that the account may not open, is left out; so are all when the root site
// is closed to it. A site below another one is at neither path.
func (c *Client) SitesAtName(ctx context.Context, name string) ([]Site, error) {
	if err := refuseUnaddressableNames(name); err != nil {
		return nil, err
	}

	root, found, err := c.openSite(ctx, "root")
	if err != nil || !found {
		return nil, err
	}
	address, err := url.Parse(root.WebURL)
	if err != nil || address.Hostname() == "" {
		return nil, fmt.Errorf("graph: the root site's address names no host: %q", root.WebURL)
	}

	var sites []Site
	for _, parent := range []string{"/sites/", "/teams/"} {
		site, found, err := c.openSite(ctx, address.Hostname()+":"+parent+url.PathEscape(name))
		if err != nil {
			return nil, err
		}
		if found {
			sites = append(sites, site)
		}
	}
	c.logger.Info("read SharePoint sites by path", slog.String("name", name), slog.Int("count", len(sites)))

	return sites, nil
}

// openSite reads the site at address, an address below /sites/. It is not
// found when there is none or the account may not open it.
func (c *Client) openSite(ctx context.Context, address string) (site Site, found bool, err error) {
	sr, err := getJSON[siteResponse](ctx, c, "/sites/"+address+"?$select=id,displayName,name,webUrl", "site")
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) {
		c.logger.Debug("no SharePoint site the account can open", slog.String("address", address), slog.Any("error", err))
		return Site{}, false, nil
	}
	if err != nil {
		return Site{}, false, err
	}

	return sr.toSite(), true, nil
}

// SiteDrives lists document libraries (drives) for a SharePoint site.
// Uses GET /sites/{siteID}/drives?$select=id,name,driveType,quota.
func (c *Client) SiteDrives(ctx context.Context, siteID string) ([]Drive, error) {
	c.logger.Debug("listing site drives", slog.String("site_id", siteID))

	path, err := siteRoute(siteID, "/drives?$select=id,name,driveType,quota")
	if err != nil {
		return nil, err
	}

	drives, err := c.fetchAllDrives(ctx, path, "site drives")
	if err != nil {
		return nil, err
	}

	c.logger.Debug("listed site drives", slog.String("site_id", siteID), slog.Int("count", len(drives)))

	return drives, nil
}
