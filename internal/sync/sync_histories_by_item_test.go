package sync

import (
	"os"
	"path/filepath"
	"strings"
	stdsync "sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// historyUnrecorded starts a step that makes by hand what a sync left whose
// record a crash lost. By item, a sync dies instead: what it was doing is
// written down, and is part of what a crash leaves.
const historyUnrecorded = "unrecorded: "

// historyByItem is the history with the end the decision by item gives it.
func historyByItem(h *syncfixture.SyncHistory) *syncfixture.SyncHistory {
	end, listed := syncfixture.SyncHistoryEndsByItem()[h.Name]
	if !listed {
		return h
	}
	other := *h
	other.Want, other.Same, other.Steps = end.Want, end.Same, nil
	for _, step := range h.Steps {
		if step != end.Moot {
			other.Steps = append(other.Steps, step)
		}
	}

	return &other
}

// playUnrecorded plays a history whose sync dies after each of the changes it
// makes here in turn.
func playUnrecorded(t *testing.T, h *syncfixture.SyncHistory) {
	t.Helper()

	for diesAfter := 0; ; diesAfter++ {
		p := newHistoryPlay(t, h, noRefusal)
		p.diesAfter = diesAfter
		p.play()
		if !p.died {
			require.Positive(t, diesAfter, "the sync changed nothing here")

			return
		}
	}
}

// linkDuringSync has the user make the links of step once the next sync has
// decided, and drops the rest of the step: the sync does it.
func (p *historyPlay) linkDuringSync(step string) {
	edits := strings.TrimPrefix(step, "here: ")
	var once stdsync.Once
	p.sync.eng.hooks.recordFrontier = func(frontierStep, *syncdomain.Action) {
		once.Do(func() {
			for edit := range strings.SplitSeq(edits, "; ") {
				if words := strings.Fields(edit); words[0] == historyLink {
					assert.NoError(p.t, os.Link(p.here(words[1]), p.here(words[2])))
				}
			}
		})
	}
}

// armCrashHere has the next sync die after its diesAfter-th change here.
func (p *historyPlay) armCrashHere() {
	p.t.Helper()

	p.crash = &crashCapture{
		point: "a change here", skip: p.diesAfter,
		anyOf: []string{
			syncdomain.CrashPointLocalMoveDone, syncdomain.CrashPointDownloadRenamed, syncdomain.CrashPointLocalDeleteDone,
		},
		srcDir: filepath.Dir(p.sync.syncRoot), dstDir: p.t.TempDir(), remote: p.sync.remote,
	}
	p.sync.eng.armCrash(p.crash.hook)
}
