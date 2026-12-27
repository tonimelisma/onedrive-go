package driveops

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

const verdictSessionURL = graph.UploadURL("https://upload.example.com/judged")

// verdictItem is what OneDrive holds under the upload's item when it is
// looked up after the session failed.
type verdictItem int

const (
	itemOfAnother verdictItem = iota
	itemOfThisUpload
	itemUnreadable
)

// sessionVerdictCase is one failure of an upload through a session and what
// becomes of the session, whether the session was just opened or resumed.
type sessionVerdictCase struct {
	name    string
	err     error
	expired bool
	item    verdictItem

	wantErr      error // nil: the upload succeeds without sending anything again
	wantKept     bool  // the record stays, so that the next attempt resumes
	wantCanceled bool  // the session is canceled on the server
	startsOver   bool  // a resumed upload goes on in a fresh session at once
}

func statusError(code int, sentinel error) error {
	return &graph.GraphError{StatusCode: code, Err: sentinel}
}

func finalFragment(err error) error {
	return fmt.Errorf("graph: uploading final chunk: %w", &graph.FinalFragmentError{Err: err})
}

func sessionVerdictCases() []sessionVerdictCase {
	unavailable := statusError(http.StatusServiceUnavailable, graph.ErrServerError)
	conflict := statusError(http.StatusConflict, graph.ErrConflict)
	changed := statusError(http.StatusPreconditionFailed, graph.ErrPreconditionFailed)
	badRequest := statusError(http.StatusBadRequest, graph.ErrBadRequest)
	throttled := statusError(http.StatusTooManyRequests, graph.ErrThrottled)
	notFound := statusError(http.StatusNotFound, graph.ErrNotFound)
	gone := fmt.Errorf("%w: %w", graph.ErrUploadSessionExpired, notFound)

	return []sessionVerdictCase{
		// Nothing was said about the session: it holds what arrived.
		{name: "a dropped connection", err: io.ErrUnexpectedEOF, wantErr: io.ErrUnexpectedEOF, wantKept: true},
		{name: "a stall", err: graph.ErrTransferStalled, wantErr: graph.ErrTransferStalled, wantKept: true},
		{name: "throttling", err: throttled, wantErr: graph.ErrThrottled, wantKept: true},
		{name: "a server error", err: unavailable, wantErr: graph.ErrServerError, wantKept: true},
		// The session refuses, and would refuse again.
		{name: "a refused fragment", err: badRequest, wantErr: graph.ErrBadRequest, wantCanceled: true},
		{name: "a conflict", err: conflict, wantErr: graph.ErrConflict, wantCanceled: true},
		{name: "a session that names nowhere to go on", err: graph.ErrUploadSessionUnusable, wantErr: graph.ErrUploadSessionUnusable, wantCanceled: true},
		// Another writer changed the item (L-02).
		{name: "a fragment's 404", err: notFound, wantErr: ErrUploadSessionInvalidated},
		{name: "the last fragment's 404", err: finalFragment(notFound), wantErr: ErrUploadSessionInvalidated},
		{name: "a session gone before its expiry", err: gone, wantErr: ErrUploadSessionInvalidated},
		{name: "a session gone after its expiry", err: gone, expired: true, wantErr: graph.ErrUploadSessionExpired, wantCanceled: true, startsOver: true},
		// The last fragment left: the server may still be committing it.
		{name: "the last fragment's answer lost", err: finalFragment(context.DeadlineExceeded), wantErr: context.DeadlineExceeded, wantKept: true},
		{name: "the last fragment's server error", err: finalFragment(unavailable), wantErr: graph.ErrServerError, wantKept: true},
		{
			name: "the last fragment sent, and every byte there", err: finalFragment(graph.ErrUploadSessionComplete),
			wantErr: graph.ErrUploadSessionComplete, wantKept: true,
		},
		{name: "the last fragment refused", err: finalFragment(changed), wantErr: graph.ErrPreconditionFailed, wantCanceled: true},
		{
			name: "a finished session that stored something else", err: graph.ErrUploadSessionComplete,
			wantErr: graph.ErrUploadSessionComplete, wantCanceled: true, startsOver: true,
		},
		// It landed all the same.
		{name: "the last fragment's answer lost, landed", err: finalFragment(context.DeadlineExceeded), item: itemOfThisUpload},
		{name: "the last fragment refused, landed", err: finalFragment(conflict), item: itemOfThisUpload},
		{name: "the last fragment's 404, landed", err: finalFragment(notFound), item: itemOfThisUpload},
		{name: "a session gone, landed", err: gone, item: itemOfThisUpload},
		{name: "a finished session, landed", err: graph.ErrUploadSessionComplete, item: itemOfThisUpload},
		{name: "completed without the item, landed", err: graph.ErrUploadCompletedWithoutItem, item: itemOfThisUpload},
		{name: "completed without the item, stored something else", err: graph.ErrUploadCompletedWithoutItem, wantErr: ErrUploadVerificationFailed},
		// Nobody can say: nothing is concluded.
		{name: "the last fragment's answer lost, not readable", err: finalFragment(conflict), item: itemUnreadable, wantErr: errVerdictLookup, wantKept: true},
		{name: "a session gone, not readable", err: gone, item: itemUnreadable, wantErr: errVerdictLookup, wantKept: true},
		{name: "a finished session, not readable", err: graph.ErrUploadSessionComplete, item: itemUnreadable, wantErr: errVerdictLookup, wantKept: true},
	}
}

var errVerdictLookup = errors.New("the lookup failed")

// Validates: R-5.2.4, R-5.6.12, R-5.6.13
//
// What became of a session does not depend on whether this attempt opened or
// resumed it. The one difference is what follows from "start over": a resumed
// upload goes on in a fresh session at once, one that has just sent every byte
// leaves that to the next attempt.
func TestSessionUpload_WhatBecomesOfASessionIsJudgedAlikeFreshAndResumed(t *testing.T) {
	t.Parallel()

	for _, tc := range sessionVerdictCases() {
		for _, resumed := range []bool{false, true} {
			name := "fresh"
			if resumed {
				name = "resumed"
			}
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				t.Parallel()
				testSessionVerdict(t, tc, resumed)
			})
		}
	}
}

func testSessionVerdict(t *testing.T, tc sessionVerdictCase, resumed bool) {
	t.Helper()

	dir := t.TempDir()
	store := NewSessionStore(dir, slog.Default())
	localPath, data, hash := sessionTestFile(t, dir)
	expires := time.Now().Add(time.Hour)
	if tc.expired {
		expires = time.Now().Add(-time.Hour)
	}
	if resumed {
		saveUploadRecord(t, store, localPath, &SessionRecord{
			ItemID: "item-1", SessionURL: string(verdictSessionURL), FileHash: hash, ExpiresAt: expires,
		})
	}

	ul := &verdictUploader{sessionExpires: expires, failure: tc.err}
	ul.getItemFn = func(context.Context, driveid.ID, string) (*graph.Item, error) {
		switch tc.item {
		case itemUnreadable:
			return nil, errVerdictLookup
		case itemOfThisUpload:
			return &graph.Item{ID: "item-1", ETag: "ours", Size: int64(len(data)), QuickXorHash: hash}, nil
		case itemOfAnother:
		}

		return &graph.Item{ID: "item-1", ETag: "theirs", Size: int64(len(data)), QuickXorHash: tmHashBytes([]byte("theirs"))}, nil
	}

	result, err := newTestTM(&tmMockDownloader{}, ul, store).UploadFileToItem(
		t.Context(), driveid.New("d1"), "item-1", localPath, UploadOpts{PlannedRemoteETag: "planned"})

	wantSends := 1
	switch {
	case resumed && tc.startsOver:
		wantSends = 2
		require.NoError(t, err, "a fresh session sends the file")
		assert.Equal(t, "sent again", result.Item.ETag)
	case tc.wantErr != nil:
		require.ErrorIs(t, err, tc.wantErr)
	default:
		require.NoError(t, err)
		assert.Equal(t, "ours", result.Item.ETag)
	}
	assert.Equal(t, wantSends, ul.sends)
	assert.Equal(t, tc.wantKept, hasUploadRecord(t, store, localPath), "the record is there for the next attempt")
	assert.Equal(t, tc.wantCanceled, len(ul.canceledSessions) == 1, "canceled on the server: %v", ul.canceledSessions)
}

// verdictUploader fails the first sending through a session, whether opened or
// resumed, with failure; a second one stores the file.
type verdictUploader struct {
	tmMockUploader
	sessionExpires time.Time
	failure        error
	sends          int
}

func (u *verdictUploader) CreateUploadSessionForItem(
	context.Context, driveid.ID, string, string, int64, time.Time,
) (*graph.UploadSession, error) {
	return &graph.UploadSession{UploadURL: verdictSessionURL, ExpirationTime: u.sessionExpires}, nil
}

func (u *verdictUploader) UploadFromSession(
	_ context.Context, _ *graph.UploadSession, content io.ReaderAt, size int64, _ graph.ProgressFunc,
) (*graph.Item, error) {
	return u.send(content, size)
}

func (u *verdictUploader) ResumeUpload(
	_ context.Context, _ *graph.UploadSession, content io.ReaderAt, size int64, _ graph.ProgressFunc,
) (*graph.Item, error) {
	return u.send(content, size)
}

func (u *verdictUploader) send(content io.ReaderAt, size int64) (*graph.Item, error) {
	u.sends++
	if u.sends == 1 {
		return nil, u.failure
	}
	data, err := io.ReadAll(io.NewSectionReader(content, 0, size))
	if err != nil {
		return nil, fmt.Errorf("reading what is sent: %w", err)
	}

	return &graph.Item{ID: "item-1", ETag: "sent again", Size: size, QuickXorHash: tmHashBytes(data)}, nil
}
