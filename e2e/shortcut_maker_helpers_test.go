package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/testutil"
)

// This file has no build tags, so its rules are tested in the untagged quick
// lane against a fake server; requireShortcutFixture runs them live.
//
// A live test of a shared folder needs a shortcut to it ("Add shortcut to My
// files"): an item of the user's own drive whose remoteItem names the shared
// folder. The product never makes one, so the request that does is here and
// not in the Graph client. Microsoft documents none for a personal account
// (graph-api-quirks.md, "Making A Shortcut").

const (
	// madeShortcutPrefix starts the name of every shortcut a test makes or
	// renames its own to, and madeShortcutFolderPrefix that of every folder a
	// test moves one into: what a killed run left is known by them. Neither is
	// a name the preflight scrub deletes (isE2EArtifactName), which would
	// delete a folder with the shortcut in it.
	madeShortcutPrefix       = "test-shortcut-"
	madeShortcutFolderPrefix = "test-folder-of-shortcut-"

	// shortcutLooks listings, shortcutLookPause apart, are how long a change
	// of a shortcut may take to show: three minutes, since a create that
	// answered 503 was once seen minutes later (LI-20260425-01).
	shortcutLooks     = 90
	shortcutLookPause = 2 * time.Second
	// shortcutCreateTries bounds the creates sent when none of them shows.
	shortcutCreateTries = 2

	shortcutAnswerLimit  = 16 << 10
	shortcutListingLimit = 4 << 20
)

var (
	// errShortcutNotShown is a create OneDrive did not refuse and whose
	// shortcut no listing showed.
	errShortcutNotShown = errors.New("the shortcut never appeared")
	// errForeignShortcut is a shortcut to the test's shared folder that no
	// test made. It is never deleted, and sync takes one shortcut to a folder
	// (R-2.4.10), so a test cannot make its own beside it.
	errForeignShortcut = errors.New(
		"the drive's root already holds a shortcut to the shared folder that no test made: remove it, the tests make their own")
	errNotAShortcut       = errors.New("not deleted: the item is not a shortcut to the test's shared folder")
	errShortcutNotCleared = errors.New("the test's shortcut or its folder is not confirmed removed")
)

func newMadeShortcutName() string {
	return fmt.Sprintf("%s%d", madeShortcutPrefix, time.Now().UnixNano())
}

func newMadeShortcutFolderName() string {
	return fmt.Sprintf("%s%d", madeShortcutFolderPrefix, time.Now().UnixNano())
}

// isE2EArtifactName reports a name in a drive's root that the preflight scrub
// deletes with all it holds.
func isE2EArtifactName(name string) bool {
	for _, prefix := range [...]string{"e2e-", "onedrive-go-e2e"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}

	return false
}

// shortcutTarget is the shared folder on its owner's drive.
type shortcutTarget struct {
	driveID string
	itemID  string
}

// ownDriveItem is what a listing of the user's own drive says of an item. The
// remoteItem facet makes it a shortcut.
//
//nolint:tagliatelle // Graph's wire format is camelCase.
type ownDriveItem struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Folder     *struct{} `json:"folder"`
	RemoteItem *struct {
		ID              string    `json:"id"`
		Folder          *struct{} `json:"folder"`
		ParentReference struct {
			DriveID string `json:"driveId"`
		} `json:"parentReference"`
	} `json:"remoteItem"`
}

// ownDrivePage is one page of a listing.
//
//nolint:tagliatelle // Graph's wire format is camelCase.
type ownDrivePage struct {
	Value    []ownDriveItem `json:"value"`
	NextLink string         `json:"@odata.nextLink"`
}

// shortcutMaker makes and removes shortcuts to one shared folder. Every
// request names the user's own drive (/me/drive) and, for a delete, the
// shortcut's own item ID, never a path: none can reach the shared folder.
type shortcutMaker struct {
	baseURL string
	client  *http.Client
	token   func(context.Context) (string, error)
	pause   func(context.Context, time.Duration) error
	target  shortcutTarget
	// roles names the suite's accounts and drives in what a test prints.
	roles testutil.DriveRoles
}

// madeShortcut is a shortcut a listing showed, and what OneDrive answered to
// the creates before it did.
type madeShortcut struct {
	id      string
	answers string
}

// isShortcutToTarget is the only thing a delete is ever sent for, but for a
// test's own emptied folder.
func (m *shortcutMaker) isShortcutToTarget(item *ownDriveItem) bool {
	remote := item.RemoteItem

	return remote != nil && remote.Folder != nil && item.ID != "" && !strings.EqualFold(item.ID, remote.ID) &&
		strings.EqualFold(remote.ID, m.target.itemID) &&
		driveid.New(remote.ParentReference.DriveID).Equal(driveid.New(m.target.driveID))
}

// make makes a test's own shortcut in the drive's root, after removing what a
// killed run left.
func (m *shortcutMaker) make(ctx context.Context, name string) (madeShortcut, error) {
	if err := m.clear(ctx, ""); err != nil {
		return madeShortcut{}, fmt.Errorf("remove a killed run's shortcuts: %w", err)
	}
	root, err := m.children(ctx, "root")
	if err != nil {
		return madeShortcut{}, err
	}
	for i := range root {
		if m.isShortcutToTarget(&root[i]) {
			return madeShortcut{}, errForeignShortcut
		}
	}

	return m.create(ctx, name)
}

// ensure makes the shortcut every read-only test shares, unless the drive's
// root holds one of that name.
func (m *shortcutMaker) ensure(ctx context.Context, name string) error {
	root, err := m.children(ctx, "root")
	if err != nil {
		return err
	}
	for i := range root {
		if !m.isShortcutToTarget(&root[i]) {
			continue
		}
		if root[i].Name == name {
			return nil
		}

		return errForeignShortcut
	}
	_, err = m.create(ctx, name)

	return err
}

// create asks for the shortcut and waits until the root's listing shows it. A
// 4xx is a refusal. Any other answer, a 5xx and a lost one included, leaves
// open whether the shortcut was made, so the listing decides, and only when it
// never shows is the request sent again. The caller has seen no shortcut to
// the folder, so the one that shows is this one, whatever its name.
func (m *shortcutMaker) create(ctx context.Context, name string) (madeShortcut, error) {
	body := map[string]any{
		"name": name,
		"remoteItem": map[string]any{
			"id":              m.target.itemID,
			"parentReference": map[string]any{"driveId": m.target.driveID},
		},
	}

	var answers []string
	for range shortcutCreateTries {
		status, answer, err := m.send(ctx, http.MethodPost, m.baseURL+"/me/drive/root/children", body, shortcutAnswerLimit)
		reply := graphErrorText(answer)
		if err != nil {
			reply = err.Error()
		}
		answers = append(answers, fmt.Sprintf("HTTP %d %s", status, printableWith(m.roles, reply)))
		said := strings.Join(answers, "; ")
		if isShortcutRefusal(status) {
			return madeShortcut{}, fmt.Errorf("OneDrive refused to make the shortcut: %s", said)
		}

		item, lookErr := m.waitForShortcut(ctx)
		if errors.Is(lookErr, errShortcutNotShown) {
			answers = append(answers, lookErr.Error())
			continue
		}
		if lookErr != nil {
			return madeShortcut{}, fmt.Errorf("%w; OneDrive had answered: %s", lookErr, said)
		}
		if item.Name != name {
			return madeShortcut{}, errors.Join(
				fmt.Errorf("OneDrive made the shortcut under another name, %q; it had answered: %s", item.Name, said),
				m.clear(ctx, item.ID))
		}

		return madeShortcut{id: item.ID, answers: said}, nil
	}

	return madeShortcut{}, fmt.Errorf("%w; OneDrive had answered: %s", errShortcutNotShown, strings.Join(answers, "; "))
}

// graphErrorText is what of an answer may be printed: the job's log is public,
// and an answer that names an item names its owner too.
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

func isShortcutRefusal(status int) bool {
	return status >= http.StatusBadRequest && status < http.StatusInternalServerError &&
		status != http.StatusRequestTimeout && status != http.StatusTooManyRequests
}

func (m *shortcutMaker) waitForShortcut(ctx context.Context) (ownDriveItem, error) {
	var lastErr error
	for look := range shortcutLooks {
		if look > 0 {
			if err := m.pause(ctx, shortcutLookPause); err != nil {
				return ownDriveItem{}, fmt.Errorf("wait for the shortcut: %w", err)
			}
		}
		var root []ownDriveItem
		root, lastErr = m.children(ctx, "root")
		for i := range root {
			if m.isShortcutToTarget(&root[i]) {
				return root[i], nil
			}
		}
	}
	if lastErr != nil {
		return ownDriveItem{}, fmt.Errorf("%w; the last listing failed: %w", errShortcutNotShown, lastErr)
	}

	return ownDriveItem{}, errShortcutNotShown
}

// clear removes the shortcuts tests made to the folder, by name (a killed
// run's) and by madeID (this test's, whatever the test renamed it to), then
// the folders tests moved them into. It returns nil only when a listing shows
// none of them. It never deletes an item that is not a shortcut to the
// folder, nor one of those folders while it holds a shortcut or while this
// test's shortcut has been shown nowhere: a listing can lag behind a move.
func (m *shortcutMaker) clear(ctx context.Context, madeID string) error {
	isMadeSeen := madeID == ""
	var lastErr error
	for look := range shortcutLooks {
		if look > 0 {
			if err := m.pause(ctx, shortcutLookPause); err != nil {
				return fmt.Errorf("%w: %w", errShortcutNotCleared, err)
			}
		}
		var left int
		left, isMadeSeen, lastErr = m.clearOnce(ctx, madeID, isMadeSeen)
		if errors.Is(lastErr, errNotAShortcut) {
			return lastErr
		}
		if lastErr == nil && left == 0 {
			return nil
		}
	}
	if lastErr != nil {
		return fmt.Errorf("%w: %w", errShortcutNotCleared, lastErr)
	}

	return errShortcutNotCleared
}

// clearOnce sends the deletes one look at the drive allows, and reports how
// many shortcuts and folders that look still showed.
func (m *shortcutMaker) clearOnce(ctx context.Context, madeID string, isMadeSeen bool) (int, bool, error) {
	root, err := m.children(ctx, "root")
	if err != nil {
		return 0, isMadeSeen, err
	}

	left, isMadeHere, err := m.removeShortcuts(ctx, root, madeID)
	isMadeSeen = isMadeSeen || isMadeHere
	errs := []error{err}
	for i := range root {
		if !isMadeShortcutFolder(&root[i]) {
			continue
		}
		left++
		folderID := root[i].ID
		held, listErr := m.children(ctx, "items/"+url.PathEscape(folderID))
		if listErr != nil {
			errs = append(errs, listErr)
			continue
		}
		inside, isMadeHere, removeErr := m.removeShortcuts(ctx, held, madeID)
		left += inside
		isMadeSeen = isMadeSeen || isMadeHere
		errs = append(errs, removeErr)
		if isMadeSeen && !holdsShortcut(held) {
			errs = append(errs, m.remove(ctx, folderID))
		}
	}

	return left, isMadeSeen, errors.Join(errs...)
}

// removeShortcuts sends a delete for each of the tests' shortcuts among items,
// and reports how many there are and whether madeID is one.
func (m *shortcutMaker) removeShortcuts(ctx context.Context, items []ownDriveItem, madeID string) (int, bool, error) {
	count, isMadeHere := 0, false
	var errs []error
	for i := range items {
		item := &items[i]
		isMade := madeID != "" && item.ID == madeID
		if !m.isShortcutToTarget(item) {
			if isMade {
				errs = append(errs, errNotAShortcut)
			}
			continue
		}
		if isMade || strings.HasPrefix(item.Name, madeShortcutPrefix) {
			isMadeHere = isMadeHere || isMade
			count++
			errs = append(errs, m.remove(ctx, item.ID))
		}
	}

	return count, isMadeHere, errors.Join(errs...)
}

func isMadeShortcutFolder(item *ownDriveItem) bool {
	return item.Folder != nil && item.RemoteItem == nil && strings.HasPrefix(item.Name, madeShortcutFolderPrefix)
}

func holdsShortcut(items []ownDriveItem) bool {
	for i := range items {
		if items[i].RemoteItem != nil {
			return true
		}
	}

	return false
}

// remove deletes one item of the user's own drive by its ID. Its answer is no
// proof of the removal: clear looks again.
func (m *shortcutMaker) remove(ctx context.Context, itemID string) error {
	status, answer, err := m.send(ctx, http.MethodDelete,
		m.baseURL+"/me/drive/items/"+url.PathEscape(itemID), nil, shortcutAnswerLimit)
	if err != nil {
		return err
	}
	if status != http.StatusNoContent && status != http.StatusNotFound {
		return fmt.Errorf("delete: HTTP %d %s", status, printableWith(m.roles, graphErrorText(answer)))
	}

	return nil
}

// children lists a folder of the user's own drive, every page of it, with the
// header without which OneDrive leaves shortcuts out.
func (m *shortcutMaker) children(ctx context.Context, folderRoute string) ([]ownDriveItem, error) {
	var items []ownDriveItem
	next := m.baseURL + "/me/drive/" + folderRoute + "/children"
	for next != "" {
		status, body, err := m.send(ctx, http.MethodGet, next, nil, shortcutListingLimit)
		if err != nil {
			return nil, err
		}
		if status != http.StatusOK {
			return nil, fmt.Errorf("list the drive: HTTP %d %s", status, printableWith(m.roles, graphErrorText(body)))
		}
		var page ownDrivePage
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("decode a listing of the drive: %w", err)
		}
		if page.NextLink == next || page.NextLink != "" && !strings.HasPrefix(page.NextLink, m.baseURL+"/") {
			return nil, errors.New("list the drive: the next page's link is not one to follow")
		}
		items = append(items, page.Value...)
		next = page.NextLink
	}

	return items, nil
}

// send sends one request, once, and returns the answer's status and at most
// limit bytes of its body. The status is 0 when there was no answer.
func (m *shortcutMaker) send(ctx context.Context, method, target string, body any, limit int64) (int, []byte, error) {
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
	token, err := m.token(ctx)
	if err != nil {
		return 0, nil, fmt.Errorf("load the token: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", "onedrive-go/e2e-shortcut")
	req.Header.Set("Prefer", "Include-Feature=AddToOneDrive")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}

	resp, err := m.client.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("send the request: %w", err)
	}
	defer resp.Body.Close()

	answer, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return resp.StatusCode, nil, fmt.Errorf("read the answer: %w", err)
	}

	return resp.StatusCode, answer, nil
}
