package driveops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// emptyItemDrive is a folder of OneDrive with at most one file, big.bin. Its
// eTag moves whenever an upload session on it is opened or canceled, although
// no content landed.
type emptyItemDrive struct {
	tmMockUploader
	t        *testing.T
	item     *graph.Item // nil: no file has the name
	theirs   *graph.Item // what a person renamed or moved
	created  int
	changes  int
	expires  time.Duration
	attempts []error // what each sending of the content ends with; nil stores it
	openErr  error   // refuses a session on the file that is there
	mayMake  bool    // UploadOpts.Changes was last told of a change
	offline  int     // how many reads and removals of an item fail from now on
	sending  func()  // what somebody does while the content is sent
}

// takeAway gives the file another name or another folder, as a person does.
func (d *emptyItemDrive) takeAway(at graph.Place) {
	d.item.Name, d.item.ParentID = at.Name, at.ParentID
	d.touch()
	d.item, d.theirs = nil, d.item
}

var errOffline = errors.New("no route to host")

// find is the item itemID, wherever it is.
func (d *emptyItemDrive) find(itemID string) (*graph.Item, error) {
	if d.offline > 0 {
		d.offline--
		return nil, errOffline
	}
	for _, item := range []*graph.Item{d.item, d.theirs} {
		if item != nil && item.ID == itemID {
			return item, nil
		}
	}

	return nil, statusError(http.StatusNotFound, graph.ErrNotFound)
}

func (d *emptyItemDrive) touch() {
	d.changes++
	d.item.ETag = fmt.Sprintf(`"%s,%d"`, d.item.ID, d.changes)
}

func (d *emptyItemDrive) open() *graph.UploadSession {
	d.touch()

	return &graph.UploadSession{
		UploadURL: graph.UploadURL(fmt.Sprintf("https://upload.example.com/%d", d.changes)),
		ItemID:    d.item.ID, ExpirationTime: time.Now().Add(d.expires),
	}
}

func (d *emptyItemDrive) CreateUploadSession(
	context.Context, driveid.ID, string, string, int64, time.Time,
) (*graph.UploadSession, error) {
	if d.offline > 0 {
		return nil, errOffline
	}
	if d.item != nil {
		return nil, statusError(http.StatusConflict, graph.ErrConflict)
	}
	assert.True(d.t, d.mayMake, "a file is created only once the caller was told of a change")
	d.created++
	d.item = &graph.Item{ID: fmt.Sprintf("item-%d", d.created), Name: "big.bin", ParentID: "parent", QuickXorHash: tmHashBytes(nil)}
	d.touch()
	createdETag := d.item.ETag
	session := d.open()
	session.CreatedETag = createdETag

	return session, nil
}

func (d *emptyItemDrive) CreateUploadSessionForItem(
	_ context.Context, _ driveid.ID, itemID, ifMatch string, _ int64, _ time.Time,
) (*graph.UploadSession, error) {
	switch {
	case d.openErr != nil:
		return nil, d.openErr
	case d.item == nil || d.item.ID != itemID:
		return nil, statusError(http.StatusNotFound, graph.ErrNotFound)
	case ifMatch != d.item.ETag:
		return nil, statusError(http.StatusPreconditionFailed, graph.ErrPreconditionFailed)
	}

	return d.open(), nil
}

func (d *emptyItemDrive) UploadFromSession(
	_ context.Context, _ *graph.UploadSession, content io.ReaderAt, size int64, _ graph.ProgressFunc,
) (*graph.Item, error) {
	if _, err := content.ReadAt(make([]byte, 1), 0); err != nil {
		return nil, fmt.Errorf("reading the content: %w", err)
	}
	if d.sending != nil {
		d.sending()
		d.sending = nil
	}
	answer := d.attempts[0]
	d.attempts = d.attempts[1:]
	if answer != nil {
		return nil, answer
	}
	stored := tmUploadedItem(d.t, d.item.ID, content, size)
	d.item = stored
	d.touch()

	return stored, nil
}

func (d *emptyItemDrive) ResumeUpload(
	ctx context.Context, session *graph.UploadSession, content io.ReaderAt, size int64, progress graph.ProgressFunc,
) (*graph.Item, error) {
	return d.UploadFromSession(ctx, session, content, size, progress)
}

func (d *emptyItemDrive) CancelUploadSession(context.Context, *graph.UploadSession) error {
	if d.item != nil {
		d.touch()
	}

	return nil
}

func (d *emptyItemDrive) GetItem(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
	item, err := d.find(itemID)
	if err != nil {
		return nil, err
	}
	found := *item

	return &found, nil
}

func (d *emptyItemDrive) RemoveEmptyItem(
	_ context.Context, _ driveid.ID, itemID string, at graph.Place,
) (bool, error) {
	item, err := d.find(itemID)
	switch {
	case errors.Is(err, graph.ErrNotFound):
		return true, nil
	case err != nil:
		return false, err
	case !item.IsUnfilledCreate(at):
		return false, nil
	}
	if item == d.theirs {
		d.theirs = nil
	} else {
		d.item = nil
	}

	return true, nil
}

var errCreatedNotRecorded = errors.New("the record cannot be written")

// emptyItemCase is one or two attempts to upload a large new file.
type emptyItemCase struct {
	name     string
	expires  time.Duration
	attempts []error // one for each sending of the content
	between  func(d *emptyItemDrive)
	changed  bool  // the file has other content at the second attempt
	noRecord bool  // the caller cannot record the created item
	want     error // what the last attempt fails with; nil: the file is stored
	wantKept bool  // the record and the item are there for the next attempt
	created  int   // how many files were created in all
}

func emptyItemCases() []emptyItemCase {
	refused := statusError(http.StatusBadRequest, graph.ErrBadRequest)
	notFound := statusError(http.StatusNotFound, graph.ErrNotFound)
	gone := fmt.Errorf("%w: %w", graph.ErrUploadSessionExpired, notFound)
	dropped := io.ErrUnexpectedEOF
	theirs := func(d *emptyItemDrive) {
		d.item.Size, d.item.QuickXorHash = 6, tmHashBytes([]byte("theirs"))
		d.touch()
	}

	return []emptyItemCase{
		{name: "interrupted", attempts: []error{dropped}, want: dropped, wantKept: true, created: 1},
		{name: "the last fragment not answered", attempts: []error{finalFragment(context.DeadlineExceeded)}, want: context.DeadlineExceeded, wantKept: true, created: 1},
		{name: "the last fragment not readable here", attempts: []error{finalFragment(dropped)}, want: dropped, wantKept: true, created: 1},
		{name: "a fragment refused", attempts: []error{refused}, want: graph.ErrBadRequest, created: 1},
		{name: "the last fragment refused", attempts: []error{finalFragment(refused)}, want: graph.ErrBadRequest, created: 1},
		{name: "a fragment's 404", attempts: []error{notFound}, want: ErrUploadSessionInvalidated, created: 1},
		{name: "not recorded", noRecord: true, want: errCreatedNotRecorded, created: 1},
		{name: "resumed", attempts: []error{dropped, nil}, created: 1},
		{name: "resumed, then refused", attempts: []error{dropped, refused}, want: graph.ErrBadRequest, created: 1},
		{name: "resumed, gone before its expiry", attempts: []error{dropped, gone}, want: ErrUploadSessionInvalidated, created: 1},
		{name: "resumed, expired", expires: -time.Hour, attempts: []error{dropped, gone, nil}, created: 1},
		{
			name: "resumed, finished with the item still empty", created: 1,
			attempts: []error{finalFragment(context.DeadlineExceeded), graph.ErrUploadSessionComplete, nil},
		},
		{
			name: "resumed, started over, then refused", want: graph.ErrBadRequest, created: 1,
			attempts: []error{dropped, graph.ErrUploadSessionComplete, refused},
		},
		{
			name: "resumed, started over, and no session to be had", want: graph.ErrThrottled, created: 1,
			attempts: []error{dropped, graph.ErrUploadSessionComplete},
			between:  func(d *emptyItemDrive) { d.openErr = statusError(http.StatusTooManyRequests, graph.ErrThrottled) },
		},
		{
			name: "resumed, finished, and somebody removed the item", attempts: []error{dropped, graph.ErrUploadSessionComplete, nil},
			created: 2, between: func(d *emptyItemDrive) { d.item = nil },
		},
		{name: "the file changed", changed: true, attempts: []error{dropped, nil}, created: 1},
		{name: "the file changed, then refused", changed: true, attempts: []error{dropped, refused}, want: graph.ErrBadRequest, created: 1},
		{
			name: "the file changed and somebody removed the item", changed: true, attempts: []error{dropped, nil}, created: 2,
			between: func(d *emptyItemDrive) { d.item = nil },
		},
		{
			name: "the file changed and somebody wrote into the item", changed: true, attempts: []error{dropped},
			want: graph.ErrConflict, created: 1, between: theirs,
		},
		{
			name: "somebody wrote into the item", attempts: []error{dropped, notFound},
			want: ErrUploadSessionInvalidated, created: 1, between: theirs,
		},
	}
}

// Validates: R-5.2.4, R-5.6.12, R-5.6.14, R-5.6.15
//
// The empty item of a large new file lives exactly as long as the record of
// its session. While the record stays, the next attempt goes on in both. A
// record that ends without the file takes the item with it, unless the same
// attempt goes on in the item; content somebody else put there stays.
func TestSessionUpload_TheEmptyItemLivesAsLongAsTheRecordOfItsSession(t *testing.T) {
	t.Parallel()

	for _, tc := range emptyItemCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			testEmptyItem(t, &tc)
		})
	}
}

func testEmptyItem(t *testing.T, tc *emptyItemCase) {
	t.Helper()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	localPath, _, _ := sessionTestFile(t, dir)
	drive := &emptyItemDrive{t: t, attempts: tc.attempts, expires: time.Hour}
	if tc.expires != 0 {
		drive.expires = tc.expires
	}
	tm := newTestTM(&tmMockDownloader{}, drive, store)
	upload := func() error {
		_, err := tm.UploadFile(t.Context(), driveid.New("d1"), "parent", "big.bin", localPath, UploadOpts{
			OnCreated: func(string) error {
				if tc.noRecord {
					return errCreatedNotRecorded
				}

				return nil
			},
			Changes: func(changes bool) error {
				drive.mayMake = changes
				return nil
			},
		})

		return err
	}

	err := upload()
	if len(drive.attempts) > 0 || tc.between != nil {
		require.Error(t, err)
		require.True(t, hasUploadRecord(t, store, localPath), "the first attempt can be resumed")
		if tc.between != nil {
			tc.between(drive)
		}
		if tc.changed {
			require.NoError(t, os.WriteFile(localPath, make([]byte, persistedSessionMinSize+9), 0o600))
		}
		err = upload()
	}

	assert.Empty(t, drive.attempts, "nothing is sent more or less often than it has to be")
	assert.Equal(t, tc.created, drive.created)
	assert.Equal(t, tc.wantKept, hasUploadRecord(t, store, localPath))
	if tc.want == nil {
		require.NoError(t, err)
		assert.NotZero(t, drive.item.Size)

		return
	}
	require.ErrorIs(t, err, tc.want)
	emptyItem := drive.item != nil && drive.item.Size == 0
	assert.Equal(t, tc.wantKept, emptyItem, "the empty item is there exactly when the record is")
	if !errors.Is(tc.want, graph.ErrConflict) {
		assert.Equal(t, drive.item == nil, requireOneCreatedItemError(t, err).Removed, "the failure says whether the item is gone")
	}
}
