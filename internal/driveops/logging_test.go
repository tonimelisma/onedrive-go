package driveops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// loggedSessionURL is the pre-authenticated upload URL of the logging tests:
// no record may hold it.
const loggedSessionURL = "https://upload.example.com/s3cr3tcredential"

// anyValue in a wantRecord asks only that the attribute is there.
const anyValue = "*"

// wantRecord is a record a test expects: its message, and the attributes it
// must carry (others are allowed).
type wantRecord struct {
	message string
	attrs   map[string]string
}

// requireRecords asserts that the records hold each wanted one, in order, and
// that none holds the upload URL.
func requireRecords(t *testing.T, capture *synctest.LogCapture, wanted ...wantRecord) {
	t.Helper()

	var lines strings.Builder
	next := 0
	for _, record := range capture.Records() {
		fmt.Fprintf(&lines, "%s %s %v\n", record.Level, record.Message, record.Attrs)
		if next < len(wanted) && recordMatches(&record, wanted[next]) {
			next++
		}
	}
	if next < len(wanted) {
		require.Failf(t, "a record is missing", "wanted %+v after %d others, in:\n%s", wanted[next], next, lines.String())
	}
	assert.NotContains(t, lines.String(), "s3cr3tcredential", "a record holds an upload URL")
}

func recordMatches(record *synctest.CapturedRecord, want wantRecord) bool {
	if record.Message != want.message {
		return false
	}
	for key, value := range want.attrs {
		got, ok := record.Attrs[key]
		if !ok || (value != anyValue && got != value) {
			return false
		}
	}

	return true
}

// Validates: R-6.6.42
func TestDownloadToFile_LeavesItsStartDecisionAndOutcome(t *testing.T) {
	t.Parallel()

	content := []byte("hello")
	for _, tc := range []struct {
		name     string
		download *tmSimpleDownloader
		fail     bool
		want     []wantRecord
	}{
		{
			name:     "a download that verifies",
			download: tmDownloadWriting(content),
			want: []wantRecord{
				{"downloading to a file", map[string]string{"item_id": "item1", "target": anyValue, "resumable": "true"}},
				{"downloading the whole file", map[string]string{"reason": anyValue}},
				{"flushed the download to disk", nil},
				{"moved the download into place", map[string]string{"target": anyValue}},
				{"download published", map[string]string{"hash_verified": "true", "duration": anyValue}},
			},
		},
		{
			name: "a download that fails",
			download: &tmSimpleDownloader{downloadFn: func(context.Context, driveid.ID, string, io.Writer) (int64, error) {
				return 0, errors.New("refused")
			}},
			fail: true,
			want: []wantRecord{
				{"downloading to a file", map[string]string{"item_id": "item1"}},
				{"removed a partial download", map[string]string{"path": anyValue}},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			capture, logger := synctest.NewLogCapture()
			tm := NewTransferManager(tc.download, &tmMockUploader{}, nil, logger)
			_, err := tm.DownloadToFile(t.Context(), driveid.New("d1"), "item1", filepath.Join(t.TempDir(), "a.txt"),
				DownloadOpts{RemoteHash: tmHashBytes(content), RemoteSize: int64(len(content)), RemoteETag: "v1"})
			assert.Equal(t, tc.fail, err != nil, "err: %v", err)
			requireRecords(t, capture, tc.want...)
		})
	}
}

// Validates: R-6.6.42
func TestUploadFileToItem_LeavesItsSessionDecisionAndOutcome(t *testing.T) {
	t.Parallel()

	finish := func(_ context.Context, _ *graph.UploadSession, content io.ReaderAt, size int64, _ graph.ProgressFunc) (*graph.Item, error) {
		data := make([]byte, size)
		if _, err := content.ReadAt(data, 0); err != nil && !errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("read the upload source: %w", err)
		}

		return &graph.Item{ID: "item-1", Size: size, QuickXorHash: tmHashBytes(data)}, nil
	}
	expired := func(context.Context, *graph.UploadSession, io.ReaderAt, int64, graph.ProgressFunc) (*graph.Item, error) {
		return nil, graph.ErrUploadSessionExpired
	}

	fresh := []wantRecord{
		{"saved the upload session record", map[string]string{"path": anyValue}},
		{"deleted the upload session record", nil},
	}
	for _, tc := range []struct {
		name      string
		savedHash string // of the record an earlier attempt left, "" for none, "same" for this content
		resume    func(context.Context, *graph.UploadSession, io.ReaderAt, int64, graph.ProgressFunc) (*graph.Item, error)
		want      []wantRecord
	}{
		{
			name: "no saved session",
			want: append([]wantRecord{{"no saved upload session to resume", map[string]string{"path": anyValue}}}, fresh...),
		},
		{
			name:      "a saved session that finishes",
			savedHash: "same",
			resume:    finish,
			want:      []wantRecord{{"attempting upload session resume", map[string]string{"path": anyValue}}},
		},
		{
			name:      "a saved session that is gone",
			savedHash: "same",
			resume:    expired,
			want: append([]wantRecord{
				{"attempting upload session resume", nil},
				{"the saved upload session did not finish the upload", map[string]string{"error": anyValue}},
				{"the stored item is not provably this upload's", map[string]string{"item_id": "item-1", "remote_size": "1"}},
			}, fresh...),
		},
		{
			name:      "a saved session for other content",
			savedHash: "other",
			want: append([]wantRecord{
				{"the saved upload session is for other content, dropping it", map[string]string{"session_hash": "other"}},
				{"canceled a dropped upload session", map[string]string{"key": anyValue}},
			}, fresh...),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			capture, logger := synctest.NewLogCapture()
			store := NewSessionStore(dir, logger)
			localPath, data, hash := sessionTestFile(t, dir)
			if tc.savedHash != "" {
				saved := tc.savedHash
				if saved == "same" {
					saved = hash
				}
				require.NoError(t, store.Save(driveid.New("d1").String(), existingItemSessionKey(localPath, "item-1"),
					&SessionRecord{SessionURL: loggedSessionURL, FileHash: saved, FileSize: int64(len(data))}))
			}

			ul := &tmItemSessionUploader{tmMockUploader: tmMockUploader{
				resumeUploadFn: tc.resume, uploadFromSessionFn: finish,
				getItemFn: func(context.Context, driveid.ID, string) (*graph.Item, error) {
					return &graph.Item{ID: "item-1", Size: 1, QuickXorHash: "before", ETag: "live"}, nil
				},
			}}
			tm := NewTransferManager(&tmSimpleDownloader{}, ul, store, logger)
			_, err := tm.UploadFileToItem(t.Context(), driveid.New("d1"), "item-1", localPath, UploadOpts{IfMatch: "live"})
			require.NoError(t, err)

			want := append([]wantRecord{
				{"uploading over an existing file", map[string]string{"item_id": "item-1", "if_match_etag": "live"}},
				{"hashed the upload source", map[string]string{"local_hash": hash, "duration": anyValue}},
			}, tc.want...)
			want = append(want, wantRecord{"upload complete", map[string]string{
				"item_id": "item-1", "local_hash": hash, "remote_hash": hash, "duration": anyValue,
			}})
			requireRecords(t, capture, want...)
		})
	}
}

// Validates: R-6.6.42
func TestSessionStore_PassesOverTheStoreRecordWhatTheyChangedAndSkipped(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	capture, logger := synctest.NewLogCapture()
	store := NewSessionStore(dir, logger)
	require.NoError(t, store.Save("d1", "/sync/a.bin", &SessionRecord{SessionURL: loggedSessionURL, MountID: "old"}))
	unreadable := `{"session_url":"` + loggedSessionURL + `"`
	require.NoError(t, os.WriteFile(filepath.Join(dir, sessionSubdir, "bad.json"), []byte(unreadable), 0o600))

	_, err := store.RenameMountID("old", "new")
	require.NoError(t, err)
	_, err = store.DeleteForScope("new", "")
	require.NoError(t, err)

	requireRecords(t, capture, wantRecord{"deleted an upload session record of a removed mount", map[string]string{
		"key": "/sync/a.bin", "mount_id": "new",
	}})
	requireRecords(t, capture, wantRecord{"moved an upload session record to its mount's new ID", map[string]string{
		"key": "/sync/a.bin", "from": "old", "to": "new",
	}})
	requireRecords(t, capture, wantRecord{"skipped an unreadable upload session file", map[string]string{
		"file": "bad.json", "reason": anyValue,
	}})
}

// Validates: R-6.6.42
func TestCleanStalePartials_LeavesItsRemovalsAndOutcome(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	partial := DownloadPartialPath(filepath.Join(dir, "a.txt"), DownloadOpts{})
	require.NoError(t, os.WriteFile(partial, []byte("x"), 0o600))
	resumable := DownloadPartialPath(filepath.Join(dir, "b.txt"), DownloadOpts{RemoteETag: "v1"})
	require.NoError(t, os.WriteFile(resumable, []byte("xy"), 0o600))

	capture, logger := synctest.NewLogCapture()
	_, err := CleanStalePartials(mustOpenSyncTree(t, dir), logger,
		TransferArtifactCleanupOptions{Resumes: ResumesDownloadsOf([]string{"b.txt"})})
	require.NoError(t, err)

	requireRecords(t, capture,
		wantRecord{"deleted stale partial file", map[string]string{"path": filepath.Base(partial)}},
		wantRecord{"keeping a partial download the next attempt resumes", map[string]string{"path": filepath.Base(resumable)}},
		wantRecord{"looked for leftover download files", map[string]string{
			"deleted": "1", "kept": "1", "failed": "0", "duration": anyValue,
		}},
	)
}

// Validates: R-6.6.42
func TestMountSession_PathConvergenceLeavesItsWaitsAndOutcome(t *testing.T) {
	t.Parallel()

	reads := 0
	s := newTestDriveRootMountSession(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reads++
		if reads < 3 {
			w.WriteHeader(http.StatusNotFound)
			writeTestResponsef(t, w, `{"error":{"code":"itemNotFound"}}`)
			return
		}
		writeTestResponsef(t, w, `{"id":"doc-id","name":"file.txt","parentReference":{"id":"docs-id","path":"/drive/root:/Documents"}}`)
	}))
	capture, logger := synctest.NewLogCapture()
	s.logger = logger
	s.visibilityWaitSchedule = []time.Duration{0, 0}

	_, err := s.WaitPathVisible(t.Context(), "Documents/file.txt")
	require.NoError(t, err)

	requireRecords(t, capture,
		wantRecord{"the read by path found nothing, looking in the parent's listing", map[string]string{"path": "Documents/file.txt"}},
		wantRecord{"the changed path is not visible yet, waiting", map[string]string{"attempt": "1", "error": anyValue}},
		wantRecord{"the changed path became visible", map[string]string{"item_id": "doc-id", "duration": anyValue}},
	)
}
