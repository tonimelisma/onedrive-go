package graph

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// OneDrive may spell the drive ID at the front of an item ID in either letter case, for
// the same item. Whichever answer names an item, a caller gets one spelling of its ID.
//
// Validates: R-6.7.39
func TestItemIDs_HaveOneSpellingInEveryAnswer(t *testing.T) {
	t.Parallel()

	const (
		upper = "0123456789ABCD01!s0a1b"
		lower = "0123456789abcd01!s0a1b"
		item  = `{"id":"` + lower + `","name":"n","parentReference":{"id":"` + lower + `","driveId":"0123456789abcd01"},` +
			`"remoteItem":{"id":"` + lower + `","folder":{}}}`
	)
	drive := driveid.New("0123456789abcd01")
	only := func(items []Item, err error) (*Item, error) {
		if err != nil || len(items) != 1 {
			return nil, errors.Join(err, errors.New("not one item"))
		}

		return &items[0], nil
	}
	for name, tc := range map[string]struct {
		answer string
		ask    func(ctx context.Context, c *Client) (*Item, error)
	}{
		"one item": {item, func(ctx context.Context, c *Client) (*Item, error) { return c.GetItem(ctx, drive, upper) }},
		"a listing": {`{"value":[` + item + `]}`, func(ctx context.Context, c *Client) (*Item, error) {
			return only(c.ListChildren(ctx, drive, upper))
		}},
		"a change list": {`{"value":[` + item + `],"@odata.deltaLink":"/delta?token=t"}`, func(ctx context.Context, c *Client) (*Item, error) {
			items, _, err := c.DeltaFolderAll(ctx, drive, upper, "")

			return only(items, err)
		}},
		"a move": {item, func(ctx context.Context, c *Client) (*Item, error) {
			return c.MoveItem(ctx, drive, upper, "", "n", time.Time{})
		}},
		"a child by name": {item, func(ctx context.Context, c *Client) (*Item, error) {
			return c.GetChildByName(ctx, drive, upper, "n")
		}},
		"a finished copy": {`{"status":"completed","resourceId":"` + lower + `"}`, func(ctx context.Context, c *Client) (*Item, error) {
			copied, err := c.PollCopyStatus(ctx, c.baseURL+"/monitor")
			if err != nil {
				return nil, err
			}

			return &Item{ID: copied.ResourceID, ParentID: upper, RemoteItemID: upper}, nil
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write([]byte(strings.TrimSpace(tc.answer)))
				assert.NoError(t, err)
			}))
			t.Cleanup(srv.Close)

			got, err := tc.ask(t.Context(), newTestClient(t, srv.URL))

			require.NoError(t, err)
			assert.Equal(t, []string{upper, upper, upper}, []string{got.ID, got.ParentID, got.RemoteItemID})
		})
	}
}

// Only the drive ID of a Personal item ID has two spellings: the rest of it, and an ID
// of another form, may differ by letter case from another item's.
//
// Validates: R-6.7.39
func TestItemID(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]string{
		"0123456789abcd01!sAb1": "0123456789ABCD01!sAb1",
		"0123456789ABCD01!sAb1": "0123456789ABCD01!sAb1",
		"123456789abcd01!105":   "123456789ABCD01!105",
		"01abcDEF":              "01abcDEF",
		"shared!abc":            "shared!abc",
		"!abc":                  "!abc",
		"root":                  "root",
		"":                      "",
	} {
		assert.Equal(t, want, itemID(raw), raw)
	}
}
