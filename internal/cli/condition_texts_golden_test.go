package cli

import (
	"fmt"
	"strings"
	"testing"

	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// What `status` says of every condition key, at a drive's own root and at a
// shared folder's; one paragraph per key, then one for a key outside the
// set and one for none.
//
// Validates: R-2.10.4, R-6.8.16
func TestDescribeStoredStatusCondition_TextOfEveryKey(t *testing.T) {
	t.Parallel()

	keys := []syncdomain.ConditionKey{
		syncdomain.ConditionDeletesHeld,
		syncdomain.ConditionAuthenticationRequired,
		syncdomain.ConditionQuotaExceeded,
		syncdomain.ConditionServiceOutage,
		syncdomain.ConditionRateLimited,
		syncdomain.ConditionRemoteWriteDenied,
		syncdomain.ConditionRemoteReadDenied,
		syncdomain.ConditionRemoteRootNotFound,
		syncdomain.ConditionLocalReadDenied,
		syncdomain.ConditionLocalWriteDenied,
		syncdomain.ConditionInvalidFilename,
		syncdomain.ConditionPathTooLong,
		syncdomain.ConditionFileTooLarge,
		syncdomain.ConditionCaseCollision,
		syncdomain.ConditionRemoteNameTwin,
		syncdomain.ConditionDiskFull,
		syncdomain.ConditionHashError,
		syncdomain.ConditionFileTooLargeForSpace,
		syncdomain.ConditionLocalNameTooLong,
		syncdomain.ConditionLocalReadOnly,
		syncdomain.ConditionLocalUnsyncable,
		syncdomain.ConditionLocalMountBoundary,
		syncdomain.ConditionLocalMountMissing,
		syncdomain.ConditionLocalInterrupted,
		syncdomain.ConditionRemovedFolderKept,
		syncdomain.ConditionLocalFileTooLarge,
		syncdomain.ConditionLocalBusy,
		syncdomain.ConditionLocalCallAbandoned,
		syncdomain.ConditionLocalCrossDevice,
		syncdomain.ConditionUnsupportedOperation,
		syncdomain.ConditionMalwareDetected,
		syncdomain.ConditionLocalDatabaseOpen,
		syncdomain.ConditionUploadVerification,
		syncdomain.ConditionDownloadIntegrity,
		syncdomain.ConditionUnexpectedCondition,
		"not_a_condition_key", "",
	}

	var got strings.Builder
	for _, key := range keys {
		fmt.Fprintf(&got, "== %q\n", key)
		for _, where := range []struct {
			name  string
			root  statusStoreRoot
			scope syncdomain.ScopeKey
		}{
			{name: "drive", root: statusStoreRootDrive, scope: syncdomain.SKPermRemoteRead("")},
			{name: "shared folder", root: statusStoreRootSharedFolder, scope: syncdomain.SKPermRemoteRead("")},
			{name: "in a shared folder", root: statusStoreRootSharedFolder, scope: syncdomain.SKPermRemoteRead("a")},
		} {
			text := describeStoredStatusCondition(&syncstore.StoredConditionGroup{ConditionKey: key, ScopeKey: where.scope}, where.root)
			fmt.Fprintf(&got, "%s: %s\n  %s\n  %s\n", where.name, text.Title, text.Reason, text.Action)
		}
	}

	assertGoldenFile(t, "condition_texts.golden", []byte(got.String()))
}
