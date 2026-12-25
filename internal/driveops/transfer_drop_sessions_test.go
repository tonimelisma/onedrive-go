package driveops

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
)

// failingCancelUploader is an uploader whose every session cancel fails, as
// one does when the service cannot be reached.
type failingCancelUploader struct {
	tmMockUploader
}

func (m *failingCancelUploader) CancelUploadSession(_ context.Context, session *graph.UploadSession) error {
	m.canceledSessions = append(m.canceledSessions, session.UploadURL)
	return errors.New("cancel the upload session: connection refused")
}

// seedDropSessionRecords saves the records of a create and an overwrite of
// givenUp and one of another upload, and returns the session URLs of the
// given-up uploads.
func seedDropSessionRecords(t *testing.T, store *SessionStore, givenUp, other string) []graph.UploadURL {
	t.Helper()

	createURL := graph.UploadURL("https://upload.example.com/create")
	overwriteURL := graph.UploadURL("https://upload.example.com/overwrite")
	saveUploadRecord(t, store, givenUp, &SessionRecord{
		SessionURL: string(createURL), ParentID: "parent", Name: "big.bin", ItemID: "item-1",
	})
	saveUploadRecord(t, store, givenUp, &SessionRecord{SessionURL: string(overwriteURL), ItemID: "item-2"})
	saveUploadRecord(t, store, other, &SessionRecord{SessionURL: "https://upload.example.com/other"})

	return []graph.UploadURL{createURL, overwriteURL}
}

// A file sync gave up loses the record of every upload of it, and each
// server session is canceled once; another file's record stays, so its retry still resumes.
//
// Validates: R-5.6.13
func TestTransferManager_DropUploadSessions_DropsEveryRecordOfTheFileAndCancelsEachOnce(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	givenUp := filepath.Join(dir, "sync", "big.bin")
	other := filepath.Join(dir, "sync", "other.bin")
	urls := seedDropSessionRecords(t, store, givenUp, other)
	ul := &tmMockUploader{}
	tm := newTestTM(&tmMockDownloader{}, ul, store)

	dropped, err := tm.DropUploadSessions(t.Context(), []string{givenUp})
	require.NoError(t, err)

	assert.Equal(t, 2, dropped)
	assert.ElementsMatch(t, urls, ul.canceledSessions, "each session is canceled once")
	assert.False(t, hasUploadRecord(t, store, givenUp), "the records are gone")
	assert.True(t, hasUploadRecord(t, store, other), "an upload still wanted keeps its record")
}

// A cancel that fails still drops the record: the session expires on its own,
// and a record kept for it would only resume an upload sync gave up.
//
// Validates: R-5.6.13
func TestTransferManager_DropUploadSessions_AFailedCancelStillDropsTheRecord(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	givenUp := filepath.Join(dir, "sync", "big.bin")
	urls := seedDropSessionRecords(t, store, givenUp, filepath.Join(dir, "sync", "other.bin"))
	ul := &failingCancelUploader{}
	tm := newTestTM(&tmMockDownloader{}, ul, store)

	dropped, err := tm.DropUploadSessions(t.Context(), []string{givenUp})
	require.NoError(t, err)

	assert.Equal(t, 2, dropped)
	assert.ElementsMatch(t, urls, ul.canceledSessions)
	records, err := store.RecordsForLocalPaths(map[string]struct{}{givenUp: {}})
	require.NoError(t, err)
	assert.Empty(t, records)
}

// Nothing to drop is no work: no session store, or no path.
//
// Validates: R-5.6.13
func TestTransferManager_DropUploadSessions_NothingToDrop(t *testing.T) {
	t.Parallel()

	ul := &tmMockUploader{}
	dropped, err := newTestTM(&tmMockDownloader{}, ul, nil).DropUploadSessions(t.Context(), []string{"/sync/a.bin"})
	require.NoError(t, err)
	assert.Zero(t, dropped)

	dropped, err = newTestTM(&tmMockDownloader{}, ul, NewSessionStore(t.TempDir(), slog.Default())).DropUploadSessions(t.Context(), nil)
	require.NoError(t, err)
	assert.Zero(t, dropped)
	assert.Empty(t, ul.canceledSessions)
}
