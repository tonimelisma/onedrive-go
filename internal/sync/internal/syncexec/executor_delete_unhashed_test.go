package syncexec

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// localDeleteAction builds a local-delete action whose baseline carries no
// local hash, which is what the scanner records when hashing a file fails.
func localDeleteAction(path string, entry *syncdomain.BaselineEntry) *syncdomain.Action {
	return &syncdomain.Action{
		Type:   syncdomain.ActionLocalDelete,
		Path:   path,
		ItemID: "item1",
		View:   &syncdomain.PathView{Baseline: entry},
	}
}

func statMtime(t *testing.T, path string) int64 {
	t.Helper()

	info, err := os.Stat(path)
	require.NoError(t, err)

	return info.ModTime().UnixNano()
}

// Validates: R-6.2.4
//
// A baseline row can carry no local hash: the scanner records an empty hash
// when hashing fails. Skipping verification there deletes local content
// without ever checking whether the user changed it since, which is the
// destructive half of the case S4 exists to prevent.
func TestExecutor_LocalDelete_NoBaselineHashAndChangedFile_PreservesLocalContent(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg, syncfixture.EmptyBaseline())

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-unhashed.txt", "content the user extended after the failed hash")

	action := localDeleteAction("exec-unhashed.txt", &syncdomain.BaselineEntry{
		LocalHash:      "",
		LocalSize:      4,
		LocalSizeKnown: true,
		LocalMtime:     1,
	})

	o := e.ExecuteLocalDelete(t.Context(), action)

	require.ErrorIs(t, o.Error, syncdomain.ErrActionPreconditionChanged)
	assert.Equal(t, syncdomain.PermissionCapabilityLocalWrite, o.FailureCapability)

	contents, err := localpath.ReadFile(filepath.Join(syncRoot, "exec-unhashed.txt"))
	require.NoError(t, err)
	assert.Equal(t, "content the user extended after the failed hash", string(contents),
		"an unverifiable local delete must keep the local file")
}

// Validates: R-6.2.4, R-6.4.9
//
// A row without a local hash is judged by the hash OneDrive gave for the
// synced version: the file is deleted when it holds that content and kept when
// it does not. Size and modification time that still match prove nothing: an
// edit can keep both.
func TestExecutor_LocalDelete_NoLocalHashIsJudgedByTheRemoteHash(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name       string
		remoteHash string
		deleted    bool
	}{
		{name: "same content", remoteHash: syncfixture.HashContentQuickXor(t, "same"), deleted: true},
		{name: "other content", remoteHash: syncfixture.HashContentQuickXor(t, "sync")},
		{name: "no hash at all"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
			absPath := syncfixture.WriteExecTestFile(t, syncRoot, "unhashed.txt", "same")
			action := localDeleteAction("unhashed.txt", &syncdomain.BaselineEntry{
				RemoteHash:     tc.remoteHash,
				LocalSize:      int64(len("same")),
				LocalSizeKnown: true,
				LocalMtime:     statMtime(t, absPath),
			})

			o := NewExecution(cfg, syncfixture.EmptyBaseline()).ExecuteLocalDelete(t.Context(), action)

			if tc.deleted {
				syncfixture.RequireOutcomeSuccess(t, &o)
				assert.NoFileExists(t, absPath)
				return
			}
			require.ErrorIs(t, o.Error, syncdomain.ErrActionPreconditionChanged)
			requireExecFileContent(t, syncRoot, "unhashed.txt", "same")
		})
	}
}

// Validates: R-6.2.4
//
// With neither a hash nor a recorded size there is no evidence at all, and a
// destructive action may not proceed on no evidence.
func TestExecutor_LocalDelete_NoBaselineEvidence_PreservesLocalContent(t *testing.T) {
	t.Parallel()

	cfg, syncRoot := newTestExecutorConfig(t, &syncfixture.ExecutorMockItemClient{}, &syncfixture.ExecutorMockDownloader{}, &syncfixture.ExecutorMockUploader{})
	e := NewExecution(cfg, syncfixture.EmptyBaseline())

	syncfixture.WriteExecTestFile(t, syncRoot, "exec-no-evidence.txt", "irreplaceable")

	action := localDeleteAction("exec-no-evidence.txt", &syncdomain.BaselineEntry{})

	o := e.ExecuteLocalDelete(t.Context(), action)

	require.ErrorIs(t, o.Error, syncdomain.ErrActionPreconditionChanged)

	contents, err := localpath.ReadFile(filepath.Join(syncRoot, "exec-no-evidence.txt"))
	require.NoError(t, err)
	assert.Equal(t, "irreplaceable", string(contents))
}
