package retry

import "time"

// Canonical retry constants. Kept local to this package so callers consume the
// fully shaped Policy values rather than piecing them together themselves.
const (
	transportAttempts         = 6
	deltaPageAttempts         = 4
	deltaPageBaseDelay        = 2 * time.Second
	deltaPageMaxDelay         = 8 * time.Second
	driveDiscoveryAttempts    = 5
	rootChildrenAttempts      = 3
	downloadMetadataAttempts  = 6
	visibilityAttempts        = 10
	freshParentAttempts       = 9
	infiniteAttempts          = 0
	standardMultiplier        = 2.0
	standardJitter            = 0.25
	noJitter                  = 0.0
	defaultBaseDelay          = 1 * time.Second
	rootChildrenBaseDelay     = 250 * time.Millisecond
	rootChildrenMaxDelay      = 1 * time.Second
	downloadMetadataBaseDelay = 250 * time.Millisecond
	downloadMetadataMaxDelay  = 4 * time.Second
	visibilityBaseDelay       = 250 * time.Millisecond
	visibilityMaxDelay        = 32 * time.Second
	freshParentBaseDelay      = 250 * time.Millisecond
	freshParentMaxDelay       = 8 * time.Second
	transportMaxDelay         = 60 * time.Second
	watchLocalMaxDelay        = 30 * time.Second
	watchRemoteBaseDelay      = 5 * time.Second
	watchRemoteMaxDelay       = 5 * time.Minute
	fullRefreshBaseDelay      = 1 * time.Minute
	fullRefreshMaxDelay       = 1 * time.Hour
)

// DeltaPagePolicy is the bounded retry for one page of the change list when
// OneDrive answers it with a 5xx, a 429 or a dropped connection: four
// attempts over about fourteen seconds, so a transient server fault does
// not fail a one-shot run or restart a multi-page enumeration (R-2.15.5).
func DeltaPagePolicy() Policy {
	return Policy{
		MaxAttempts: deltaPageAttempts,
		Base:        deltaPageBaseDelay,
		Max:         deltaPageMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// TransportPolicy is the HTTP transport retry policy used by RetryTransport.
// 6 total attempts (the first plus 5 retries), 1s base, 60s max, 2x
// multiplier, ±25% jitter.
func TransportPolicy() Policy {
	return Policy{
		MaxAttempts: transportAttempts,
		Base:        defaultBaseDelay,
		Max:         transportMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      standardJitter,
	}
}

// DriveDiscoveryPolicy is the transient-403 retry policy for drive
// enumeration. 5 attempts, same backoff curve as Transport.
func DriveDiscoveryPolicy() Policy {
	return Policy{
		MaxAttempts: driveDiscoveryAttempts,
		Base:        defaultBaseDelay,
		Max:         transportMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      standardJitter,
	}
}

// RootChildrenPolicy is the quick-retry policy for the documented transient
// 404 misfire on GET /drives/{id}/items/root/children. It is short because root
// listing is a hot path for both CLI commands and sync observation, and because
// VisibilityPolicy's wait lists the root again on each of its attempts, so
// the two budgets multiply.
func RootChildrenPolicy() Policy {
	return Policy{
		MaxAttempts: rootChildrenAttempts,
		Base:        rootChildrenBaseDelay,
		Max:         rootChildrenMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// DownloadMetadataPolicy is the quick-retry policy for transient item-not-found
// misfires when download flows fetch item metadata by ID to obtain the
// pre-authenticated download URL. It stays short because ordinary file downloads
// should not block indefinitely, but live Graph evidence shows newly path-visible
// files can take several seconds before item-ID metadata lookup becomes readable.
func DownloadMetadataPolicy() Policy {
	return Policy{
		MaxAttempts: downloadMetadataAttempts,
		Base:        downloadMetadataBaseDelay,
		Max:         downloadMetadataMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// FreshParentPolicy is the retry of a write into a folder OneDrive answers is not
// there, or has just changed: the create of a new file or folder and the start of a server-side copy.
// The folder may have been made a moment ago, or it may really be gone, and the
// client does not know which, so the budget is the longest a new folder has taken
// in the live tests, about 32 s, and not VisibilityPolicy's. A permission denial
// is a 403 and is not retried.
func FreshParentPolicy() Policy {
	return Policy{
		MaxAttempts: freshParentAttempts,
		Base:        freshParentBaseDelay,
		Max:         freshParentMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// VisibilityPolicy is the one wait for OneDrive to show a change it has
// accepted: the changed path, a deleted item gone from it, the folder a create
// named no item for, and the time set on a file just uploaded. The folder a put
// goes into waits by it too, since a command before this one may have made it.
// The wait is as long as OneDrive has been seen to take, over a minute and a
// half.
// It has no jitter: callers use it as a user-facing readiness gate.
func VisibilityPolicy() Policy {
	return Policy{
		MaxAttempts: visibilityAttempts,
		Base:        visibilityBaseDelay,
		Max:         visibilityMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// WatchLocalPolicy is the local observer error backoff policy
// (observer_local.go). Infinite attempts (watch loop), 1s base, 30s max,
// 2x multiplier, no jitter.
func WatchLocalPolicy() Policy {
	return Policy{
		MaxAttempts: infiniteAttempts,
		Base:        defaultBaseDelay,
		Max:         watchLocalMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// ReconcilePolicy is the single retry curve for all sync retry work.
// retry_work rows keep retry attempts infinite until the
// failure succeeds or becomes actionable. Curve: 1s, 2s, 4s, 8s, 16s, 32s,
// 64s, 128s, 256s, 512s, 1024s, 2048s, 3600s cap.
func ReconcilePolicy() Policy {
	return Policy{
		MaxAttempts: infiniteAttempts,
		Base:        defaultBaseDelay,
		Max:         time.Hour,
		Multiplier:  standardMultiplier,
		Jitter:      standardJitter,
	}
}

// WatchRemotePolicy is the remote observer error backoff policy
// (observer_remote.go). Infinite attempts, 5s base, dynamic max (poll
// interval), 2x multiplier, no jitter. The actual max is set dynamically via
// Backoff.SetMaxOverride().
func WatchRemotePolicy() Policy {
	return Policy{
		MaxAttempts: infiniteAttempts,
		Base:        watchRemoteBaseDelay,
		Max:         watchRemoteMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// FullRefreshPolicy is the watch's backoff between tries of a full check of
// OneDrive that failed (engine_watch_maintenance.go). Infinite attempts, 1m
// base, 1h max, 2x multiplier, no jitter: the check lists the whole drive, so
// its retries are far apart, and it is due only once a day.
func FullRefreshPolicy() Policy {
	return Policy{
		MaxAttempts: infiniteAttempts,
		Base:        fullRefreshBaseDelay,
		Max:         fullRefreshMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}
