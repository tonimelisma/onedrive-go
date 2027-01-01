package sync

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-2.8.6
//
// A transfer that failed and is tried again is ended like any other once nobody
// wants it, and what was saved meanwhile does not wait for it.
//
//stress:repeat
func TestRunWatch_ATransferTriedAgainIsEndedWhenItIsNoLongerWanted(t *testing.T) {
	t.Parallel()

	for _, up := range []bool{false, true} {
		t.Run(fmt.Sprintf("goes up %t", up), func(t *testing.T) {
			t.Parallel()

			remote := newEvidenceRemote()
			w := &longWatch{t: t, remote: remote, client: remote.client(t), began: make(chan struct{}), end: make(chan struct{})}
			var tries atomic.Int64
			ended := make(chan error, 1)
			slowTransfers(t, w.client, remote, func(ctx context.Context, size int64) error {
				switch {
				case size != int64(len(longContent)):
					return nil
				case tries.Add(1) == 1:
					return errors.New(scenarioConnectionReset)
				}
				err := w.hold(ctx)
				ended <- err

				return err
			}, func() bool { return false })
			w.eng, w.here = newTestEngine(t, w.client)
			w.hearOfEveryChange()
			w.start()
			if up {
				w.save("big", longContent)
			} else {
				remote.putFileAt(t, "big", longContent)
			}
			w.awaitLong()

			if up {
				require.NoError(t, os.Remove(w.here+"/big"))
			} else {
				remote.deleteAt(t, "big")
			}
			w.save("small", savedMeanwhile)
			w.awaitThere("small")
			require.ErrorIs(t, synctest.ReceiveWithin(t, ended, "the transfer to end"), context.Canceled)
			w.awaitBoth(map[string]string{"small": savedMeanwhile}, "nothing of it is left")
			w.stop()
		})
	}
}

// Validates: R-2.8.6, R-2.3.1
//
// OneDrive refuses an upload into a file after a look was made beside it. What the user
// did meanwhile stands on both sides, and so does the content that was refused, as long
// as nobody replaced it.
func TestRunWatch_AnUploadThatIsRefusedAfterALookLosesNothing(t *testing.T) {
	t.Parallel()

	for name, refusal := range map[string]error{
		"changed there": scenarioPreconditionFailed(),
		"throttled":     &graph.GraphError{StatusCode: http.StatusTooManyRequests, Err: graph.ErrThrottled},
	} {
		for change, want := range map[string]map[string]string{
			"nothing else":         {"big": longContent},
			"saved again":          {"big": "newer\n"},
			"replaced by a folder": {"big": "/", "big/in": "in\n"},
			"deleted here":         {},
			"saved there":          nil,
		} {
			t.Run(name+", "+change, func(t *testing.T) {
				t.Parallel()

				remote := newEvidenceRemote()
				remote.putFileAt(t, "big", "old\n")
				w := &longWatch{t: t, remote: remote, client: remote.client(t), began: make(chan struct{}), end: make(chan struct{})}
				var tries atomic.Int64
				slowTransfers(t, w.client, remote, func(ctx context.Context, size int64) error {
					if size != int64(len(longContent)) || tries.Add(1) > 1 {
						return nil
					}

					return errors.Join(w.hold(ctx), refusal)
				}, func() bool { return false })
				w.eng, w.here = newTestEngine(t, w.client)
				w.hearOfEveryChange()
				w.start()
				w.save("big", longContent)
				w.awaitLong()

				big := filepath.Join(w.here, "big")
				switch change {
				case "saved again":
					w.save("big", "newer\n")
				case "replaced by a folder":
					require.NoError(t, os.Remove(big))
					require.NoError(t, os.Mkdir(big, 0o700))
					w.save("big/in", "in\n")
				case "deleted here":
					require.NoError(t, os.Remove(big))
				case "saved there":
					remote.putFileAt(t, "big", "theirs\n")
				}
				w.save("small", savedMeanwhile)
				if want == nil {
					close(w.end)
					require.Eventually(t, func() bool {
						here, err := readModelLocalTree(w.here)
						contents := slices.Sorted(maps.Values(here))

						return err == nil && maps.Equal(here, remote.tree()) &&
							slices.Equal(contents, slices.Sorted(slices.Values([]string{longContent, savedMeanwhile, "theirs\n"})))
					}, synctest.EventWait, 10*time.Millisecond, "both contents stay")
				} else {
					w.awaitThere("small")
					close(w.end)
					want = maps.Clone(want)
					want["small"] = savedMeanwhile
					w.awaitBoth(want, "both sides")
				}
				w.stop()
			})
		}
	}
}

// Validates: R-6.2.17, R-2.8.6
//
// The user confirms the held deletes, and the look that follows finds a transfer that
// is not wanted any more. The confirmation holds for the plan that is made once that
// transfer has ended.
//
//stress:repeat
func TestRunWatch_AConfirmationOutlivesALookThatEndsATransfer(t *testing.T) {
	t.Parallel()

	const deleted = 70
	remote := seedDeleteSafetyRemote(t, 200)
	w := longWatchOf(t, remote)
	capture, logger := synctest.NewLogCapture()
	w.eng, w.here = newTestEngineWithLogger(t, w.client, logger)
	w.hearOfEveryChange()
	runScenarioPass(t, w.eng)
	for i := range deleted {
		require.NoError(t, os.Remove(deleteSafetyFilePath(w.here, i)))
	}
	w.start()
	require.Eventually(t, func() bool { return len(readHeldDeletes(t, w.eng)) == deleted }, synctest.EventWait, 10*time.Millisecond)
	w.save("big", longContent)
	w.awaitLong()

	w.save("big", "another content\n")
	require.NoError(t, w.eng.ConfirmHeldDeletes(t.Context(), syncdomain.ConfirmationOf(readHeldDeletes(t, w.eng))))
	require.Eventually(t, func() bool {
		return slices.ContainsFunc(capture.With("held deletes replaced"), func(held synctest.CapturedRecord) bool {
			return held.Attrs["previous"] == strconv.Itoa(deleted) && held.Attrs["held"] == "0"
		})
	}, synctest.EventWait, 10*time.Millisecond, "a plan takes the confirmed deletes")
	w.stop()
}

// resumingClient interrupts the first try of an upload also where it goes on from its
// session, and holds the second try there until goOn is closed.
type resumingClient struct {
	*scenarioSessionClient
	began, goOn chan struct{}
	// ended is what the held upload came to.
	ended chan error
	tries atomic.Int64
}

func (c *resumingClient) ResumeUpload(
	ctx context.Context, session *graph.UploadSession, content io.ReaderAt, size int64, progress graph.ProgressFunc,
) (*graph.Item, error) {
	try := c.tries.Add(1)
	if try == 1 {
		c.remote.mu.Lock()
		c.remote.interruptFragmentAt = 2 * scenarioSessionFragmentSize
		c.remote.mu.Unlock()
	}
	if try != 2 {
		return c.scenarioSessionClient.ResumeUpload(ctx, session, content, size, progress)
	}
	if _, err := content.ReadAt(make([]byte, 1), 0); err != nil {
		return nil, fmt.Errorf("the first byte: %w", err)
	}
	close(c.began)
	select {
	case <-c.goOn:
	case <-ctx.Done():
		c.ended <- ctx.Err()

		return nil, fmt.Errorf("resume the upload: %w", ctx.Err())
	}
	item, err := c.scenarioSessionClient.ResumeUpload(ctx, session, content, size, progress)
	c.ended <- err

	return item, err
}

// Validates: R-5.6.13, R-2.8.6
//
// The second try of a large upload goes on from its session while the folder it goes into is renamed on
// OneDrive. No plan ends the session of an upload that runs.
//
//stress:repeat
func TestRunWatch_ARunningUploadKeepsItsSessionWhenItsFolderIsRenamedThere(t *testing.T) {
	t.Parallel()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	remote.mkdirAt(t, "d")
	w := longWatchOf(t, remote)
	client := &resumingClient{
		scenarioSessionClient: &scenarioSessionClient{EngineMockClient: w.client, t: t, remote: remote},
		began:                 make(chan struct{}), goOn: make(chan struct{}), ended: make(chan error, 1),
	}
	w.eng, w.here = newTestEngineInDirWith(t, t.Context(), w.client, t.TempDir(), func(inputs *engineInputs) { inputs.Uploads = client })
	w.hearOfEveryChange()
	w.start()
	remote.mu.Lock()
	remote.interruptFragmentAt = scenarioSessionFragmentSize
	remote.mu.Unlock()
	big := strings.Repeat("a", scenarioLargeFileSize)
	w.save("d/big", big)
	synctest.ReceiveWithin(t, client.began, "the upload to go on")
	sessions := openSessionURLs(remote)
	require.Len(t, sessions, 1)

	remote.moveAt(t, "d", "e")
	remote.putFileAt(t, "theirs", "theirs\n") // a plan that knows this one knows of the rename
	require.Eventually(t, func() bool {
		_, err := os.Stat(w.here + "/theirs")

		return err == nil
	}, synctest.EventWait, 10*time.Millisecond)
	assert.True(t, remote.holdsSession(sessions[0]))
	close(client.goOn)
	require.NoError(t, synctest.ReceiveWithin(t, client.ended, "the upload to end"))
	w.awaitBoth(map[string]string{"e": "/", "e/big": big, "theirs": "theirs\n"}, "the file is in the renamed folder")
	w.stop()
}
