package multisync

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validates: R-2.4.8, R-2.4.19, R-2.4.26, R-2.17.6
//
// OneDrive respells the name of the shared folder Red and of the user's own folder docs,
// and the user does something with both here. With both the same happens, in one-shot syncs
// and in a watch: a move or a delete here is not undone.
func TestSync_AnotherSpellingOnOneDriveUndoesNothingHere(t *testing.T) {
	watches := func(s *sharedFolders, here, online string) {
		ctx, stop := context.WithCancel(s.t.Context())
		ended := make(chan error, 1)
		go func() {
			ended <- s.orchestrator().RunWatch(ctx, syncdomain.SyncBidirectional,
				syncengine.WatchOptions{PollInterval: time.Minute, Debounce: time.Millisecond})
		}()
		assert.Eventually(s.t, func() bool { return s.cloud.tree(ownRoot) == online && s.here() == here },
			30*time.Second, 5*time.Millisecond)
		stop()
		require.NoError(s.t, <-ended)
	}
	for name, tc := range map[string]struct {
		change       func(s *sharedFolders)
		here, online string
	}{
		"nothing": {
			func(*sharedFolders) {},
			"Blue/ Blue/blue.txt=of-blue DOCS/ DOCS/a.txt=own RED/ RED/red.txt=of-red", "Blue-> DOCS/ DOCS/a.txt=own RED->",
		},
		"renamed": {
			func(s *sharedFolders) {
				s.move("Red", "pics")
				s.move("docs", "own")
			},
			"Blue/ Blue/blue.txt=of-blue own/ own/a.txt=own pics/ pics/red.txt=of-red", "Blue-> own/ own/a.txt=own pics->",
		},
		"moved into a new folder": {
			func(s *sharedFolders) {
				s.move("Red", "box/Red")
				s.move("docs", "box/docs")
			},
			"Blue/ Blue/blue.txt=of-blue box/ box/Red/ box/Red/red.txt=of-red box/docs/ box/docs/a.txt=own",
			"Blue-> box/ box/Red-> box/docs/ box/docs/a.txt=own",
		},
		"deleted": {
			func(s *sharedFolders) {
				require.NoError(s.t, os.RemoveAll(s.at("Red")))
				require.NoError(s.t, os.RemoveAll(s.at("docs")))
			},
			"Blue/ Blue/blue.txt=of-blue", "Blue->",
		},
	} {
		for kind, sync := range map[string]func(s *sharedFolders, here, online string){
			"one-shot": func(s *sharedFolders, _, _ string) { s.sync() },
			"watch":    watches,
		} {
			t.Run(name+" "+kind, func(t *testing.T) {
				s := newSyncedSharedFolders(t)
				tc.change(s)
				s.cloud.edit(func() {
					s.cloud.move(redLink, ownRoot, "RED")
					s.cloud.move(ownFolder, ownRoot, "DOCS")
				})

				sync(s, tc.here, tc.online)

				assert.Equal(t, tc.here, s.here())
				assert.Equal(t, tc.online, s.cloud.tree(ownRoot))
				assert.Equal(t, "red.txt=of-red", s.cloud.tree("red"))
			})
		}
	}
}
