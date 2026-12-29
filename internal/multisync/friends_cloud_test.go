package multisync

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	stdsync "sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/pkg/quickxorhash"
)

// What a request asks of an item, by the last part of its path.
const (
	actionChildren = "children"
	actionDelta    = "delta"
	actionContent  = "content"
)

const friendsCloudDate = "2026-04-03T00:00:00Z"

// friendsItem is one item on friendsCloud: a folder, a file with its content, or a
// shortcut to the folder target.
type friendsItem struct {
	id, drive, parent, name string
	folder                  bool
	content, target         string
	// changed is the number of the item's last change, and tag its eTag's: that of
	// a folder changes with what is in it.
	changed, tag int
}

// friendsCloud is OneDrive with the user's own drive and drives of friends, which
// share folders with the user. It answers as docs/reference/graph-api-quirks.md
// says: a delete with an old eTag is refused, and the change list of a folder tells
// of a deleted folder without what was in it.
type friendsCloud struct {
	t   *testing.T
	url string

	mu      stdsync.Mutex // guards what is below
	items   map[string]*friendsItem
	gone    []friendsGone
	changes int
	made    int
	// silent is the folders whose content OneDrive does not list, and closed those
	// that it lets the user do nothing with. unhashed is the files it tells no hash of.
	silent, closed, unhashed map[string]bool
	// deletesLast has a change list tell of the deletes after the rest.
	deletesLast bool
	// remakesShortcuts has a shortcut that is moved to another folder be a new item.
	remakesShortcuts bool
	// hidesShortcuts has no shortcut be found by its item ID, and ignoresMoves has a
	// shortcut stay where it is though its move is answered with 200.
	hidesShortcuts, ignoresMoves bool
	// listed is how often it was asked what is in a folder.
	listed int
	// asked, when set, hears of each request for an item before it is answered. A status
	// other than 0 refuses the request.
	asked func(r *http.Request, item *friendsItem, action string) int
	// answersMove, when set, changes what the move of a shortcut is answered with.
	answersMove func(answer map[string]any)
}

type friendsGone struct {
	item    friendsItem
	above   []string
	changed int
}

// friendsRoot is the root folder of a drive.
func friendsRoot(drive string) string { return "root-" + drive }

func newFriendsCloud(t *testing.T, drives ...string) *friendsCloud {
	t.Helper()

	c := &friendsCloud{
		t: t, items: map[string]*friendsItem{}, changes: 1,
		silent: map[string]bool{}, closed: map[string]bool{}, unhashed: map[string]bool{},
	}
	for _, drive := range drives {
		c.items[friendsRoot(drive)] = &friendsItem{id: friendsRoot(drive), drive: drive, name: "root", folder: true}
	}

	return c
}

// Validates: R-2.8.6
//
// OneDrive answers one request while the content of another is on its way. Sync relies on
// that: it sends the last byte of an upload only once a look at OneDrive has its answers.
func TestFriendsCloud_AnswersWhileAnUploadIsOnItsWay(t *testing.T) {
	t.Parallel()

	cloud := newFriendsCloud(t, ownDrive)
	file := cloud.put(&friendsItem{drive: ownDrive, parent: ownRoot, name: "a.txt", content: "old"})
	content, sent := io.Pipe()
	upload := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/upload/"+file.id, content)
	uploaded := make(chan struct{})
	go func() {
		defer close(uploaded)
		cloud.ServeHTTP(httptest.NewRecorder(), upload)
	}()
	_, err := io.WriteString(sent, "ne") // it is read, so the request is being answered
	require.NoError(t, err)

	looked := make(chan string, 1)
	go func() { looked <- cloud.tree(ownRoot) }()
	select {
	case tree := <-looked:
		assert.Equal(t, "a.txt=old", tree)
	case <-time.After(10 * time.Second):
		assert.Fail(t, "OneDrive answers nothing while it waits for the content of an upload")
	}
	_, err = io.WriteString(sent, "w")
	require.NoError(t, err)
	require.NoError(t, sent.Close())
	<-uploaded

	assert.Equal(t, "a.txt=new", cloud.tree(ownRoot))
}

// edit changes what is on OneDrive.
func (c *friendsCloud) edit(change func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change()
}

func (c *friendsCloud) put(item *friendsItem) *friendsItem {
	if item.id == "" {
		c.made++
		item.id = fmt.Sprintf("item-%d", c.made)
	}
	c.items[item.id] = item
	c.changed(item)

	return item
}

func (c *friendsCloud) changed(item *friendsItem) {
	c.changes++
	item.changed, item.tag = c.changes, c.changes
	for _, id := range c.above(item.id) {
		c.items[id].tag = c.changes
	}
}

func (c *friendsCloud) move(id, parent, name string) *friendsItem {
	item := c.items[id]
	if c.remakesShortcuts && item.target != "" && parent != item.parent {
		moved := c.remove(id)
		moved.id, moved.parent, moved.name = "", parent, name

		return c.put(&moved)
	}
	item.parent, item.name = parent, name
	c.changed(item)

	return item
}

func (c *friendsCloud) remove(id string) friendsItem {
	item, above := *c.items[id], c.above(id)
	c.drop(id)
	c.changes++
	c.gone = append(c.gone, friendsGone{item: item, above: above, changed: c.changes})

	return item
}

func (c *friendsCloud) drop(id string) {
	for _, item := range c.in(id) {
		c.drop(item.id)
	}
	delete(c.items, id)
}

func (c *friendsCloud) above(id string) []string {
	var above []string
	for item := c.items[id]; item != nil && item.parent != ""; item = c.items[item.parent] {
		above = append(above, item.parent)
	}

	return above
}

// in is the items in the folder id, by name.
func (c *friendsCloud) in(id string) []*friendsItem {
	var items []*friendsItem
	for _, item := range c.items {
		if item.parent == id {
			items = append(items, item)
		}
	}
	slices.SortFunc(items, func(a, b *friendsItem) int { return strings.Compare(a.name, b.name) })

	return items
}

func (c *friendsCloud) named(parent, name string) *friendsItem {
	for _, item := range c.in(parent) {
		if namekey.Equal(item.name, name) {
			return item
		}
	}

	return nil
}

// tree is what is below the folder id, one item a word: a folder ends in a
// slash, a shortcut in an arrow, a file in its content.
func (c *friendsCloud) tree(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()

	return strings.Join(c.words(id, ""), " ")
}

func (c *friendsCloud) words(id, below string) []string {
	var words []string
	for _, item := range c.in(id) {
		at := path.Join(below, item.name)
		switch {
		case item.target != "":
			words = append(words, at+"->")
		case item.folder:
			words = append(append(words, at+"/"), c.words(item.id, at)...)
		default:
			words = append(words, at+"="+item.content)
		}
	}

	return words
}

func (c *friendsCloud) body(item *friendsItem) map[string]any {
	body := map[string]any{
		"id": item.id, "name": item.name, "size": len(item.content), "eTag": strconv.Itoa(item.tag),
		"createdDateTime": friendsCloudDate, "lastModifiedDateTime": friendsCloudDate,
		"fileSystemInfo": map[string]any{"lastModifiedDateTime": friendsCloudDate},
	}
	if item.parent == "" {
		body["root"] = map[string]any{}
	} else {
		body["parentReference"] = map[string]any{"id": item.parent, "driveId": item.drive}
	}
	switch {
	case item.target != "":
		body["remoteItem"] = map[string]any{
			"id": item.target, "folder": map[string]any{},
			"parentReference": map[string]any{"driveId": c.items[item.target].drive, "id": "up"},
		}
	case item.folder:
		body["folder"] = map[string]any{}
	default:
		hash := quickxorhash.New()
		if _, err := io.WriteString(hash, item.content); err != nil {
			assert.Fail(c.t, "hash a file", err)
		}
		body["file"] = map[string]any{"hashes": map[string]any{"quickXorHash": base64.StdEncoding.EncodeToString(hash.Sum(nil))}}
		if c.unhashed[item.id] {
			body["file"] = map[string]any{}
		}
	}

	return body
}

func (c *friendsCloud) answer(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	assert.NoError(c.t, json.NewEncoder(w).Encode(body))
}

func (c *friendsCloud) refuse(w http.ResponseWriter, status int, code string) {
	c.answer(w, status, map[string]any{"error": map[string]any{"code": code, "message": code}})
}

func (c *friendsCloud) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	content, err := io.ReadAll(r.Body) // before the lock: sync can want an answer before it sends the rest
	if err != nil {
		assert.Fail(c.t, "read a request", err)

		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if id, ok := strings.CutPrefix(r.URL.Path, "/upload/"); ok {
		if r.Method == http.MethodDelete { // the upload is given up
			w.WriteHeader(http.StatusNoContent)

			return
		}
		c.write(w, r, c.items[id], "content", content)

		return
	}
	drive, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.EscapedPath(), "/drives/"), "/")
	if rest == "" {
		c.answer(w, http.StatusOK, map[string]any{"id": drive, "driveType": "personal"})

		return
	}
	id, action := friendsRoot(drive), ""
	if below, ok := strings.CutPrefix(rest, "items/"); ok {
		var folder string
		folder, action, _ = strings.Cut(below, "/")
		id = c.ids(drive, strings.TrimSuffix(folder, ":"))
		if strings.HasSuffix(folder, ":") {
			id, action = c.follow(id, action)
		}
	} else if below, ok := strings.CutPrefix(rest, "root:/"); ok {
		id, action = c.follow(id, below)
	} else {
		action = strings.TrimPrefix(strings.TrimPrefix(rest, "root"), "/")
	}
	item := c.items[id]
	if item == nil {
		c.refuse(w, http.StatusNotFound, "itemNotFound")

		return
	}
	status := 0
	if c.asked != nil {
		status = c.asked(r, item, action)
	}
	if c.closed[item.id] {
		status = http.StatusForbidden
	}
	if status != 0 {
		c.refuse(w, status, "accessDenied")

		return
	}
	if want := strings.Trim(r.Header.Get("If-Match"), `"`); want != "" && want != strconv.Itoa(item.tag) {
		c.refuse(w, http.StatusPreconditionFailed, "resourceModified")

		return
	}
	if r.Method == http.MethodGet {
		c.read(w, r, item, action)
	} else {
		c.write(w, r, item, action, content)
	}
}

// ids is the item ID that a request on the drive means by id.
func (c *friendsCloud) ids(drive, id string) string {
	if id == "root" {
		return friendsRoot(drive)
	}

	return id
}

// follow is the item at a path below the folder id, and what is asked of it.
func (c *friendsCloud) follow(id, escaped string) (found, action string) {
	at, action, _ := strings.Cut(escaped, ":")
	for part := range strings.SplitSeq(at, "/") {
		name, err := url.PathUnescape(part)
		if err != nil {
			assert.Fail(c.t, "read a path", err)
		}
		item := c.named(id, name)
		if item == nil {
			return "", action
		}
		id = item.id
	}

	return id, strings.TrimPrefix(action, "/")
}

func (c *friendsCloud) read(w http.ResponseWriter, r *http.Request, item *friendsItem, action string) {
	switch action {
	case "":
		if c.hidesShortcuts && item.target != "" {
			c.refuse(w, http.StatusNotFound, "itemNotFound")

			return
		}
		c.answer(w, http.StatusOK, c.body(item))
	case actionContent:
		if _, err := io.WriteString(w, item.content); err != nil {
			assert.Fail(c.t, "answer with a file", err)
		}
	case "permissions":
		c.answer(w, http.StatusOK, map[string]any{"value": []any{map[string]any{"id": "p", "roles": []string{"write"}}}})
	case actionChildren:
		c.listed++
		if c.silent[item.id] {
			c.refuse(w, http.StatusBadRequest, "invalidRequest")

			return
		}
		values := []map[string]any{}
		for _, child := range c.in(item.id) {
			values = append(values, c.body(child))
		}
		c.answer(w, http.StatusOK, map[string]any{"value": values})
	case actionDelta:
		if c.silent[item.id] {
			c.refuse(w, http.StatusBadRequest, "invalidRequest")

			return
		}
		c.listed++
		c.delta(w, r, item)
	default:
		assert.Fail(c.t, "a request the test's OneDrive does not know", "%s %s", r.Method, r.URL)
		c.refuse(w, http.StatusNotImplemented, "notSupported")
	}
}

func (c *friendsCloud) delta(w http.ResponseWriter, r *http.Request, folder *friendsItem) {
	since := 0
	if token := r.URL.Query().Get("token"); token != "" {
		var err error
		since, err = strconv.Atoi(token)
		assert.NoError(c.t, err)
	}
	values, deletes := []map[string]any{c.body(folder)}, []map[string]any{}
	for i := range c.gone {
		if gone := &c.gone[i]; since > 0 && gone.changed > since && slices.Contains(gone.above, folder.id) {
			deletes = append(deletes, map[string]any{
				"id": gone.item.id, "name": gone.item.name, "deleted": map[string]any{},
				"parentReference": map[string]any{"id": gone.item.parent, "driveId": gone.item.drive},
			})
		}
	}
	if !c.deletesLast {
		values, deletes = append(values, deletes...), nil
	}
	var below []*friendsItem
	for _, item := range c.items {
		if item.changed > since && slices.Contains(c.above(item.id), folder.id) {
			below = append(below, item)
		}
	}
	slices.SortFunc(below, func(a, b *friendsItem) int { return a.changed - b.changed })
	for _, item := range below {
		values = append(values, c.body(item))
	}
	c.answer(w, http.StatusOK, map[string]any{
		"value": append(values, deletes...), "@odata.deltaLink": fmt.Sprintf("%s%s?token=%d", c.url, r.URL.Path, c.changes),
	})
}

func (c *friendsCloud) write(w http.ResponseWriter, r *http.Request, item *friendsItem, action string, content []byte) {
	var asked struct {
		Name            string          `json:"name"`
		File            json.RawMessage `json:"file"`
		ParentReference struct {
			ID string `json:"id"`
		} `json:"parentReference"` //nolint:tagliatelle // OneDrive's name
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPatch {
		if err := json.Unmarshal(content, &asked); err != nil {
			assert.Fail(c.t, "decode a request", err)

			return
		}
	}
	switch r.Method + " " + action {
	case "POST children":
		if c.named(item.id, asked.Name) != nil {
			c.refuse(w, http.StatusConflict, "nameAlreadyExists")

			return
		}
		made := c.put(&friendsItem{drive: item.drive, parent: item.id, name: asked.Name, folder: asked.File == nil})
		c.answer(w, http.StatusCreated, c.body(made))
	case "POST createUploadSession":
		c.answer(w, http.StatusOK, map[string]any{"uploadUrl": c.url + "/upload/" + item.id, "expirationDateTime": "2099-01-01T00:00:00Z"})
	case "PUT content":
		item.content = string(content)
		c.changed(item)
		c.answer(w, http.StatusOK, c.body(item))
	case "PATCH ":
		c.patch(w, item, asked.ParentReference.ID, asked.Name)
	case "DELETE ":
		c.remove(item.id)
		w.WriteHeader(http.StatusNoContent)
	default:
		assert.Fail(c.t, "a request the test's OneDrive does not know", "%s %s", r.Method, r.URL)
		c.refuse(w, http.StatusNotImplemented, "notSupported")
	}
}

// patch moves and renames an item; an empty argument leaves that as it is.
func (c *friendsCloud) patch(w http.ResponseWriter, item *friendsItem, newParent, newName string) {
	parent, name := item.parent, item.name
	if newParent != "" {
		parent = c.ids(item.drive, newParent)
	}
	if newName != "" {
		name = newName
	}
	if other := c.named(parent, name); other != nil && other != item {
		c.refuse(w, http.StatusConflict, "nameAlreadyExists")

		return
	}
	if !c.ignoresMoves || item.target == "" {
		item = c.move(item.id, parent, name)
	}
	answer := c.body(item)
	if c.answersMove != nil && item.target != "" {
		c.answersMove(answer)
	}
	c.answer(w, http.StatusOK, answer)
}
