package driveops

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// takenItemCase is a create of a large file, of one or two attempts, whose
// empty item somebody takes away in the last one or before it.
type takenItemCase struct {
	name     string
	expires  time.Duration
	attempts []error // one for each sending of the content
	between  bool    // it is taken between the attempts, not in the last one
	changed  bool    // the file has other content at the second attempt
	noRecord bool    // it is taken as the caller fails to record it
	want     error   // what the last attempt fails with; nil: the file is stored
}

func takenItemCases() []takenItemCase {
	refused := statusError(http.StatusBadRequest, graph.ErrBadRequest)
	notFound := statusError(http.StatusNotFound, graph.ErrNotFound)
	gone := fmt.Errorf("%w: %w", graph.ErrUploadSessionExpired, notFound)
	dropped := io.ErrUnexpectedEOF
	unanswered := finalFragment(context.DeadlineExceeded)

	return []takenItemCase{
		{name: "a fragment refused", attempts: []error{refused}, want: graph.ErrBadRequest},
		{name: "the last fragment refused", attempts: []error{finalFragment(refused)}, want: graph.ErrBadRequest},
		{name: "a fragment's 404", attempts: []error{notFound}, want: ErrUploadSessionInvalidated},
		{name: "not recorded", noRecord: true, want: errCreatedNotRecorded},
		{name: "resumed, then refused", attempts: []error{dropped, refused}, want: graph.ErrBadRequest},
		{name: "resumed, gone before its expiry", between: true, attempts: []error{dropped, gone}, want: ErrUploadSessionInvalidated},
		{name: "resumed, expired", between: true, expires: -time.Hour, attempts: []error{dropped, gone, nil}},
		{name: "resumed, started over, then refused", between: true, attempts: []error{dropped, graph.ErrUploadSessionComplete, refused}, want: graph.ErrBadRequest},
		{name: "resumed, finished with the item still empty", between: true, attempts: []error{unanswered, graph.ErrUploadSessionComplete, nil}},
		{name: "the file changed", between: true, changed: true, attempts: []error{dropped, nil}},
		{name: "the file changed, then refused", between: true, changed: true, attempts: []error{dropped, refused}, want: graph.ErrBadRequest},
	}
}

// Validates: R-5.6.14
//
// Whoever renames or moves the empty item of an upload has made it theirs:
// however the create ends, the item stays where they put it, still empty, and
// the file goes to the name it was meant for or nowhere.
func TestSessionUpload_AnItemSomebodyRenamedOrMovedIsTheirs(t *testing.T) {
	t.Parallel()

	for name, at := range map[string]graph.Place{
		"renamed":           {ParentID: "parent", Name: "theirs.bin"},
		"moved":             {ParentID: "elsewhere", Name: "big.bin"},
		"renamed and moved": {ParentID: "elsewhere", Name: "theirs.bin"},
	} {
		for _, tc := range takenItemCases() {
			t.Run(name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()

				testTakenItem(t, &tc, at)
			})
		}
	}
}

func testTakenItem(t *testing.T, tc *takenItemCase, at graph.Place) {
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
					drive.takeAway(at)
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

	if len(tc.attempts) > 1 {
		require.Error(t, upload())
		require.True(t, hasUploadRecord(t, store, localPath), "the first attempt can be resumed")
	}
	switch {
	case tc.between:
		drive.takeAway(at)
	case !tc.noRecord:
		drive.sending = func() { drive.takeAway(at) }
	}
	if tc.changed {
		require.NoError(t, os.WriteFile(localPath, make([]byte, persistedSessionMinSize+9), 0o600))
	}
	err := upload()

	assert.Empty(t, drive.attempts, "nothing is sent more or less often than it has to be")
	require.NotNil(t, drive.theirs, "the item they took is still there")
	assert.Equal(t, at.ParentID, drive.theirs.ParentID)
	assert.Equal(t, at.Name, drive.theirs.Name)
	assert.Zero(t, drive.theirs.Size, "nothing was written into it")
	assert.False(t, hasUploadRecord(t, store, localPath))
	if tc.want != nil {
		require.ErrorIs(t, err, tc.want)
		assert.Nil(t, drive.item, "and nothing else is left")

		return
	}
	require.NoError(t, err)
	require.NotNil(t, drive.item, "the file is where it was meant to go")
	assert.NotZero(t, drive.item.Size)
}

// Validates: R-5.6.14
//
// The record goes last: while OneDrive cannot be asked what became of the item,
// the record keeps pointing to it, and the next attempt goes on in it.
func TestSessionUpload_TheRecordStaysUntilTheItemIsSettled(t *testing.T) {
	t.Parallel()

	refused := statusError(http.StatusBadRequest, graph.ErrBadRequest)
	gone := fmt.Errorf("%w: %w", graph.ErrUploadSessionExpired, statusError(http.StatusNotFound, graph.ErrNotFound))
	for _, tc := range []struct {
		name     string
		attempts []error
		offline  int  // from the end of the first attempt's sending, or before the second
		changed  bool // the file has other content at the second attempt
	}{
		{name: "refused, and the removal fails", attempts: []error{refused, gone, nil}, offline: 1},
		{name: "the file changed, and the read and the removal fail", attempts: []error{io.ErrUnexpectedEOF, nil}, offline: 2, changed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			store := NewSessionStore(dir, slog.Default())
			localPath, _, _ := sessionTestFile(t, dir)
			drive := &emptyItemDrive{t: t, attempts: tc.attempts, expires: time.Hour, mayMake: true}
			tm := newTestTM(&tmMockDownloader{}, drive, store)
			upload := func() error {
				_, err := tm.UploadFile(t.Context(), driveid.New("d1"), "parent", "big.bin", localPath, UploadOpts{})
				return err
			}

			if tc.changed {
				require.Error(t, upload())
				require.NoError(t, os.WriteFile(localPath, make([]byte, persistedSessionMinSize+9), 0o600))
				drive.offline = tc.offline
			} else {
				drive.sending = func() { drive.offline = tc.offline }
			}
			require.Error(t, upload())
			require.NotNil(t, drive.item)
			assert.Zero(t, drive.offline)
			assert.True(t, hasUploadRecord(t, store, localPath), "an item that is there has its record")

			require.NoError(t, upload())
			assert.Equal(t, 1, drive.created, "the next attempt goes on in the item")
			assert.NotZero(t, drive.item.Size)
			assert.Empty(t, drive.attempts)
			assert.False(t, hasUploadRecord(t, store, localPath))
		})
	}
}

// Validates: R-5.6.14
//
// No attempt can go on in the item of a session that could not be recorded, so an
// upload that is cut off then removes it.
func TestSessionUpload_AnItemWithoutARecordGoesWithItsUpload(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, sessionSubdir), nil, 0o600), "no record can be written")
	localPath, _, _ := sessionTestFile(t, dir)
	drive := &emptyItemDrive{t: t, attempts: []error{io.ErrUnexpectedEOF}, expires: time.Hour, mayMake: true}
	tm := newTestTM(&tmMockDownloader{}, drive, NewSessionStore(dir, slog.Default()))

	_, err := tm.UploadFile(t.Context(), driveid.New("d1"), "parent", "big.bin", localPath, UploadOpts{})

	require.ErrorIs(t, err, io.ErrUnexpectedEOF)
	assert.Nil(t, drive.item)
	assert.True(t, requireOneCreatedItemError(t, err).Removed)
}
