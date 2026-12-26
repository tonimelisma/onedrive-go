package graph

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
)

// SearchSites searches for SharePoint sites matching a query string and
// returns at most limit of them.
// Uses GET /sites?search={query}&$top={limit}&$select=id,displayName,name,webUrl.
// Graph treats $top as a page size and may continue with @odata.nextLink, so
// the walk follows the continuation until limit sites are in hand or the
// pages run out. A next link back to a page already asked for fails the
// search (askedPages) instead of gathering that page's sites again. Personal
// accounts have no SharePoint — the caller should only call this for
// business accounts.
func (c *Client) SearchSites(ctx context.Context, query string, limit int) ([]Site, error) {
	c.logger.Info("searching SharePoint sites", slog.String("query", query), slog.Int("limit", limit))

	path := fmt.Sprintf("/sites?search=%s&$top=%d&$select=id,displayName,name,webUrl", url.QueryEscape(query), limit)

	sites := make([]Site, 0)

	pages := newAskedPages("site search", c.maxListPages)
	for path != "" && len(sites) < limit {
		if _, err := pages.ask(path); err != nil {
			return nil, err
		}

		slr, err := c.fetchSitesPage(ctx, path)
		if err != nil {
			return nil, err
		}

		for _, sr := range slr.Value {
			sites = append(sites, sr.toSite())
		}

		path = ""
		if slr.NextLink != "" {
			// Graph returns @odata.nextLink as an absolute URL, while c.do
			// prepends the base URL, so the link must be made relative first;
			// stripBaseURL also refuses a continuation off the Graph host.
			path, err = c.stripBaseURL(slr.NextLink)
			if err != nil {
				return nil, err
			}
		}
	}

	truncated := path != "" || len(sites) > limit
	if len(sites) > limit {
		sites = sites[:limit]
	}

	c.logger.Info("found SharePoint sites", slog.Int("count", len(sites)), slog.Bool("truncated", truncated))

	return sites, nil
}

func (c *Client) fetchSitesPage(ctx context.Context, path string) (*sitesListResponse, error) {
	resp, err := c.do(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	var slr sitesListResponse
	if err := json.NewDecoder(resp.Body).Decode(&slr); err != nil {
		return nil, fmt.Errorf("graph: decoding sites response: %w", err)
	}

	return &slr, nil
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
	resp, err := c.do(ctx, http.MethodGet, "/sites/"+address+"?$select=id,displayName,name,webUrl", nil)
	if errors.Is(err, ErrNotFound) || errors.Is(err, ErrForbidden) {
		c.logger.Debug("no SharePoint site the account can open", slog.String("address", address), slog.Any("error", err))
		return Site{}, false, nil
	}
	if err != nil {
		return Site{}, false, err
	}
	defer resp.Body.Close() //nolint:errcheck // response body is read-only; its close reports nothing a caller can act on

	var sr siteResponse
	if err := json.NewDecoder(resp.Body).Decode(&sr); err != nil {
		return Site{}, false, fmt.Errorf("graph: decoding site response: %w", err)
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
