//go:build e2e && e2e_full

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-2.17.2
//
// The log names the fields OneDrive gives a deleted folder and a deleted file in
// the change list, and so whether it says which of the two was deleted
// (graph-api-quirks.md, "A Deletion Need Not Say What Was Deleted"). One pair is
// there before the position the changes are read from, the other is made and
// deleted after it. Sync takes either answer, so the test asks only for the
// deletions of the first pair. The log holds names of fields and nothing else
// of an answer.
func TestE2E_Delta_FieldsOfDeletedItems(t *testing.T) {
	registerLogDump(t)

	cfgPath := writeMinimalConfig(t)
	account, err := openOwnDrive(drive)
	require.NoError(t, err)
	testFolder := fmt.Sprintf("onedrive-go-e2e-deleted-fields-%d", time.Now().UnixNano())
	t.Cleanup(func() { removeAndConfirm(t, account, testFolder) })

	runCLIWithConfig(t, cfgPath, nil, "mkdir", "/"+testFolder)
	kinds := make(map[string]string) // what each item is, by its ID in uppercase
	makePair := func(when string) {
		folder, file := "folder-"+when, "file-"+when+".txt"
		runCLIWithConfig(t, cfgPath, nil, "mkdir", "/"+testFolder+"/"+folder)
		putRemoteFile(t, cfgPath, nil, "/"+testFolder+"/"+file, "deleted soon\n")
		waitForRemoteFixtureSeedVisible(t, cfgPath, nil, drive, "/"+testFolder+"/"+folder)
		waitForRemoteFixtureSeedVisible(t, cfgPath, nil, drive, "/"+testFolder+"/"+file)
		for name, itemID := range listedIDs(t, account, testFolder, folder, file) {
			kinds[itemID] = map[string]string{folder: "folder", file: "file"}[name] + " made " + when + " the position"
		}
	}
	deletePair := func(when string) {
		runCLIWithConfig(t, cfgPath, nil, "rm", "-r", "/"+testFolder+"/folder-"+when)
		runCLIWithConfig(t, cfgPath, nil, "rm", "/"+testFolder+"/file-"+when+".txt")
	}

	makePair("before")
	_, position, err := account.changesSince(t.Context(), "")
	require.NoError(t, err)
	makePair("after")
	deletePair("after")
	deletePair("before")

	fields := make(map[string][]string)
	areReported := func() bool {
		return fields["folder made before the position"] != nil && fields["file made before the position"] != nil
	}
	for attempt, deadline := 0, time.Now().Add(syncConvergeTimeout); !areReported() && time.Now().Before(deadline); attempt++ {
		sleepForLiveTestPropagation(pollBackoff(attempt))
		changes, _, readErr := account.changesSince(t.Context(), position)
		require.NoError(t, readErr)
		for _, change := range changes {
			var id string
			require.NoError(t, json.Unmarshal(change["id"], &id))
			if what, isOurs := kinds[strings.ToUpper(id)]; isOurs && change["deleted"] != nil {
				fields[what] = change.fields()
			}
		}
	}

	for _, what := range kinds {
		if names := fields[what]; names == nil {
			t.Logf("deleted %s: no deletion reported", what)
		} else {
			t.Logf("deleted %s: folder named=%t, file named=%t, fields %q",
				what, slices.Contains(names, "folder"), slices.Contains(names, "file"), names)
		}
	}
	assert.True(t, areReported(), "the change list reports the deletion of what was there before its position")
}

// listedIDs are the item IDs, in uppercase, of what a folder in the drive's root
// holds under names, once a listing shows all of them.
func listedIDs(t *testing.T, account *ownDrive, folder string, names ...string) map[string]string {
	t.Helper()

	var lastErr error
	for attempt, deadline := 0, time.Now().Add(remoteWritePropagationTimeout); time.Now().Before(deadline); attempt++ {
		sleepForLiveTestPropagation(pollBackoff(attempt))
		var items []ownDriveItem
		items, lastErr = account.children(t.Context(), "root:/"+folder+":")
		found := make(map[string]string)
		for i := range items {
			if slices.Contains(names, items[i].Name) {
				found[items[i].Name] = strings.ToUpper(items[i].ID)
			}
		}
		if len(found) == len(names) {
			return found
		}
	}
	require.NoError(t, lastErr)
	require.Fail(t, "the listing never showed all that the test made")

	return nil
}

// removeAndConfirm removes a folder in the drive's root and asks until OneDrive
// says that it is not there.
func removeAndConfirm(t *testing.T, account *ownDrive, folder string) {
	t.Helper()

	if err := removeRemoteFolder(t, "", nil, drive, folder); err != nil {
		t.Logf("removing the test's folder: %v", err)
	}
	status := 0
	for attempt, deadline := 0, time.Now().Add(remoteDeletePropagationTimeout); status != http.StatusNotFound && time.Now().Before(deadline); attempt++ {
		sleepForLiveTestPropagation(pollBackoff(attempt))
		var err error
		//nolint:usetesting // the test's own context has ended when its teardown runs
		status, _, err = account.send(context.Background(), http.MethodGet, account.baseURL+"/me/drive/root:/"+folder, "", nil)
		if err != nil {
			t.Logf("asking whether the test's folder is gone: %v", err)
		}
	}
	assert.Equal(t, http.StatusNotFound, status, "the test's folder is gone from OneDrive")
}
