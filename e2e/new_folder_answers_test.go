package e2e

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/retry"
)

// settlingOneDrive holds one folder, made as it is built, which each of the
// three questions finds after a while of its own. An answer takes 100 ms.
type settlingOneDrive struct {
	made                 time.Time
	create, byID, byPath time.Duration
	createRefusal        string
	silentUntil          time.Duration // no answer to anything before
	creates              []string
}

func (o *settlingOneDrive) RoundTrip(req *http.Request) (*http.Response, error) {
	age := time.Since(o.made)
	if req.Method == http.MethodPost {
		body, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, fmt.Errorf("reading the create: %w", err)
		}
		o.creates = append(o.creates, string(body))
	}
	if err := retry.TimeSleep(req.Context(), 100*time.Millisecond); err != nil {
		return nil, fmt.Errorf("answering: %w", err)
	}
	if age < o.silentUntil {
		return nil, errors.New("connection reset")
	}
	const notThere = `404 {"error":{"code":"itemNotFound","message":"private-name: not found"}}`
	answer := `200 {"id":"folder"}`
	switch req.Method + " " + req.URL.Path {
	case "POST /me/drive/items/folder/children":
		answer = `201 {"id":"child"}`
		if age < o.create {
			answer = o.createRefusal
			if answer == "" {
				answer = notThere
			}
		}
	case "GET /me/drive/items/folder":
		if age < o.byID {
			answer = notThere
		}
	case "GET /me/drive/root:/base/new":
		if age < o.byPath {
			answer = notThere
		}
	default:
		return nil, fmt.Errorf("%s %s: %w", req.Method, req.URL.Path, errors.ErrUnsupported)
	}
	var status int
	if _, err := fmt.Sscanf(answer, "%d", &status); err != nil {
		return nil, fmt.Errorf("reading the fake's own answer: %w", err)
	}

	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(answer[4:])), Request: req}, nil
}

func TestWatchNewFolder_SaysWhatEachQuestionWasAnswered(t *testing.T) {
	t.Parallel()

	for name, tc := range map[string]struct {
		oneDrive settlingOneDrive
		table    []string
		verdict  string
		isUsable bool
	}{
		"settled at once": {
			table:    []string{"create   201 from 0.0 on", "by ID    200 from 0.1 on", "by path  200 from 0.2 on"},
			verdict:  "creates answered 404: 0; right after them the folder was found by ID 0 times and not 0 times, by path 0 and 0",
			isUsable: true,
		},
		"the reads find it first": {
			oneDrive: settlingOneDrive{create: time.Second, byID: 200 * time.Millisecond},
			table: []string{
				"create   404 itemNotFound at 0.0 0.6; 201 from 1.1 on",
				"by ID    404 itemNotFound at 0.1; 200 from 0.7 on",
				"by path  200 from 0.2 on",
			},
			verdict:  "creates answered 404: 2; right after them the folder was found by ID 1 times and not 1 times, by path 2 and 0",
			isUsable: true,
		},
		"just changed": {
			oneDrive: settlingOneDrive{
				create: 500 * time.Millisecond, createRefusal: `409 {"error":{"code":"resourceModified","message":"changed"}}`,
			},
			table:    []string{"create   409 resourceModified at 0.0; 201 from 0.6 on", "by ID    200 from 0.1 on", "by path  200 from 0.2 on"},
			verdict:  "creates answered 404: 0; right after them the folder was found by ID 0 times and not 0 times, by path 0 and 0",
			isUsable: true,
		},
		"no answer at first": {
			oneDrive: settlingOneDrive{silentUntil: 150 * time.Millisecond},
			table:    []string{"create   no answer at 0.0; 201 from 0.6 on", "by ID    no answer at 0.1; 200 from 0.7 on", "by path  200 from 0.2 on"},
			verdict:  "creates answered 404: 0; right after them the folder was found by ID 0 times and not 0 times, by path 0 and 0",
			isUsable: true,
		},
		"never usable": {
			oneDrive: settlingOneDrive{create: time.Hour},
			table: []string{
				"create   404 itemNotFound at 0.0 0.6 1.1 1.6 2.2;", "by ID    200 from 0.1 on", "by path  200 from 0.2 on",
			},
			verdict: "creates answered 404: 5; right after them the folder was found by ID 5 times and not 0 times, by path 5 and 0",
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				oneDrive := tc.oneDrive
				oneDrive.made = time.Now()
				drive := &ownDrive{
					baseURL: "https://onedrive.invalid",
					client:  &http.Client{Transport: &oneDrive},
					token:   func(context.Context) (string, error) { return "any", nil },
					pause:   retry.TimeSleep,
				}

				rounds, err := drive.watchNewFolder(t.Context(), "folder", "base/new", 2*time.Second)
				require.NoError(t, err)
				assert.Equal(t, strings.Join(tc.table, "\n"), newFolderTable(rounds))
				assert.Equal(t, tc.verdict, newFolderVerdict(rounds))
				assert.Equal(t, tc.isUsable, tookACreate(rounds))
				assert.NotContains(t, newFolderTable(rounds), "private-name")
				for i, body := range oneDrive.creates {
					assert.Contains(t, body, fmt.Sprintf(`"name":"child-%d"`, i), "no create meets the child of an earlier one")
				}
			})
		})
	}
}

// The waits of retry.FreshParentPolicy, added up: 0.25, 0.5, 1, 2, 4 and three
// times 8 seconds.
func TestNewFolderBound_IsTheProductsLastTry(t *testing.T) {
	t.Parallel()

	assert.Equal(t, 31750*time.Millisecond, newFolderBound())
}
