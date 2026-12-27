package sync

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncexec"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-5.8.1, R-5.8.2
func TestRunOnce_AcceptedServerTransformIsNotDownloadedAgain(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		fileName string
		reported string // the content OneDrive's size and hash describe
		served   string // the bytes it actually serves
	}{
		// iOS HEIC: metadata describes the original, OneDrive serves a
		// smaller post-processed file that is still a HEIF container
		// (an ISO BMFF `ftyp` box); anything else is an integrity failure.
		{name: "HEIC served smaller", fileName: "IMG_0001.HEIC", reported: "original heic bytes, much larger than the served file", served: "\x00\x00\x00\x18ftypheicprocessed"},
		// Deterministic same-size transform (AIP-protected Office files).
		{name: "same bytes at the reported size", fileName: "plan.docx", reported: "unprotected", served: "protected!!"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-1", "root", tt.fileName, tt.reported)
			remote.contents["item-1"] = tt.served

			eng, syncRoot := newTestEngine(t, remote.client(t))
			first := runScenarioPass(t, eng)
			require.Equal(t, 1, first.Downloads)

			got, err := localpath.ReadFile(filepath.Join(syncRoot, tt.fileName))
			require.NoError(t, err)
			assert.Equal(t, tt.served, string(got))

			// The synced state records OneDrive's hash as the remote one: with
			// the local hash there, every pass would see a remote change and
			// download the file again.
			second := runScenarioPass(t, eng)
			assert.Zero(t, second.Downloads+second.Uploads, "an accepted transform is converged")
		})
	}
}

// The engine tells its transfers which account it syncs with: a file served with
// other bytes than OneDrive reports is routine for a business account and a
// warning for a personal one.
//
// Validates: R-5.8.2
func TestRunOnce_AcceptedServerTransformWarnsOnlyForAPersonalAccount(t *testing.T) {
	t.Parallel()

	for driveType, level := range map[string]string{
		driveid.DriveTypeBusiness: "level=INFO",
		driveid.DriveTypePersonal: "level=WARN",
	} {
		t.Run(driveType, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFile(t, "item-1", "root", "plan.docx", "unprotected")
			remote.contents["item-1"] = "protected!!"

			var log syncfixture.SyncLockedBuffer
			eng, _ := newTestEngineInDirWith(t, t.Context(), remote.client(t), t.TempDir(), func(inputs *engineInputs) {
				inputs.Logger = slog.New(slog.NewTextHandler(&log, nil))
				inputs.AccountCanonicalID = driveid.MustCanonicalID(driveType + ":" + engineTestAccountID)
			})
			require.Equal(t, 1, runScenarioPass(t, eng).Downloads)

			assert.Contains(t, log.String(), level+` msg="OneDrive serves this file with a different checksum`)
		})
	}
}

// Validates: R-2.2.1, R-2.2.3, R-5.8.2
//
// After an accepted server transform the synced state holds the served bytes'
// hash on the local side and OneDrive's reported hash on the remote side.
// When the local file then comes to hold exactly the content OneDrive reports,
// local changed against the synced state and OneDrive did not, but the two sides
// are proven equal: nothing transfers, since an upload would only make a
// new version of bytes OneDrive already holds. The synced state learns the
// new local hash, size, mtime and identity beside the remote facts it had,
// and planning the same state again is a no-op.
func TestRunOnce_LocalEditEqualToUnchangedRemoteUploadsNothing(t *testing.T) {
	t.Parallel()

	const (
		fileName = "plan.docx"
		reported = "unprotected" // the content OneDrive's size and hash describe
		served   = "protected!!" // the same-size bytes it serves
	)
	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-1", "root", fileName, reported)
	remote.contents["item-1"] = served

	eng, syncRoot := newTestEngine(t, remote.client(t))
	first := runScenarioPass(t, eng)
	require.Equal(t, 1, first.Downloads)
	ctx := t.Context()
	accepted, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err)
	acceptedEntry, ok := accepted.GetByPath(fileName)
	require.True(t, ok)
	before := acceptedEntry
	require.Equal(t, syncfixture.HashContentQuickXor(t, served), before.LocalHash, "the setup: the transform is accepted")
	require.Equal(t, syncfixture.HashContentQuickXor(t, reported), before.RemoteHash)
	remoteFacts := func() (facts string) {
		require.NoError(t, syncstoretest.RawDB(t, eng.store).QueryRowContext(ctx,
			`SELECT r_id || ' ' || r_hash || ' ' || r_size || ' ' || r_mtime || ' ' || r_etag FROM items WHERE r_id = 'item-1'`).Scan(&facts))
		return facts
	}
	remoteBefore := remoteFacts()

	syncfixture.WriteLocalFile(t, syncRoot, fileName, reported)
	second := runScenarioPass(t, eng)
	assert.Zero(t, second.Uploads+second.Downloads, "equal content transfers nothing")
	assert.Zero(t, remote.uploads)

	var observed struct {
		hash                      string
		size, mtime, ctime, birth int64
		device, inode             uint64
	}
	require.NoError(t, syncstoretest.RawDB(t, eng.store).QueryRowContext(ctx,
		`SELECT hash, size, mtime, ctime, local_birth_time, local_device, local_inode
		FROM local_state WHERE path = ?`, fileName).Scan(
		&observed.hash, &observed.size, &observed.mtime, &observed.ctime, &observed.birth, &observed.device, &observed.inode))
	require.Equal(t, syncfixture.HashContentQuickXor(t, reported), observed.hash)

	updated, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err)
	after, ok := updated.GetByPath(fileName)
	require.True(t, ok)
	assert.Equal(t, observed.hash, after.LocalHash, "the synced state learns the local hash")
	assert.Equal(t, observed.size, after.LocalSize)
	assert.Equal(t, observed.mtime, after.LocalMtime)
	assert.Equal(t, observed.ctime, after.LocalCtime)
	assert.Equal(t, observed.birth, after.LocalBirthTime)
	assert.Equal(t, observed.device, after.LocalDevice)
	assert.Equal(t, observed.inode, after.LocalInode)
	assert.True(t, after.LocalHasIdentity)
	assert.Equal(t, remoteBefore, remoteFacts(), "the remote side is unchanged")

	requireScenarioQuietPlan(t, eng)
	runScenarioPass(t, eng)
	settled, err := syncfixture.SyncedOf(ctx, eng.store)
	require.NoError(t, err)
	unchanged, ok := settled.GetByPath(fileName)
	require.True(t, ok)
	assert.Equal(t, after, unchanged, "the same state changes nothing, not even what is recorded")
	assert.Zero(t, remote.uploads)
}

// Validates: R-5.6.12
func TestUploadTransferError_InvalidatedSessionIsAStalePlan(t *testing.T) {
	t.Parallel()

	err := syncexec.UploadTransferError(fmt.Errorf("uploading a.bin: %w", driveops.ErrUploadSessionInvalidated))

	// Another writer changed the item mid-upload: re-observe and replan,
	// never upload over the change.
	require.ErrorIs(t, err, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, resultSuperseded, classifyResult(syncexec.CompletionForTest(&syncexec.Completion{Err: err})).Class)
}

// Validates: R-6.7.34
func TestExecutor_Download_RecordsObservedLocalMtime(t *testing.T) {
	t.Parallel()

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("data"))
			return int64(n), err
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := syncexec.NewExecution(cfg)

	// No remote mtime to apply: the file keeps the time it was written.
	o := e.ExecuteDownload(t.Context(), (&syncexec.StepForTest{
		Does:    syncexec.DownloadForTest,
		Path:    "observed.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &syncexec.ThereForTest{},
	}).Work())
	require.NoError(t, o.Err)

	// The outcome records the time the filesystem holds, not the intended one
	// (here: none), which the next scan would read as a local change.
	info, err := os.Stat(filepath.Join(syncRoot, "observed.txt"))
	require.NoError(t, err)
	assert.Equal(t, info.ModTime().UnixNano(), o.Facts.ModTime)
}

// Validates: R-6.8.20
//
//stress:repeat
func TestClassifyResult_StalledTransferIsRetryableNotShutdown(t *testing.T) {
	t.Parallel()

	// What the graph boundary returns when its watchdog abandons a body:
	// even if a caller wrapped it with a cancellation, it is retry work.
	stalled := fmt.Errorf("downloading a.bin: %w: %w", graph.ErrTransferStalled, context.Canceled)

	decision := classifyResult(syncexec.CompletionForTest(&syncexec.Completion{Err: stalled}))

	// A shutdown classification would record nothing to retry.
	assert.Equal(t, resultRequeue, decision.Class)
	assert.Equal(t, syncdomain.PersistRetryWork, decision.Persistence)
}

// Validates: R-5.5.1
func TestExecutor_Download_KnownEmptyItemRejectsNonEmptyBody(t *testing.T) {
	t.Parallel()

	dl := &syncfixture.ExecutorMockDownloader{
		DownloadFn: func(_ context.Context, _ driveid.ID, _ string, w io.Writer) (int64, error) {
			n, err := w.Write([]byte("<html>not the empty file</html>"))
			return int64(n), err
		},
	}

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, dl, &syncfixture.ExecutorMockUploader{})
	e := syncexec.NewExecution(cfg)

	// remote_state holds a real size of 0 (not NULL) for this hashless item.
	o := e.ExecuteDownload(t.Context(), (&syncexec.StepForTest{
		Does:    syncexec.DownloadForTest,
		Path:    "empty.txt",
		ItemID:  "item1",
		DriveID: driveid.New(synctest.TestDriveID),
		Remote:  &syncexec.ThereForTest{Size: 0, SizeKnown: true, Mtime: 1},
	}).Work())

	// A known size of 0 is not read as "unknown", which would accept any body.
	require.Error(t, o.Err)
	require.ErrorIs(t, o.Err, driveops.ErrDownloadIntegrity)
	assert.NoFileExists(t, filepath.Join(syncRoot, "empty.txt"))
}
