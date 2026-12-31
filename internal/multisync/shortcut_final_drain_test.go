package multisync

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func testFinalDrainMount(t *testing.T, childID string, bindingID string) *mountSpec {
	t.Helper()

	return &mountSpec{
		mountSettings: mountSettings{
			id: mountID(childID), parentMountID: "parent", remoteDriveID: driveid.New("0000000000000002"),
			tokenOwnerCanonical: synctest.CanonicalID("personal:owner-example-com"),
		},
		command: &syncshortcut.ShortcutChildRunCommand{
			Mode:   syncshortcut.ShortcutChildRunModeFinalDrain,
			AckRef: testShortcutChildAckRef(t, bindingID),
		},
	}
}

// Validates: R-2.4.8
func TestClassifyShortcutChildDrainResultsOnlyCleanIsAckable(t *testing.T) {
	t.Parallel()

	mounts := []*mountSpec{
		testFinalDrainMount(t, "clean", "binding-clean"),
		testFinalDrainMount(t, "failed", "binding-failed"),
		testFinalDrainMount(t, "missing", "binding-missing"),
		testFinalDrainMount(t, "root-missing", "binding-root"),
	}
	reports := []*MountReport{
		{
			Identity: MountIdentity{MountID: "clean"},
			Report:   &syncengine.Report{},
		},
		{
			Identity: MountIdentity{MountID: "failed"},
			Report: &syncengine.Report{
				Failed:         1,
				LastPassFailed: 1,
				Errors: []error{
					errors.New("upload blocked"),
				},
			},
		},
		{
			Identity: MountIdentity{MountID: "root-missing"},
			Err:      fmt.Errorf("opening child root: %w", syncdomain.ErrMountRootUnavailable),
		},
	}

	results := classifyShortcutChildDrainResults(
		mounts,
		reports,
	)

	require.Len(t, results, 4)
	byMount := make(map[string]shortcutChildDrainResult, len(results))
	for _, result := range results {
		byMount[result.MountID] = result
	}
	assert.Equal(t, shortcutChildDrainClean, byMount["clean"].Status)
	assert.Equal(t, shortcutChildDrainBlocked, byMount["failed"].Status)
	assert.Equal(t, shortcutChildDrainFailed, byMount["missing"].Status)
	assert.Equal(t, shortcutChildDrainRootUnavailable, byMount["root-missing"].Status)

	clean := cleanShortcutChildDrainResults(results)
	require.Len(t, clean, 1)
	assert.Equal(t, "clean", clean[0].MountID)
	assert.False(t, clean[0].AckRef.IsZero())
}

// Validates: R-2.4.8
func TestAcknowledgeSuccessfulFinalDrainsRequiresLiveParentAck(t *testing.T) {
	t.Parallel()

	err := acknowledgeSuccessfulFinalDrains(
		t.Context(),
		[]shortcutChildDrainResult{{
			MountID: "child",
			AckRef:  testShortcutChildAckRef(t, "binding-clean"),
			Status:  shortcutChildDrainClean,
		}},
		[]*mountSpec{testFinalDrainMount(t, "child", "binding-clean")},
		nil,
	)

	require.Error(t, err)
	assert.Contains(t, err.Error(), "drive parent is not running, so removed shortcut child can't be released yet")
}
