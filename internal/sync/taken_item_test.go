package sync

import (
	"context"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// renamedWhileSending is a drive where somebody renames the empty big.bin as
// its content is first sent, which ends the upload session.
type renamedWhileSending struct {
	*scenarioSessionClient
	renamed bool
}

func (c *renamedWhileSending) UploadFromSession(
	ctx context.Context, session *graph.UploadSession, content io.ReaderAt, size int64, progress graph.ProgressFunc,
) (*graph.Item, error) {
	if !c.renamed {
		c.renamed = true
		c.remote.moveAt(c.t, "big.bin", "theirs.bin")
		c.remote.dropSession(session.UploadURL)
	}

	return c.scenarioSessionClient.UploadFromSession(ctx, session, content, size, progress)
}

// Validates: R-5.6.14, R-5.6.15
//
// A person who renames a file on OneDrive while it is still being uploaded
// keeps the new name: the next passes bring it here and fill the file under it.
func TestRunOnce_AFileRenamedThereWhileItIsUploadedKeepsItsNewName(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.addFile(t, "item-other", "root", "other.txt", "other\n")
	client := &renamedWhileSending{scenarioSessionClient: remote.sessionClient(t)}
	eng, root := newTestEngineInDirWith(t, t.Context(), client.EngineMockClient, t.TempDir(), func(in *engineInputs) {
		in.Uploads = client
	})
	runScenarioPass(t, eng)
	content := strings.Repeat("n", scenarioLargeFileSize)
	require.NoError(t, os.WriteFile(filepath.Join(root, "big.bin"), []byte(content), 0o600))

	for range 3 {
		_, err := eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
		require.NoError(t, err)
		expireRetryWork(t, eng)
	}

	there := remote.tree()
	assert.ElementsMatch(t, []string{"other.txt", "theirs.bin"}, slices.Collect(maps.Keys(there)))
	assert.True(t, there["theirs.bin"] == content, "it is filled on OneDrive") //nolint:testifylint // a failure would print megabytes
	assert.NoFileExists(t, filepath.Join(root, "big.bin"))
	here, err := os.ReadFile(filepath.Join(root, "theirs.bin")) //nolint:gosec // the test's own folder
	require.NoError(t, err)
	assert.True(t, string(here) == content, "it is whole here") //nolint:testifylint // see above
}
