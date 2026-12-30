package cli

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
)

type fakePutTargetResolver map[string]*graph.Item

func (f fakePutTargetResolver) ResolveItem(_ context.Context, remotePath string) (*graph.Item, error) {
	if item, ok := f[remotePath]; ok {
		return item, nil
	}

	return nil, graph.ErrNotFound
}

// Validates: R-1.3.7
func TestResolvePutFileTarget_UploadsIntoFolders(t *testing.T) {
	t.Parallel()

	resolver := fakePutTargetResolver{
		"/docs":       {IsFolder: true},
		"/docs/a.txt": {},
	}
	for _, tt := range []struct{ target, want string }{
		{"/docs/", "/docs/one.txt"},
		{"/docs", "/docs/one.txt"},
		{"/", "/one.txt"},
		{"/docs/a.txt", "/docs/a.txt"},
		{"/docs/new.txt", "/docs/new.txt"},
	} {
		got, err := resolvePutFileTarget(t.Context(), resolver, tt.target, "one.txt")
		require.NoError(t, err, tt.target)
		assert.Equal(t, tt.want, got, tt.target)
	}
}

// Validates: R-1.2.6
func TestLocalFileTarget_DownloadsIntoDirectories(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	sep := string(filepath.Separator)
	file := filepath.Join(dir, "existing.txt")
	require.NoError(t, os.WriteFile(file, []byte("x"), 0o600))
	for _, tt := range []struct{ local, want string }{
		{local: dir, want: filepath.Join(dir, "one.txt")},
		{local: dir + sep, want: filepath.Join(dir, "one.txt")},
		{local: "." + sep, want: "one.txt"},
		{local: filepath.Join(dir, "renamed.txt"), want: filepath.Join(dir, "renamed.txt")},
		{local: file, want: file}, // an existing file is overwritten, not entered
	} {
		got, err := localFileTarget([]string{"/one.txt", tt.local}, "one.txt")
		require.NoError(t, err, tt.local)
		assert.Equal(t, tt.want, got, tt.local)
	}

	got, err := localFileTarget([]string{"/one.txt"}, "one.txt")
	require.NoError(t, err)
	assert.Equal(t, "one.txt", got, "no local path: the remote name in the working directory")
}

// Wherever a file get takes the remote name as the local file's name, with no
// local path or into a local folder, a name that is not one plain local name
// is refused; a local file the user names is not checked.
//
// Validates: R-1.2.7, R-1.2.6
func TestLocalFileTarget_RefusesAnUnsafeRemoteName(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	for _, name := range []string{"", ".", ".."} {
		for _, args := range [][]string{{"/x"}, {"/x", dir}, {"/x", "into" + string(filepath.Separator)}} {
			_, err := localFileTarget(args, name)
			var refused *driveops.RefusedNameError
			require.ErrorAs(t, err, &refused, "%q into %q", name, args)
			assert.Equal(t, name, refused.Name)
			require.ErrorContains(t, err, "name the local file to download to")
		}

		named := filepath.Join(dir, "chosen.txt")
		got, err := localFileTarget([]string{"/x", named}, name)
		require.NoError(t, err)
		assert.Equal(t, named, got)
	}
}

// Validates: R-1.7.3
func TestMoveTargetChecksAndDisplayPaths(t *testing.T) {
	t.Parallel()

	assert.True(t, isWithinRemotePath("/a/b/c", "/a"))
	assert.True(t, isWithinRemotePath("/A/b", "/a"), "OneDrive paths compare case-insensitively")
	assert.True(t, isWithinRemotePath("/a", "/a/"))
	assert.False(t, isWithinRemotePath("/ab", "/a"))
	assert.False(t, isWithinRemotePath("/b/a", "/a"))
	assert.True(t, isWithinRemotePath("/STRASSE/x", "/stra\u00dfe"), "full case folding, like OneDrive")
	assert.False(t, isWithinRemotePath("/stra\u00dfex/y", "/strasse"))

	assert.Equal(t, "/a/b/copy.txt", joinDisplayPath("/a/b/", "copy.txt"))
	assert.Equal(t, "/a/b/copy.txt", joinDisplayPath("a/b", "copy.txt"))
	assert.Equal(t, "/copy.txt", joinDisplayPath("/", "copy.txt"))
	assert.Equal(t, "/a/c", moveTargetPath("/a", destInfo{destIsDir: true, newName: "c"}))
	assert.Equal(t, "/a/x", moveTargetPath("a/x", destInfo{}))
}

// Someone else's edit stops a put before it sends anything (412) or while it
// sends (the session is gone). Either way nothing was replaced, and put says
// the same.
//
// Validates: R-6.6.11
func TestCommandErrorText_PutOverAnEditMadeMeanwhile(t *testing.T) {
	t.Parallel()

	for _, cause := range []error{
		&graph.GraphError{StatusCode: http.StatusPreconditionFailed, Code: "resourceModified", Err: graph.ErrPreconditionFailed},
		driveops.ErrUploadSessionInvalidated,
	} {
		assert.Equal(t,
			"Error: /docs/a.txt changed on OneDrive while it was being uploaded, so it was not replaced. "+
				"Check it there, then run the command again to replace it.",
			commandErrorText(newRemoteOpError("uploading", "/docs/a.txt", fmt.Errorf("sending the file: %w", cause)), false))
	}
}

// Validates: R-6.6.11
func TestRemoteFailureText_NotImplementedPassesOnOneDriveMessage(t *testing.T) {
	t.Parallel()

	err := newRemoteOpError("uploading", "/docs", &graph.GraphError{
		StatusCode: 501,
		Message:    "Cannot upload content to an item representing a folder.",
		Err:        graph.ErrServerError,
	})
	assert.Equal(t, "OneDrive cannot do this for /docs: Cannot upload content to an item representing a folder.", remoteFailureText(err))

	outage := newRemoteOpError("uploading", "/docs", &graph.GraphError{StatusCode: 503, Err: graph.ErrServerError})
	assert.Contains(t, remoteFailureText(outage), "temporary server problem")
	assert.False(t, graph.IsNotSupported(errors.New("plain")))
}
