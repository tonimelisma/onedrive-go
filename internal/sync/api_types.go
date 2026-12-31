package sync

import (
	"log/slog"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/perf"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncshortcut"
	"github.com/tonimelisma/onedrive-go/internal/synctree"
)

type (
	RunOptions struct {
		DryRun        bool
		FullReconcile bool // when true, lists everything OneDrive has instead of what changed
		// ConfirmDeletes releases the deletes the delete-safety hold
		// recorded before this pass (`sync --confirm-deletes`); deletes that
		// appeared since are judged by the hold again.
		ConfirmDeletes bool
		// ReleaseLocalTree makes the run a removed shared folder's final
		// drain: its passes create nothing new locally (a remote item with
		// no synced row and no local entry is not downloaded), and once they leave the local tree free,
		// the run takes the tree out of the sync folder by the local delete
		// rule and reports what stays (engine_shortcut_release.go, R-2.4.8).
		ReleaseLocalTree bool
	}
	WatchOptions struct {
		PollInterval time.Duration // remote delta polling interval, at least syncdomain.MinPollInterval
		Debounce     time.Duration // local/remote observation debounce window before replanning (0 -> 5s)
	}
	// Report is what one RunOnce did, over all its passes (withPass). The
	// counts of work done add up over the passes: what was done by kind,
	// Succeeded, Failed, Superseded and Errors. The rest is the state the
	// last pass ended in: DeferredByMode, the held deletes, LeftForNextSync,
	// LastPassFailed, LastPassKeptForRetry, LastPassAwaitingUser, the counts
	// read from the store after it (UnsyncedIssues, InterruptedRemovals), and
	// what a release of the local tree kept after it (KeptNotOnOneDrive,
	// KeptNotUploaded, KeptNotWritable, KeptNotRemoved). What the run left
	// (LeftWork) and whether its local tree may be removed (LocalTreeHolds)
	// are read from that state alone.
	Report struct {
		Mode     syncdomain.SyncMode
		DryRun   bool
		Duration time.Duration

		FolderCreates  int
		Moves          int
		Downloads      int
		Uploads        int
		LocalDeletes   int
		RemoteDeletes  int
		ConflictCopies int
		DeferredByMode syncdomain.DeferredCounts
		// HeldLocalDeletes and HeldRemoteDeletes count the deletes the
		// delete-safety hold kept for confirmation, by the side they would
		// remove content from.
		HeldLocalDeletes  int
		HeldRemoteDeletes int
		// LeftForNextSync is the items with work the last pass neither
		// completed nor failed (steps a throttle scope took back and holds
		// for a trial after the pass ended, or parked retry work), plus one
		// when the last look left something open (lookGaps). The
		// summary counts it with the retryable failures as "will be retried".
		LeftForNextSync int
		// Superseded counts steps the pass gave up on because the truth
		// they were planned against changed under them (an ETag refused by
		// a 412, an item gone from where the plan put it); each is replanned
		// by the next pass, which a one-shot run makes itself (R-2.1.7).
		Superseded int
		// UnsyncedIssues is how many observation issues of a type that leaves
		// a file unsynced the store holds after a live run, read from the
		// snapshot `status` reads (R-6.6.28). They are the work left that no
		// step counts: every retry row a live pass leaves belongs to a
		// step of that pass's plan, which the pass counts as failed or left.
		// A dry run leaves it zero: it attempted nothing.
		UnsyncedIssues int
		// SharedFoldersHeldUp is how many of the drive's shared folders are kept from
		// their place, or from syncing, by something the user did not ask for
		// (ShortcutRootRecord.LeavesWork). `status` says what. Read with UnsyncedIssues.
		SharedFoldersHeldUp int
		// InterruptedRemovals is how many files the store reports sync set
		// aside while removing them and never moved out
		// (local_interrupted_removal): the user's content under an internal
		// name, which sync neither syncs nor deletes. It keeps no file
		// unsynced, so it is not work left, but it keeps the local tree from
		// being removed (LocalTreeHolds). Read with UnsyncedIssues.
		InterruptedRemovals int
		// KeptNotOnOneDrive is what the release of the local tree
		// (RunOptions.ReleaseLocalTree) found in the tree that sync
		// does not sync (a symbolic link, a special file, an entry the
		// content filter hides or a name sync reserves) and so kept,
		// KeptNotUploaded the new or changed files it kept because the shared
		// folder can no longer be read, KeptNotWritable the synced folders it
		// removed nothing from because they cannot be written to (their
		// permissions, or a read-only filesystem), and KeptNotRemoved the
		// synced entries its local delete could not
		// delete (an immutable file). Each keeps
		// the tree (LocalTreeHolds), and KeptNotUploaded is also work the run
		// left (LeftWork).
		KeptNotOnOneDrive KeptEntries
		KeptNotUploaded   KeptEntries
		KeptNotWritable   KeptEntries
		KeptNotRemoved    KeptEntries
		// NotPreviewed is what a dry run cannot say what becomes of.
		NotPreviewed []NotPreviewed

		Succeeded int
		// Failed is every failed step of every pass. What the run left is
		// counted from the last pass instead (LastPassFailed).
		Failed int
		// LastPassFailed is the steps whose last try in the run's last pass failed,
		// LastPassKeptForRetry the part of them the engine keeps as retry work
		// it runs again by itself (a transient failure, or one a scope holds
		// until its trial), and LastPassAwaitingUser the part a condition only
		// the user can clear refused, which `status` lists under that
		// condition (R-2.10.71).
		LastPassFailed       int
		LastPassKeptForRetry int
		LastPassAwaitingUser int
		Errors               []error
	}

	// NotPreviewed is one thing of which a dry run does not say all that a sync does: what is
	// at Path, a shared folder or an item whose change waits, or, with no Path, all that the
	// engine syncs. Why is for the user, in the words of status.
	NotPreviewed struct {
		Path string
		Why  string
	}
)

// engineInputs is everything newEngine needs to build one mount's engine.
type engineInputs struct {
	MountID                  string
	DBPath                   string
	SyncRoot                 string
	DataDir                  string
	DriveID                  driveid.ID
	DriveType                string
	AccountEmail             string
	AccountCanonicalID       driveid.CanonicalID
	RemoteRootItemID         string
	RemoteRootDeltaCapable   bool
	ExpectedSyncRootIdentity *synctree.RootIdentity
	// OtherSharedFolders is the folders of the shared folders beside the one this
	// engine syncs, which it leaves alone where it meets one.
	OtherSharedFolders    []synctree.RootIdentity
	Fetcher               DeltaFetcher
	SocketIOFetcher       SocketIOEndpointFetcher
	Items                 ItemClient
	Downloads             driveops.Downloader
	Uploads               driveops.Uploader
	DriveVerifier         DriveVerifier
	FolderDelta           FolderDeltaFetcher
	RecursiveLister       RecursiveLister
	PermChecker           PermissionChecker
	Logger                *slog.Logger
	ContentFilter         syncdomain.ContentFilterConfig
	LocalRules            syncdomain.LocalObservationRules
	ShortcutNamespaceID   string
	ShortcutChildWorkSink syncshortcut.ShortcutChildWorkSink
	EnableWebsocket       bool
	TransferWorkers       int
	CheckWorkers          int
	MinFreeSpace          int64
	PerfCollector         *perf.Collector
	Listeners             Listeners

	// hooks are the engine's test seams; the zero value is production.
	hooks engineHooks
}
