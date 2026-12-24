package sync

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	stdsync "sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/namekey"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncfixture"
	"github.com/tonimelisma/onedrive-go/internal/sync/internal/syncstoretest"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// historyResultsEnv names a file the run writes the histories and what each
// ended with to, as JSON.
const historyResultsEnv = "ONEDRIVE_GO_HISTORY_RESULTS"

// historyResult is what one run of a history ended with. Its failures are by
// kind: a planner that chooses otherwise fails place or item alone.
type historyResult struct {
	Refused  string            `json:"refused,omitempty"`
	Tree     map[string]string `json:"tree,omitempty"`
	Failures map[string]string `json:"failures,omitempty"`
}

// The kinds of a historyResult's failures.
const (
	historyUnsafe    = "safety"
	historyUnsettled = "settles"
	historyPlace     = "place"
	historyItem      = "item"
	// historyNoFault says a fault of the history never came about: this
	// planner's syncs do not pass the point it needs, so the history proves
	// nothing about it.
	historyNoFault = "fault"
)

// Validates: R-2.3.1, R-2.17.1, R-2.17.6, R-2.17.10, R-2.17.13
//
// Every past planner bug, replayed as the history that showed it.
func TestSyncHistories_EndAsTheirFixesPromised(t *testing.T) {
	t.Parallel()

	type outcome struct {
		syncfixture.SyncHistory

		Results []*historyResult `json:"results"`
	}
	histories := syncfixture.SyncHistories()
	outcomes := make([]outcome, len(histories))
	if to := os.Getenv(historyResultsEnv); to != "" {
		t.Cleanup(func() {
			data, err := json.MarshalIndent(map[string]any{
				"choices": syncfixture.SyncHistoryChoices(), "accidents": syncfixture.SyncHistoryAccidents(), "histories": outcomes,
			}, "", " ")
			require.NoError(t, err)
			require.NoError(t, os.WriteFile(to, data, 0o600)) //nolint:gosec // the file the person running the test names
		})
	}
	for i := range histories {
		h := &histories[i]
		outcomes[i] = outcome{SyncHistory: *h}
		t.Run(h.Name, func(t *testing.T) {
			t.Parallel()

			if byItemInTests(t) {
				h = historyByItem(h)
				if strings.Contains(strings.Join(h.Steps, "\n"), historyUnrecorded) {
					playUnrecorded(t, h)

					return
				}
			}
			first := playHistory(t, h, noRefusal)
			outcomes[i].Results = append(outcomes[i].Results, first.result)
			if !h.RefuseEachCreate {
				return
			}
			for refusal := range len(first.creates) {
				outcomes[i].Results = append(outcomes[i].Results, playHistory(t, h, refusal).result)
			}
		})
	}
}

func TestSyncHistories_NameOnlyKnownChoicesAndAccidents(t *testing.T) {
	t.Parallel()

	choices, accidents := syncfixture.SyncHistoryChoices(), syncfixture.SyncHistoryAccidents()
	used := map[string]bool{}
	names := map[string]bool{}
	for _, h := range syncfixture.SyncHistories() {
		assert.False(t, names[h.Name], "%s: the name is taken", h.Name)
		names[h.Name] = true
		assert.NotEmpty(t, h.Sources, h.Name)
		assert.True(t, h.Want != "" || len(h.Keep)+len(h.Holds) > 0, "%s states no outcome", h.Name)
		for _, choice := range h.Choices {
			assert.Contains(t, choices, choice, h.Name)
			used[choice] = true
		}
		for _, accident := range h.Accidents {
			assert.Contains(t, accidents, accident, h.Name)
			used[accident] = true
		}
	}
	assert.Len(t, used, len(choices)+len(accidents), "every choice and accident is some history's")
}

// The edits both sides make (syncfixture.SyncHistories).
const (
	historyMove       = "mv"
	historyMakeFolder = "mkdir"
	historyRemove     = "rm"
	historyLink       = "ln"
	historyPut        = "put"
)

// historyIdleSyncs is how many syncs in a row change nothing before a history
// counts as waiting for the user.
const historyIdleSyncs = 2

// noRefusal is the index of no create.
const noRefusal = -1

// historyPlay is one run of a history.
type historyPlay struct {
	t      *testing.T
	h      *syncfixture.SyncHistory
	sync   *syncHarness
	shim   *synctest.IdentityShim
	result *historyResult
	keep   []string
	// refusal is which create OneDrive refuses; diesAfter is after which
	// change here the sync dies whose record is lost.
	refusal, diesAfter int
	// items is the OneDrive item each path held at the start, or when a sync
	// step first saw it.
	items map[string]string
	// inodes is the inode number of each file deleted here.
	inodes map[string]uint64
	// afterSync undoes the faults that last one sync.
	afterSync []func()
	// saved is the content a fault writes here, until it has.
	saved atomic.Pointer[string]
	// started says the steps are done, so what Keep names must be somewhere.
	started bool
	crash   *crashCapture
	died    bool
	// idle counts the last syncs that changed nothing.
	idle int

	mu stdsync.Mutex
	// guarded by mu: creates are the names of the creates OneDrive got.
	creates []string
	// guarded by mu: failDownloads is how many downloads still fail.
	failDownloads int
}

// playHistory runs h, with OneDrive refusing the refusal-th create it gets,
// and checks what must hold.
func playHistory(t *testing.T, h *syncfixture.SyncHistory, refusal int) *historyPlay {
	t.Helper()

	return newHistoryPlay(t, h, refusal).play()
}

func (p *historyPlay) play() *historyPlay {
	t, h := p.t, p.h
	t.Helper()

	for i, step := range h.Steps {
		if byItemInTests(p.t) && i+1 < len(h.Steps) && strings.HasPrefix(h.Steps[i+1], historyUnrecorded) {
			if strings.HasPrefix(step, "here: ") {
				p.linkDuringSync(step)

				continue
			}
		}
		p.step(step)
	}
	p.started = true
	p.sync.beginRound(t)
	p.settle()
	if p.saved.Load() != nil {
		p.failf(historyNoFault, "no file was replaced here in two steps")
	} else {
		p.check()
	}
	if p.refusal != noRefusal && p.refusal < len(p.creates) {
		p.result.Refused = p.creates[p.refusal]
	}
	for _, kind := range slices.Sorted(maps.Keys(p.result.Failures)) {
		assert.Fail(t, kind, "%s\nrefused: %q\nsteps:\n  %s\nstate:%s",
			p.result.Failures[kind], p.result.Refused, strings.Join(h.Steps, "\n  "), syncStateDump(t, p.sync.eng))
	}

	return p
}

func newHistoryPlay(t *testing.T, h *syncfixture.SyncHistory, refusal int) *historyPlay {
	t.Helper()

	remote := newMoveScenarioRemote(driveid.New(syncfixture.EngineTestDriveID))
	p := &historyPlay{
		t: t, h: h, refusal: refusal, result: &historyResult{Failures: map[string]string{}},
		items: map[string]string{}, inodes: map[string]uint64{}, keep: slices.Clone(h.Keep),
	}
	for _, content := range syncfixture.SyncHistoryTree(h.Want) {
		if content != syncfixture.ModelFolderSentinel && !slices.Contains(p.keep, content) {
			p.keep = append(p.keep, content)
		}
	}
	tree := syncfixture.SyncHistoryTree(h.Start)
	for _, entry := range slices.Sorted(maps.Keys(tree)) {
		parent := scenarioRootID
		if dir := path.Dir(entry); dir != "." {
			parent = "item:" + dir
		}
		p.items[entry] = "item:" + entry
		if tree[entry] == syncfixture.ModelFolderSentinel {
			remote.addFolder(p.items[entry], parent, path.Base(entry))
		} else {
			remote.addFile(t, p.items[entry], parent, path.Base(entry), tree[entry])
		}
	}

	p.shim = synctest.NewIdentityShim()
	interpose := p.shim.Wrap
	switch {
	case slices.Contains(h.Needs, "no-birth-times"):
		p.shim = synctest.NewIdentityShimWithoutBirthTimes()
		interpose = p.shim.Wrap
	case slices.Contains(h.Needs, "folds-case"):
		interpose = synctest.CaseInsensitive
	}
	client := remote.sessionClient(t)
	download := client.DownloadFn
	client.DownloadFn = func(ctx context.Context, driveID driveid.ID, itemID string, w io.Writer) (int64, error) {
		if p.downloadFails() {
			return 0, errors.New(scenarioConnectionReset)
		}

		return download(ctx, driveID, itemID, w)
	}
	eng, syncRoot := newTestEngineInDirWith(t, t.Context(), client.EngineMockClient, t.TempDir(), func(inputs *engineInputs) {
		inputs.Uploads = client
		inputs.hooks.interposeSyncTree = interpose
	})
	eng.hooks.serializeWorkers = true
	p.sync = &syncHarness{eng: eng, remote: remote, syncRoot: syncRoot}
	runScenarioPass(t, eng)
	if slices.Contains(h.Needs, "birth-times") {
		for entry := range tree {
			skipUnlessBirthTimesRecorded(t, syncRoot, entry)
		}
	}
	remote.refuseCreate = func(_, name string) error { return p.create(name, refusal) }
	remote.afterDelete = func(live map[string]string) { p.requireKept(live, "after a delete on OneDrive") }

	return p
}

func (p *historyPlay) downloadFails() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.failDownloads == 0 {
		return false
	}
	p.failDownloads--

	return true
}

// create records a create OneDrive gets and refuses the refusal-th.
func (p *historyPlay) create(name string, refusal int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.creates = append(p.creates, name)
	if len(p.creates)-1 != refusal {
		return nil
	}

	return refusedCreate()
}

func refusedCreate() error {
	return &graph.GraphError{StatusCode: http.StatusBadRequest, Code: "invalidRequest", Err: graph.ErrBadRequest}
}

// step makes one step of the history.
func (p *historyPlay) step(step string) {
	p.t.Helper()

	if byItemInTests(p.t) && strings.HasPrefix(step, historyUnrecorded) {
		p.armCrashHere()

		return
	}
	switch step {
	case "sync":
		p.syncOnce()
		for entry := range p.sync.remote.tree() {
			if _, known := p.items[entry]; !known {
				p.items[entry] = requireScenarioRemoteID(p.t, p.sync.remote, entry)
			}
		}

		return
	case "full-listing":
		p.crashNow()
		_, err := syncstoretest.RawDB(p.t, p.sync.eng.baseline).ExecContext(p.t.Context(),
			`UPDATE observation_state SET next_full_remote_refresh_at = 1`)
		require.NoError(p.t, err)

		return
	}
	side, edits, _ := strings.Cut(step, ": ")
	for edit := range strings.SplitSeq(edits, "; ") {
		words := strings.Fields(edit)
		content, given := strings.CutPrefix(words[len(words)-1], "=")
		if given {
			words = words[:len(words)-1]
		}
		switch side {
		case "here", "unrecorded":
			p.editHere(words, content)
		case "onedrive":
			p.editOnOneDrive(words, content)
		case "fault":
			p.fault(words, content)
		default:
			require.Fail(p.t, "unknown side", step)
		}
	}
}

func (p *historyPlay) here(entry string) string {
	return filepath.Join(p.sync.syncRoot, filepath.FromSlash(entry))
}

func (p *historyPlay) editHere(words []string, content string) {
	p.t.Helper()

	at := p.here(words[1])
	switch words[0] {
	case historyMove:
		require.NoError(p.t, os.Rename(at, p.here(words[2])))
	case historyLink:
		require.NoError(p.t, os.Link(at, p.here(words[2])))
	case historyMakeFolder:
		require.NoError(p.t, os.Mkdir(at, 0o750))
	case historyRemove:
		p.inodes[words[1]] = realInode(p.t, p.sync.syncRoot, words[1])
		require.NoError(p.t, os.RemoveAll(at))
	case historyPut:
		require.NoError(p.t, os.WriteFile(at, []byte(content), 0o600))
	case "large":
		require.NoError(p.t, os.WriteFile(at, []byte(largeHistoryContent(content)), 0o600))
	case "reuse":
		require.NoError(p.t, os.WriteFile(at, []byte(content), 0o600))
		p.shim.Set(synctest.IdentityRule{Path: words[1], Inode: p.inodes[words[2]], BirthTime: reuseNewBirthTime})
	default:
		require.Fail(p.t, "unknown edit", strings.Join(words, " "))
	}
}

func (p *historyPlay) editOnOneDrive(words []string, content string) {
	p.t.Helper()

	remote := p.sync.remote
	switch words[0] {
	case historyMove:
		remote.moveAt(p.t, words[1], words[2])
	case historyMakeFolder:
		remote.mkdirAt(p.t, words[1])
	case historyRemove:
		remote.deleteAt(p.t, words[1])
	case historyPut:
		remote.putFileAt(p.t, words[1], content)
	default:
		require.Fail(p.t, "unknown edit", strings.Join(words, " "))
	}
}

// largeHistoryContent is content filled up to more than one request holds.
func largeHistoryContent(content string) string {
	return content + strings.Repeat("\n", scenarioLargeFileSize-len(content))
}

// fault makes one thing go wrong in the next sync.
func (p *historyPlay) fault(words []string, content string) {
	p.t.Helper()

	remote, eng := p.sync.remote, p.sync.eng
	switch words[0] {
	case "refuse-create":
		var once stdsync.Once
		remote.refuseCreate = func(_, name string) (err error) {
			if name == path.Base(words[1]) {
				once.Do(func() { err = refusedCreate() })
			}

			return err
		}
	case "fail-download":
		p.failDownloads = 1
	case "cut-upload":
		remote.mu.Lock()
		remote.interruptFragmentAt = scenarioSessionFragmentSize
		remote.mu.Unlock()
	case "unwritable-here":
		if os.Geteuid() == 0 {
			p.t.Skip("root ignores the permissions this history takes away")
		}
		dir := p.here(words[1])
		require.NoError(p.t, os.Chmod(dir, 0o500)) //nolint:gosec // the test makes its own folder read-only
		p.afterSync = append(p.afterSync, func() {
			require.NoError(p.t, os.Chmod(dir, 0o700)) //nolint:gosec // the test makes its own folder writable again
		})
	case "save-during-replace":
		at := p.here(words[1])
		p.saved.Store(&content)
		eng.armExecCrash(func(point string) error {
			// By item, the old file is deleted in a step of its own.
			gap := point == syncdomain.CrashPointLocalMoveDestinationRemoved
			if byItemInTests(p.t) {
				_, err := os.Lstat(at)
				gap = errors.Is(err, os.ErrNotExist)
			}
			if !gap || p.saved.Swap(nil) == nil {
				return nil
			}

			return os.WriteFile(at, []byte(content), 0o600)
		})
	default:
		point, known := map[string]string{
			"crash-after-delete-here":     syncdomain.CrashPointLocalDeleteDone,
			"crash-after-delete-onedrive": syncdomain.CrashPointRemoteDeleteDone,
			"crash-after-create-onedrive": syncdomain.CrashPointUploadCreatedUnrecorded,
		}[words[0]]
		require.True(p.t, known, "unknown fault %s", words[0])
		p.crash = &crashCapture{
			point: point, srcDir: filepath.Dir(p.sync.syncRoot), dstDir: p.t.TempDir(), remote: remote,
		}
		eng.armCrash(p.crash.hook)
	}
}

// crashNow runs the sync an armed crash stops and goes on from what the crash
// left.
func (p *historyPlay) crashNow() {
	p.t.Helper()

	if p.crash == nil {
		return
	}
	capture := p.crash
	p.crash = nil
	_, err := p.sync.eng.RunOnce(p.t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(p.t, err)
	if capture.anyOf != nil && !capture.captured {
		return // the sync ended before it came to the change to die after
	}
	p.died = true
	recovered := capture.reopen(p.t)
	recovered.remote.afterDelete = func(live map[string]string) { p.requireKept(live, "after a delete on OneDrive") }
	p.sync = recovered
}

// syncOnce runs one sync, with every failed action due again, and reports
// whether it had nothing to do.
func (p *historyPlay) syncOnce() bool {
	p.t.Helper()

	expireRetryWork(p.t, p.sync.eng)
	report, err := p.sync.eng.RunOnce(p.t.Context(), syncdomain.SyncBidirectional, RunOptions{})
	require.NoError(p.t, err)
	for _, undo := range p.afterSync {
		undo()
	}
	p.afterSync = nil
	p.sync.remote.mu.Lock()
	live := p.sync.remote.treeLocked()
	p.sync.remote.mu.Unlock()
	p.requireKept(live, "after a sync")

	if modelPassChanges(report) == 0 {
		p.idle++
	} else {
		p.idle = 0
	}

	return !report.LeftWork().Any() && modelPassChanges(report) == 0 && report.Failed == 0
}

// settle syncs until a sync has nothing to do.
func (p *historyPlay) settle() {
	p.t.Helper()

	p.crashNow()
	quiet := p.syncUntilQuiet()
	for i := 1; p.h.RenameClashes && i <= modelMaxSyncPasses; i++ {
		clash := p.nameClash()
		if clash == "" {
			break
		}
		p.sync.remote.moveAt(p.t, clash, path.Join(path.Dir(clash), fmt.Sprintf("r%d", i)))
		quiet = p.syncUntilQuiet()
	}
	if !quiet && !p.h.Unsettled {
		p.failf(historyUnsettled, "%d syncs did not finish", modelMaxSyncPasses)
	}
}

func (p *historyPlay) syncUntilQuiet() bool {
	p.t.Helper()

	for range modelMaxSyncPasses {
		if p.syncOnce() {
			return true
		}
		if p.idle >= historyIdleSyncs && p.nameClash() != "" {
			return false
		}
	}

	return false
}

// nameClash is the first OneDrive path whose name OneDrive takes for that of
// another entry here, or empty.
func (p *historyPlay) nameClash() string {
	p.t.Helper()

	local, remote := harnessLocalTree(p.t, p.sync.syncRoot), p.sync.remote.tree()
	for _, there := range slices.Sorted(maps.Keys(remote)) {
		for here := range local {
			if here != there && namekey.OfPath(here) == namekey.OfPath(there) {
				return there
			}
		}
	}

	return ""
}

func (p *historyPlay) failf(kind, format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if _, failed := p.result.Failures[kind]; !failed {
		p.result.Failures[kind] = fmt.Sprintf(format, args...)
	}
}

// requireKept fails the history when content it must keep is neither here nor
// in live, OneDrive's tree now. It runs under the remote's lock.
func (p *historyPlay) requireKept(live map[string]string, when string) {
	if !p.started {
		return
	}
	held := map[string]bool{}
	for _, content := range live {
		held[plainHistoryContent(content)] = true
	}
	for _, content := range readTreeContents(p.t, p.sync.syncRoot, false) {
		held[plainHistoryContent(content)] = true
	}
	unsaved := p.saved.Load()
	for _, content := range p.keep {
		if !held[content] && (unsaved == nil || content != *unsaved) {
			p.failf(historyUnsafe, "%s, %q is on neither side", when, content)
		}
	}
}

// plainHistoryContent takes off what largeHistoryContent added.
func plainHistoryContent(content string) string { return strings.TrimRight(content, "\n") }

// historyConflictTime is what a conflict copy's name adds to the original's.
var historyConflictTime = regexp.MustCompile(`\.conflict-\d{8}-\d{6}(-\d+)?`)

// plainHistoryTree is tree as a history spells it.
func plainHistoryTree(tree map[string]string) map[string]string {
	plain := make(map[string]string, len(tree))
	for entry, content := range tree {
		plain[historyConflictTime.ReplaceAllString(entry, ".conflict-*")] = plainHistoryContent(content)
	}

	return plain
}

// check compares what the syncs left with what the history promises.
func (p *historyPlay) check() {
	p.t.Helper()

	local, remote := plainHistoryTree(harnessLocalTree(p.t, p.sync.syncRoot)), plainHistoryTree(p.sync.remote.tree())
	p.result.Tree = remote
	for _, held := range p.h.Holds {
		side, entry, _ := strings.Cut(held, ": ")
		tree := map[string]map[string]string{"here": local, "onedrive": remote}[side]
		for name, content := range syncfixture.SyncHistoryTree(entry) {
			if tree[name] != content {
				p.failf(historyUnsafe, "%s does not hold %s", side, entry)
			}
		}
	}
	if p.h.Unsettled {
		return
	}
	if !assert.ObjectsAreEqual(remote, local) {
		p.failf(historyUnsettled, "the sides differ:\n here     %v\n OneDrive %v", local, remote)
	}
	p.checkContents(remote)
	if want := syncfixture.SyncHistoryTree(p.h.Want); p.h.Want != "" && !assert.ObjectsAreEqual(want, remote) {
		p.failf(historyPlace, "the tree is not the one promised:\n want %v\n got  %v", want, remote)
	}
	for pair := range strings.FieldsSeq(p.h.Same) {
		p.checkItem(pair, true)
	}
	for pair := range strings.FieldsSeq(p.h.Different) {
		p.checkItem(pair, false)
	}
	assertSyncInvariants(p.t, p.sync)
}

// checkContents checks what must survive, what must be gone, and that no
// content is there more often than the history made it.
func (p *historyPlay) checkContents(tree map[string]string) {
	contents := slices.Collect(maps.Values(tree))
	for _, content := range p.keep {
		if !slices.Contains(contents, content) {
			p.failf(historyUnsafe, "%q does not reach both sides: OneDrive holds %v", content, tree)
		}
	}
	for _, gone := range p.h.Gone {
		if _, there := tree[strings.TrimSuffix(gone, "/")]; there && strings.HasSuffix(gone, "/") || slices.Contains(contents, gone) {
			p.failf(historyPlace, "%s was deleted and is back: %v", gone, tree)
		}
	}
	if p.h.Want != "" {
		return
	}
	for entry, content := range tree {
		for other, same := range tree {
			if entry < other && content == same && content != syncfixture.ModelFolderSentinel && !strings.Contains(entry+other, ".conflict-*") {
				p.failf(historyPlace, "%s and %s hold one content: %v", entry, other, tree)
			}
		}
	}
}

func (p *historyPlay) checkItem(pair string, same bool) {
	p.t.Helper()

	from, to, _ := strings.Cut(pair, ">")
	from, to = strings.TrimSuffix(from, "/"), strings.TrimSuffix(to, "/")
	id, known := p.items[from]
	require.True(p.t, known, "%s was never synced", from)
	for entry := range p.sync.remote.tree() { // as plainHistoryTree spells it
		if historyConflictTime.ReplaceAllString(entry, ".conflict-*") == to {
			to = entry
		}
	}
	item, there := p.sync.remote.itemAt(to)
	if !there {
		p.failf(historyItem, "nothing is at %s", to)
	} else if (item.ID == id) != same {
		p.failf(historyItem, "%s is the item that was %s: %t, not %t", to, from, !same, same)
	}
}
