package driveops

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// crashedCreateRecord saves the session record a create leaves when the
// process dies mid-upload, naming the item it made.
func crashedCreateRecord(t *testing.T, store *SessionStore, localPath, hash, itemID string) {
	t.Helper()

	saveUploadRecord(t, store, localPath, &SessionRecord{
		SessionURL:  "https://upload.example.com/crashed-create",
		FileHash:    hash,
		ParentID:    "parent",
		Name:        "big.bin",
		ItemID:      itemID,
		CreatedETag: `"created"`,
	})
}

// Validates: R-5.2.4, R-5.6.15
//
// A create killed mid-upload leaves its session record. The next pass adopts
// the empty item and uploads to it by ID. That overwrite must resume the create's session, not
// open a fresh one and send every byte again, and it must clean the create's
// record up once it is done.
func TestUploadFileToItem_ResumesTheSessionACrashedCreateLeft(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	localPath, _, hash := sessionTestFile(t, dir)
	crashedCreateRecord(t, store, localPath, hash, "item-1")

	resumed := false
	ul := &tmItemSessionUploader{tmMockUploader: tmMockUploader{
		resumeUploadFn: func(_ context.Context, session *graph.UploadSession, content io.ReaderAt, size int64, _ graph.ProgressFunc) (*graph.Item, error) {
			resumed = true
			assert.Equal(t, graph.UploadURL("https://upload.example.com/crashed-create"), session.UploadURL)

			return tmUploadedItem(t, "item-1", content, size), nil
		},
	}}
	tm := newTestTM(&tmMockDownloader{}, ul, store)

	result, err := tm.UploadFileToItem(t.Context(), driveid.New("d1"), "item-1", localPath, UploadOpts{IfMatch: `"live"`})
	require.NoError(t, err)
	assert.True(t, resumed, "the overwrite must resume the create's session")
	assert.Empty(t, ul.ifMatches, "no fresh session may be opened while the create's session can be resumed")
	assert.Equal(t, "item-1", result.Item.ID)

	assert.False(t, hasUploadRecord(t, store, localPath), "the create's record must be gone after the upload completes")
}

// Validates: R-5.2.4, R-5.6.13
//
// The create's record names this item but recorded other content: the file
// changed after the crash. The record is dropped and its server session
// canceled, like any record for different content, and a fresh session is
// opened.
func TestUploadFileToItem_DropsACreateRecordForOtherContent(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	localPath, data, hash := sessionTestFile(t, dir)
	crashedCreateRecord(t, store, localPath, "other-content-hash", "item-1")

	ul := &tmItemSessionUploader{tmMockUploader: tmMockUploader{
		resumeUploadFn: func(_ context.Context, _ *graph.UploadSession, _ io.ReaderAt, _ int64, _ graph.ProgressFunc) (*graph.Item, error) {
			assert.Fail(t, "a session for other content must not be resumed")
			return nil, assert.AnError
		},
		uploadFromSessionFn: func(_ context.Context, _ *graph.UploadSession, _ io.ReaderAt, _ int64, _ graph.ProgressFunc) (*graph.Item, error) {
			return &graph.Item{ID: "item-1", Size: int64(len(data)), QuickXorHash: hash}, nil
		},
	}}
	tm := newTestTM(&tmMockDownloader{}, ul, store)

	_, err := tm.UploadFileToItem(t.Context(), driveid.New("d1"), "item-1", localPath, UploadOpts{IfMatch: `"live"`})
	require.NoError(t, err)
	assert.Equal(t, []string{`"live"`}, ul.ifMatches, "the overwrite opens its own session")
	assert.Equal(t, []graph.UploadURL{"https://upload.example.com/crashed-create"}, ul.canceledSessions,
		"the stale create session is canceled on the server when its record is dropped")

	assert.False(t, hasUploadRecord(t, store, localPath), "a record for other content is dropped")
}

// targetsUploader is a drive that lets a create of any name but a taken one
// make an empty item "item of <parent>/<name>", as OneDrive does before the
// first content is sent, and answers a session by the item it writes. onSend,
// when set, runs in the middle of sending content to an item.
type targetsUploader struct {
	tmMockUploader
	t       *testing.T
	items   map[string]int64 // the size of each item
	resumed []string
	onSend  func(itemID string) error
	// canceledBeforeRead is canceledSessions when an item was last read.
	canceledBeforeRead []graph.UploadURL
}

const targetsUploadURL = "https://upload.example.com/"

func newTargetsUploader(t *testing.T) *targetsUploader {
	t.Helper()

	return &targetsUploader{t: t, items: map[string]int64{"item-a": 1, "item-b": 1}}
}

func (u *targetsUploader) CreateUploadSession(
	_ context.Context, _ driveid.ID, parentID, name string, _ int64, _ time.Time,
) (*graph.UploadSession, error) {
	itemID := "item of " + path.Join(parentID, name)
	if _, taken := u.items[itemID]; taken {
		return nil, graph.ErrConflict
	}
	u.items[itemID] = 0

	return &graph.UploadSession{UploadURL: graph.UploadURL(targetsUploadURL + itemID), ItemID: itemID, CreatedETag: "created"}, nil
}

func (u *targetsUploader) CreateUploadSessionForItem(
	_ context.Context, _ driveid.ID, itemID, _ string, _ int64, _ time.Time,
) (*graph.UploadSession, error) {
	return &graph.UploadSession{UploadURL: graph.UploadURL(targetsUploadURL + itemID), ItemID: itemID}, nil
}

func (u *targetsUploader) UploadFromSession(
	_ context.Context, session *graph.UploadSession, content io.ReaderAt, size int64, _ graph.ProgressFunc,
) (*graph.Item, error) {
	return u.send(session, content, size)
}

func (u *targetsUploader) ResumeUpload(
	_ context.Context, session *graph.UploadSession, content io.ReaderAt, size int64, _ graph.ProgressFunc,
) (*graph.Item, error) {
	u.resumed = append(u.resumed, session.ItemID)

	return u.send(session, content, size)
}

func (u *targetsUploader) send(session *graph.UploadSession, content io.ReaderAt, size int64) (*graph.Item, error) {
	if u.onSend != nil {
		if err := u.onSend(session.ItemID); err != nil {
			return nil, err
		}
	}
	if slices.Contains(u.canceledSessions, session.UploadURL) {
		return nil, graph.ErrNotFound // a canceled session's answer to its next fragment
	}
	u.items[session.ItemID] = size

	return tmUploadedItem(u.t, session.ItemID, content, size), nil
}

// Validates: R-5.2.4
//
// An interrupted upload of a file left its session record. The same file is
// then uploaded to another place, as another name, into another folder or over
// another item. That upload neither resumes the recorded session, whose
// content would land in the first place, nor ends it: the first upload, asked
// for again, resumes.
func TestUpload_AnotherTargetOfTheFileKeepsItsOwnSession(t *testing.T) {
	t.Parallel()

	type uploadTo func(*TransferManager, string) (*UploadResult, error)
	create := func(parentID, name string) uploadTo {
		return func(tm *TransferManager, localPath string) (*UploadResult, error) {
			return tm.UploadFile(t.Context(), driveid.New("d1"), parentID, name, localPath, UploadOpts{})
		}
	}
	overwrite := func(itemID string) uploadTo {
		return func(tm *TransferManager, localPath string) (*UploadResult, error) {
			return tm.UploadFileToItem(t.Context(), driveid.New("d1"), itemID, localPath, UploadOpts{})
		}
	}
	for _, tc := range []struct {
		name          string
		first, second uploadTo
		firstItem     string
		secondItem    string
	}{
		{"another folder", create("a", "big.bin"), create("b", "big.bin"), "item of a/big.bin", "item of b/big.bin"},
		{"another name", create("a", "big.bin"), create("a", "copy.bin"), "item of a/big.bin", "item of a/copy.bin"},
		{"an item after a create", create("a", "big.bin"), overwrite("item-b"), "item of a/big.bin", "item-b"},
		{"another item", overwrite("item-a"), overwrite("item-b"), "item-a", "item-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			store := NewSessionStore(dir, slog.Default())
			localPath, _, _ := sessionTestFile(t, dir)
			ul := newTargetsUploader(t)
			ul.onSend = func(string) error { return graph.ErrServerError }
			tm := newTestTM(&tmMockDownloader{}, ul, store)

			_, err := tc.first(tm, localPath)
			require.ErrorIs(t, err, graph.ErrServerError)
			ul.onSend = nil

			result, err := tc.second(tm, localPath)
			require.NoError(t, err)
			assert.Equal(t, tc.secondItem, result.Item.ID, "the second upload must not land in the first one's item")
			assert.Empty(t, ul.resumed)
			assert.Empty(t, ul.canceledSessions, "the first upload's session is not the second's to end")

			result, err = tc.first(tm, localPath)
			require.NoError(t, err)
			assert.Equal(t, tc.firstItem, result.Item.ID)
			assert.Equal(t, []string{tc.firstItem}, ul.resumed, "the first upload goes on where it stopped")
			assert.False(t, hasUploadRecord(t, store, localPath))
		})
	}
}

// Validates: R-5.2.4
//
// Two uploads run at the same time, the second while the first is between two
// fragments. Each keeps its own session, whether one file goes to two items or
// two files are given by one relative path from two folders.
func TestUpload_TwoAtOnceKeepTheirOwnSessions(t *testing.T) {
	both := func(t *testing.T, store *SessionStore, localPath string, beforeSecond func()) {
		t.Helper()

		ul := newTargetsUploader(t)
		tm := newTestTM(&tmMockDownloader{}, ul, store)
		var errSecond error
		ul.onSend = func(itemID string) error {
			if itemID == "item-a" {
				beforeSecond()
				_, errSecond = tm.UploadFileToItem(t.Context(), driveid.New("d1"), "item-b", localPath, UploadOpts{})
			}
			return nil
		}

		_, errFirst := tm.UploadFileToItem(t.Context(), driveid.New("d1"), "item-a", localPath, UploadOpts{})
		require.NoError(t, errSecond)
		require.NoError(t, errFirst)
		assert.Empty(t, ul.canceledSessions)
	}

	t.Run("one file to two items", func(t *testing.T) {
		dir := t.TempDir()
		localPath, _, _ := sessionTestFile(t, dir)
		both(t, NewSessionStore(dir, slog.Default()), localPath, func() {})
	})
	t.Run("two files of one relative path", func(t *testing.T) {
		dir := t.TempDir()
		for i, sub := range []string{"one", "two"} {
			require.NoError(t, os.Mkdir(filepath.Join(dir, sub), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, sub, "build.zip"),
				bytes.Repeat([]byte{byte('a' + i)}, persistedSessionMinSize+1), 0o600))
		}
		t.Chdir(filepath.Join(dir, "one"))
		both(t, NewSessionStore(filepath.Join(dir, "data"), slog.Default()), "build.zip",
			func() { t.Chdir(filepath.Join(dir, "two")) })
	})
}

// Validates: R-5.2.4, R-5.6.13
//
// A file that changed since its create was interrupted is sent from the start,
// into the empty item the create made: a create by name would meet that item
// as a taken name.
func TestUploadFile_ChangedContentGoesOnInTheInterruptedCreatesEmptyItem(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	localPath, data, _ := sessionTestFile(t, dir)
	ul := newTargetsUploader(t)
	ul.onSend = func(string) error { return graph.ErrServerError }
	tm := newTestTM(&tmMockDownloader{}, ul, store)
	_, err := tm.UploadFile(t.Context(), driveid.New("d1"), "a", "big.bin", localPath, UploadOpts{})
	require.ErrorIs(t, err, graph.ErrServerError)
	ul.onSend = nil

	const created = "item of a/big.bin"
	assert.Zero(t, ul.items[created], "the item is still empty")
	ul.getItemFn = func(_ context.Context, _ driveid.ID, itemID string) (*graph.Item, error) {
		ul.canceledBeforeRead = slices.Clone(ul.canceledSessions)
		ul.canceledSessions = nil // the next session of the item is another one

		return &graph.Item{ID: itemID, Size: ul.items[itemID], ETag: "moved"}, nil
	}
	changed := append(bytes.Clone(data), 'x')
	require.NoError(t, os.WriteFile(localPath, changed, 0o600))
	result, err := tm.UploadFile(t.Context(), driveid.New("d1"), "a", "big.bin", localPath, UploadOpts{})
	require.NoError(t, err)
	assert.Equal(t, created, result.Item.ID)
	assert.Equal(t, int64(len(changed)), ul.items[created])
	assert.Equal(t, []graph.UploadURL{targetsUploadURL + created}, ul.canceledBeforeRead,
		"the old session is canceled before the item's eTag is read, which that moves")
	assert.Empty(t, ul.resumed)
	assert.False(t, hasUploadRecord(t, store, localPath))
}

// Validates: R-5.2.4
//
// The same upload asked for again resumes, although an attempt to create the
// file, as put sends first, met the taken name in between.
func TestUploadFile_ARefusedCreateLeavesAnOverwritesRecord(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	localPath, _, hash := sessionTestFile(t, dir)
	saveUploadRecord(t, store, localPath, &SessionRecord{
		SessionURL: "https://upload.example.com/overwrite", FileHash: hash, ItemID: "item-1",
	})
	resumed := 0
	ul := &tmItemSessionUploader{tmMockUploader: tmMockUploader{
		createUploadSessionFn: func(context.Context, driveid.ID, string, string, int64, time.Time) (*graph.UploadSession, error) {
			return nil, graph.ErrConflict
		},
		resumeUploadFn: func(_ context.Context, _ *graph.UploadSession, content io.ReaderAt, size int64, _ graph.ProgressFunc) (*graph.Item, error) {
			resumed++
			return tmUploadedItem(t, "item-1", content, size), nil
		},
	}}
	tm := newTestTM(&tmMockDownloader{}, ul, store)

	_, err := tm.UploadFile(t.Context(), driveid.New("d1"), "folder", "big.bin", localPath, UploadOpts{})
	require.ErrorIs(t, err, graph.ErrConflict)
	_, err = tm.UploadFileToItem(t.Context(), driveid.New("d1"), "item-1", localPath, UploadOpts{})
	require.NoError(t, err)
	assert.Equal(t, 1, resumed)
	assert.Empty(t, ul.canceledSessions)
}

// Validates: R-5.2, R-5.2.4
//
// Graph ended the session of a record this old long ago. A create asked for
// again makes a session of its own and leaves no such record behind, its own
// or that of an upload nobody asks for any more.
func TestUploadFile_ACreatesExpiredRecordIsRemovedNotResumed(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	localPath, _, hash := sessionTestFile(t, dir)
	old := time.Now().Add(-StaleSessionAge - time.Hour)
	for _, folder := range []string{"a", "b"} {
		itemID := "item of " + folder
		saveUploadRecord(t, store, localPath, &SessionRecord{
			SessionURL: "https://upload.example.com/" + folder, FileHash: hash,
			ParentID: folder, Name: "big.bin", ItemID: itemID, CreatedETag: "etag",
		})
		require.NoError(t, os.Chtimes(store.filePath(driveid.New("d1").String(), recordKey(localPath, itemID)), old, old))
	}
	ul := newFreshSessionUploader(t)
	tm := newTestTM(&tmMockDownloader{}, ul.uploader, store)

	_, err := tm.UploadFile(t.Context(), driveid.New("d1"), "a", "big.bin", localPath, UploadOpts{})
	require.NoError(t, err)
	assert.False(t, ul.resumeCalled)
	assert.True(t, ul.createCalled)
	assert.False(t, hasUploadRecord(t, store, localPath))
	left, err := os.ReadDir(filepath.Join(dir, sessionSubdir))
	require.NoError(t, err)
	assert.Empty(t, left)
}
