package sync

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.10.13
//
// A folder that refuses writes is one condition, whatever the steps are that
// it refuses: one scope for the folder, told as a write refusal, and no row per
// file. Once it takes writes again, the scope's trial ends it and every step is
// done.
func TestRunOnce_WhatAnUnwritableFolderRefusesIsOneWaitingScope(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root writes anywhere, so nothing is refused")
	}

	each := func(change func(remote *moveScenarioRemote, n int)) func(*moveScenarioRemote) {
		return func(remote *moveScenarioRemote) {
			for n := range 3 {
				change(remote, n)
			}
		}
	}
	for name, change := range map[string]func(*moveScenarioRemote){
		"delete": each(func(r *moveScenarioRemote, n int) { r.deleteRemotely(fmt.Sprintf("item-%d", n)) }),
		"folder delete": each(func(r *moveScenarioRemote, n int) {
			r.deleteRemotely(fmt.Sprintf("item-sub-%d", n))
		}),
		"download": each(func(r *moveScenarioRemote, n int) {
			r.addFile(t, fmt.Sprintf("item-new-%d", n), "item-d", fmt.Sprintf("new-%d.txt", n), "new\n")
		}),
		"download of an edit": each(func(r *moveScenarioRemote, n int) { r.setContent(t, fmt.Sprintf("item-%d", n), "edited\n") }),
		"rename": each(func(r *moveScenarioRemote, n int) {
			r.move(fmt.Sprintf("item-%d", n), "item-d", fmt.Sprintf("renamed-%d.txt", n))
		}),
		"move out": each(func(r *moveScenarioRemote, n int) {
			r.move(fmt.Sprintf("item-%d", n), "root", fmt.Sprintf("out-%d.txt", n))
		}),
		"folder create": each(func(r *moveScenarioRemote, n int) {
			r.addFolder(fmt.Sprintf("item-made-%d", n), "item-d", fmt.Sprintf("made-%d", n))
		}),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()

			remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
			remote.addFolder("item-d", "root", "d")
			for n := range 3 {
				remote.addFile(t, fmt.Sprintf("item-%d", n), "item-d", fmt.Sprintf("%d.txt", n), fmt.Sprintf("file %d\n", n))
				remote.addFolder(fmt.Sprintf("item-sub-%d", n), "item-d", fmt.Sprintf("sub-%d", n))
			}
			h := newSyncHarness(t, remote)
			clock := syncfixture.NewManualClock(time.Date(2026, 11, 2, 22, 23, 0, 0, time.UTC))
			installManualClockForTestEngine(h.eng, clock)
			runScenarioPass(t, h.eng)

			change(remote)
			folder := filepath.Join(h.syncRoot, "d")
			makeReadOnlyForTest(t, folder)
			_, err := h.eng.RunOnce(t.Context(), syncdomain.SyncBidirectional, RunOptions{})
			require.NoError(t, err)

			for _, row := range listRetryWorkForTest(t, h.eng.store, t.Context()) {
				assert.Fail(t, "a file has a row of its own", "%s: %s", row.Path, row.ConditionType)
			}
			scopes, err := h.eng.store.ListBlockScopes(t.Context())
			require.NoError(t, err)
			require.Len(t, scopes, 1)
			assert.Equal(t, syncdomain.SKPermLocalWrite("d"), scopes[0].Key)
			assert.Equal(t, syncdomain.IssueLocalWriteDenied, scopes[0].Key.ConditionType())

			require.NoError(t, os.Chmod(folder, 0o700)) //nolint:gosec // the folder takes writes again
			clock.Advance(time.Hour)
			runScenarioPass(t, h.eng)

			scopes, err = h.eng.store.ListBlockScopes(t.Context())
			require.NoError(t, err)
			assert.Empty(t, scopes, "the scope ends with the trial the folder let through")
			assert.Equal(t, remote.tree(), harnessLocalTree(t, h.syncRoot))
			requireScenarioQuietPlan(t, h.eng)
		})
	}
}
