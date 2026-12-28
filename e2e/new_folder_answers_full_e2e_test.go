//go:build e2e && e2e_full

package e2e

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-5.6.14
//
// The log says at which instants OneDrive refused a create in a folder just
// made, and whether it found the folder by its ID and by its path right then
// (graph-api-quirks.md, "Recently Created Parent Folders Can Lag Child
// Routes"). What lags is only logged: the test asks that each folder takes a
// create for as long as the product sends one again. The log numbers the
// folders and holds no name and no ID.
//
// It does not run beside other tests, whose requests would slow its own.
func TestE2E_Create_AnswersAboutANewFolder(t *testing.T) {
	const folders = 4

	account, err := openOwnDrive(drive)
	require.NoError(t, err)
	testFolder := fmt.Sprintf("onedrive-go-e2e-new-folder-%d", time.Now().UnixNano())
	t.Cleanup(func() { removeAndConfirm(t, account, testFolder) })

	base := makeSettledFolder(t, account, "root", testFolder)
	var all []newFolderRound
	for n := 1; n <= folders; n++ {
		name := fmt.Sprintf("new-%d", n)
		itemID := makeSettledFolder(t, account, itemRoute(base), name)
		rounds, watchErr := account.watchNewFolder(t.Context(), itemID, testFolder+"/"+name, newFolderBound())
		require.NoError(t, watchErr)
		t.Logf("folder %d of %d, seconds after it was made:\n%s", n, folders, newFolderTable(rounds))
		assert.True(t, tookACreate(rounds), "folder %d took no create within %s", n, newFolderBound())
		all = append(all, rounds...)
	}
	t.Log(newFolderVerdict(all))
}

// makeSettledFolder makes a folder in one that may itself be new, and returns
// its ID: the create is sent again while OneDrive refuses it as the product's
// would be.
func makeSettledFolder(t *testing.T, account *ownDrive, parentRoute, name string) string {
	t.Helper()

	var last newFolderAnswer
	for attempt, deadline := 0, time.Now().Add(remoteWritePropagationTimeout); time.Now().Before(deadline); attempt++ {
		if attempt > 0 {
			sleepForLiveTestPropagation(pollBackoff(attempt))
		}
		itemID, made, err := account.makeFolder(t.Context(), parentRoute, name)
		require.NoError(t, err)
		if made.isOK() {
			require.NotEmpty(t, itemID, "the answer to a create names the folder")

			return itemID
		}
		last = made
		isRefusedForNow := made.status == http.StatusNotFound || made.status == http.StatusTooManyRequests ||
			made.status >= http.StatusInternalServerError || strings.Contains(made.code, "resourceModified")
		require.True(t, isRefusedForNow, "making a folder for the test: %s", made)
	}
	require.Fail(t, "no folder for the test could be made", "last answer: %s", last)

	return ""
}
