package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
)

// This file has no build tags, so its rules are tested in the untagged quick
// lane against a fake server.

const (
	// childrenPrefer is the header without which OneDrive leaves shortcuts out
	// of a listing, and deltaPrefer the one that also gives each its own item
	// ID in a delta (graph-api-quirks.md, "AddToOneDrive Shortcut Visibility
	// Header").
	childrenPrefer = "Include-Feature=AddToOneDrive"
	deltaPrefer    = "deltashowremoteitemsaliasid, Include-Feature=AddToOneDrive"

	ownDriveAnswerLimit = 16 << 20

	// ownDriveReadTries requests, ownDriveReadPause apart, are what one read
	// may take when OneDrive answers that it is busy or not at all.
	ownDriveReadTries = 4
	ownDriveReadPause = 2 * time.Second
)

// isE2EArtifactName reports a name in a drive's root that the preflight scrub
// deletes with all it holds, unless it holds a shortcut (ownDrive.artifacts).
func isE2EArtifactName(name string) bool {
	for _, prefix := range [...]string{"e2e-", "onedrive-go-e2e"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}

	return false
}

// ownDriveItem is what a listing of the user's own drive says of an item. The
// remoteItem facet makes it a shortcut, whose target the facet names.
//
//nolint:tagliatelle // Graph's wire format is camelCase.
type ownDriveItem struct {
	ID              string    `json:"id"`
	Name            string    `json:"name"`
	Folder          *struct{} `json:"folder"`
	Deleted         *struct{} `json:"deleted"`
	ParentReference struct {
		ID string `json:"id"`
	} `json:"parentReference"`
	RemoteItem *struct {
		ID              string `json:"id"`
		ParentReference struct {
			DriveID string `json:"driveId"`
		} `json:"parentReference"`
	} `json:"remoteItem"`
}

// ownDrive asks OneDrive about the user's own drive. Every request names
// /me/drive, so none can reach the content of a shared folder.
type ownDrive struct {
	baseURL string
	client  *http.Client
	token   func(context.Context) (string, error)
	pause   func(context.Context, time.Duration) error
}

// artifacts lists what earlier runs left in the drive's root: what may be
// deleted, and what is kept because it is a shortcut or holds one at any
// depth. Nothing can make a deleted shortcut again but a person.
func (d *ownDrive) artifacts(ctx context.Context) (deletable, kept []ownDriveItem, err error) {
	root, err := d.children(ctx, "root")
	if err != nil {
		return nil, nil, err
	}
	for i := range root {
		if !isE2EArtifactName(root[i].Name) {
			continue
		}
		isHolding, err := d.holdsShortcut(ctx, &root[i])
		switch {
		case err != nil:
			return nil, nil, err
		case isHolding:
			kept = append(kept, root[i])
		default:
			deletable = append(deletable, root[i])
		}
	}

	return deletable, kept, nil
}

func (d *ownDrive) holdsShortcut(ctx context.Context, item *ownDriveItem) (bool, error) {
	if item.RemoteItem != nil || item.Folder == nil {
		return item.RemoteItem != nil, nil
	}
	held, err := d.children(ctx, itemRoute(item.ID))
	if err != nil {
		return false, err
	}
	for i := range held {
		isHolding, err := d.holdsShortcut(ctx, &held[i])
		if err != nil || isHolding {
			return isHolding, err
		}
	}

	return false, nil
}

func itemRoute(itemID string) string {
	return "items/" + url.PathEscape(itemID)
}

// children lists a folder, every page of it.
func (d *ownDrive) children(ctx context.Context, folderRoute string) ([]ownDriveItem, error) {
	return d.list(ctx, folderRoute+"/children", childrenPrefer)
}

// everything lists the whole drive, at every depth: a delta without a token,
// in which the last word on an item stands and a deleted one is left out.
func (d *ownDrive) everything(ctx context.Context) ([]ownDriveItem, error) {
	changes, err := d.list(ctx, "root/delta", deltaPrefer)
	if err != nil {
		return nil, err
	}
	last := make(map[string]int, len(changes))
	for i := range changes {
		last[changes[i].ID] = i
	}
	var items []ownDriveItem
	for i := range changes {
		if last[changes[i].ID] == i && changes[i].Deleted == nil {
			items = append(items, changes[i])
		}
	}

	return items, nil
}

// shortcutPaths are the paths from the drive's root of every shortcut on it.
func (d *ownDrive) shortcutPaths(ctx context.Context) ([]string, error) {
	items, err := d.everything(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*ownDriveItem, len(items))
	for i := range items {
		byID[items[i].ID] = &items[i]
	}
	var paths []string
	for i := range items {
		if items[i].RemoteItem == nil {
			continue
		}
		shortcutPath := items[i].Name
		// The root has no parent and is no part of a path. A listing that
		// names a folder as its own ancestor ends here too.
		at := byID[items[i].ParentReference.ID]
		for depth := 0; at != nil && at.ParentReference.ID != "" && depth < len(items); depth++ {
			shortcutPath = path.Join(at.Name, shortcutPath)
			at = byID[at.ParentReference.ID]
		}
		paths = append(paths, shortcutPath)
	}

	return paths, nil
}

// foreignNames are the names of everything on the drive, at every depth, that
// no test made: neither it nor a folder above it is an artifact. The drive's
// root is no name.
func (d *ownDrive) foreignNames(ctx context.Context) ([]string, error) {
	items, err := d.everything(ctx)
	if err != nil {
		return nil, err
	}
	byID := make(map[string]*ownDriveItem, len(items))
	for i := range items {
		byID[items[i].ID] = &items[i]
	}
	var names []string
	for i := range items {
		isArtifact := items[i].ParentReference.ID == ""
		// A listing that names a folder as its own ancestor ends here too.
		for at, depth := &items[i], 0; at != nil && !isArtifact && depth < len(items); depth++ {
			isArtifact = isE2EArtifactName(at.Name)
			at = byID[at.ParentReference.ID]
		}
		if !isArtifact {
			names = append(names, items[i].Name)
		}
	}

	return names, nil
}

func (d *ownDrive) rootID(ctx context.Context) (string, error) {
	var root ownDriveItem
	if err := d.read(ctx, d.baseURL+"/me/drive/root", childrenPrefer, &root); err != nil {
		return "", err
	}
	if root.ID == "" {
		return "", errors.New("read the drive's root: the answer has no item ID")
	}

	return root.ID, nil
}

// itemStatus is what OneDrive answers for an item asked for by its ID, as the
// client asks: without the header that makes a listing show shortcuts.
func (d *ownDrive) itemStatus(ctx context.Context, itemID string) (int, error) {
	status, _, err := d.send(ctx, http.MethodGet, d.baseURL+"/me/drive/"+itemRoute(itemID), "", nil)

	return status, err
}

func (d *ownDrive) list(ctx context.Context, route, prefer string) ([]ownDriveItem, error) {
	items, _, err := listPages[ownDriveItem](ctx, d, d.baseURL+"/me/drive/"+route, prefer)

	return items, err
}

// reportedItem is an item with every field an answer gives it, by name.
type reportedItem map[string]json.RawMessage

// fields are the names of the fields the answer has, and no value of one.
func (i reportedItem) fields() []string {
	return slices.Sorted(maps.Keys(i))
}

// changesSince is every report of the change list from position on, a link that
// OneDrive gave, or from now on when it is empty, and the position after them.
func (d *ownDrive) changesSince(ctx context.Context, position string) (changes []reportedItem, next string, err error) {
	if position == "" {
		position = d.baseURL + "/me/drive/root/delta?token=latest"
	}
	changes, next, err = listPages[reportedItem](ctx, d, position, deltaPrefer)
	if err == nil && !strings.HasPrefix(next, d.baseURL+"/") {
		return nil, "", errors.New("read the change list: the answer has no position to go on from")
	}

	return changes, next, err
}

// listPages reads a listing to its end, and the position a change list gives there.
func listPages[T any](ctx context.Context, d *ownDrive, first, prefer string) (items []T, position string, err error) {
	for next := first; next != ""; {
		//nolint:tagliatelle // Graph's wire format is camelCase.
		var page struct {
			Value     []T    `json:"value"`
			NextLink  string `json:"@odata.nextLink"`
			DeltaLink string `json:"@odata.deltaLink"`
		}
		if err := d.read(ctx, next, prefer, &page); err != nil {
			return nil, "", err
		}
		if page.NextLink == next || page.NextLink != "" && !strings.HasPrefix(page.NextLink, d.baseURL+"/") {
			return nil, "", errors.New("list the drive: the next page's link is not one to follow")
		}
		items = append(items, page.Value...)
		next, position = page.NextLink, page.DeltaLink
	}

	return items, position, nil
}

func (d *ownDrive) read(ctx context.Context, target, prefer string, into any) error {
	var lastErr error
	for try := range ownDriveReadTries {
		if try > 0 {
			if err := d.pause(ctx, ownDriveReadPause); err != nil {
				return errors.Join(lastErr, err)
			}
		}
		status, answer, err := d.send(ctx, http.MethodGet, target, prefer, nil)
		switch {
		case err != nil:
			lastErr = err
			continue
		case status == http.StatusOK:
			if err := json.Unmarshal(answer, into); err != nil {
				return fmt.Errorf("decode an answer about the drive: %w", err)
			}

			return nil
		}
		lastErr = fmt.Errorf("read the drive: %s", d.said(status, answer))
		if status != http.StatusTooManyRequests && status < http.StatusInternalServerError {
			return lastErr
		}
	}

	return lastErr
}

// moveToRoot moves an item into the drive's root and gives it the name, by the
// item's ID. Only a success says where the item is: a 5xx or no answer leaves
// open whether it was moved.
func (d *ownDrive) moveToRoot(ctx context.Context, itemID, rootID, name string) error {
	return d.change(ctx, http.MethodPatch, itemID, map[string]any{
		"name":            name,
		"parentReference": map[string]any{"id": rootID},
	})
}

func (d *ownDrive) remove(ctx context.Context, itemID string) error {
	return d.change(ctx, http.MethodDelete, itemID, nil)
}

func (d *ownDrive) change(ctx context.Context, method, itemID string, body any) error {
	status, answer, err := d.send(ctx, method, d.baseURL+"/me/drive/"+itemRoute(itemID), childrenPrefer, body)
	if err != nil {
		return err
	}
	if status != http.StatusOK && status != http.StatusNoContent {
		return fmt.Errorf("%s an item: %s", method, d.said(status, answer))
	}

	return nil
}

// said is what of an answer may be printed.
func (d *ownDrive) said(status int, answer []byte) string {
	return fmt.Sprintf("HTTP %d %s", status, outputTail(graphErrorText(answer)))
}

// graphErrorText is the error an answer holds and nothing else of it.
func graphErrorText(answer []byte) string {
	var body struct {
		Error struct {
			Code    string `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(answer, &body) != nil || body.Error.Code == "" {
		return "(no Graph error in the answer)"
	}

	return body.Error.Code + ": " + body.Error.Message
}

// send sends one request, once, and returns the answer's status and body.
func (d *ownDrive) send(ctx context.Context, method, target, prefer string, body any) (int, []byte, error) {
	var payload io.Reader = http.NoBody
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encode the request: %w", err)
		}
		payload = bytes.NewReader(encoded)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, payload)
	if err != nil {
		return 0, nil, fmt.Errorf("build the request: %w", err)
	}
	token, err := d.token(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("load the token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "onedrive-go/e2e")
	if prefer != "" {
		req.Header.Set("Prefer", prefer)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("send the request: %w", err)
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, ownDriveAnswerLimit))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("read the answer: %w", err)
	}

	return resp.StatusCode, answer, nil
}

// shortcutDriveSection is the config section that syncs a drive with syncDir
// and leaves out its shortcuts but own, the path of the one a test is about, or
// "". What another shortcut points to is another account's, and that folder may
// be gone, which leaves work in every sync that includes it.
func shortcutDriveSection(driveID, syncDir string, shortcuts []string, own string) string {
	ignored := make([]string, 0, len(shortcuts))
	for _, shortcut := range shortcuts {
		if shortcut != own {
			ignored = append(ignored, strconv.Quote(shortcut))
		}
	}

	return fmt.Sprintf("[%q]\nsync_dir = %q\nignored_dirs = [%s]\n", driveID, syncDir, strings.Join(ignored, ", "))
}
