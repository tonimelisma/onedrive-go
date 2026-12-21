package retry

import "time"

// Canonical retry constants. Kept local to this package so callers consume the
// fully shaped Policy values rather than piecing them together themselves.
const (
	transportAttempts          = 6
	deltaPageAttempts          = 4
	deltaPageBaseDelay         = 2 * time.Second
	deltaPageMaxDelay          = 8 * time.Second
	driveDiscoveryAttempts     = 5
	rootChildrenAttempts       = 3
	downloadMetadataAttempts   = 6
	simpleUploadMtimeAttempts  = 8
	fileCreateAttempts         = 9
	copyDestinationAttempts    = 6
	pathVisibilityAttempts     = 10
	infiniteAttempts           = 0
	standardMultiplier         = 2.0
	standardJitter             = 0.25
	noJitter                   = 0.0
	defaultBaseDelay           = 1 * time.Second
	rootChildrenBaseDelay      = 250 * time.Millisecond
	rootChildrenMaxDelay       = 1 * time.Second
	downloadMetadataBaseDelay  = 250 * time.Millisecond
	downloadMetadataMaxDelay   = 4 * time.Second
	simpleUploadMtimeBaseDelay = 250 * time.Millisecond
	simpleUploadMtimeMaxDelay  = 16 * time.Second
	fileCreateBaseDelay        = 250 * time.Millisecond
	fileCreateMaxDelay         = 8 * time.Second
	copyDestinationBaseDelay   = 250 * time.Millisecond
	copyDestinationMaxDelay    = 4 * time.Second
	pathVisibilityBaseDelay    = 250 * time.Millisecond
	pathVisibilityMaxDelay     = 32 * time.Second
	transportMaxDelay          = 60 * time.Second
	watchLocalMaxDelay         = 30 * time.Second
	watchRemoteBaseDelay       = 5 * time.Second
	watchRemoteMaxDelay        = 5 * time.Minute
	fullRefreshBaseDelay       = 1 * time.Minute
	fullRefreshMaxDelay        = 1 * time.Hour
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
// enumeration (graph/drives.go). 5 attempts, same backoff curve as Transport.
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
// 404 misfire on GET /drives/{id}/items/root/children. It is intentionally
// shorter than drive discovery because root listing is a hot path for both CLI
// commands and sync observation.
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

// SimpleUploadMtimePatchPolicy is the bounded retry policy for transient
// immediate post-simple-upload UpdateFileSystemInfo failures after Graph has
// already accepted the file content. It covers the documented item-not-found
// visibility race and the transient 502/503/504 gateway/service failures we
// have seen on that same finalization edge. It is longer than the other
// item-ID readback policies because freshly created mount-root uploads can lag
// patch visibility for well over ten seconds even after the upload itself
// succeeded.
func SimpleUploadMtimePatchPolicy() Policy {
	return Policy{
		MaxAttempts: simpleUploadMtimeAttempts,
		Base:        simpleUploadMtimeBaseDelay,
		Max:         simpleUploadMtimeMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// FileCreatePolicy is the retry policy for transient item-not-found misfires
// when the create of a new file (POST .../children with the name in the body)
// targets a freshly created parent folder. Every new file goes through that
// create, so the budget covers the whole convergence window live E2E has
// shown after a fresh folder becomes path-visible (about 32 s scheduled),
// while staying bounded for a real missing parent. A permission denial is a
// 403 and is not retried.
func FileCreatePolicy() Policy {
	return Policy{
		MaxAttempts: fileCreateAttempts,
		Base:        fileCreateBaseDelay,
		Max:         fileCreateMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// CopyDestinationPolicy is the quick-retry policy for transient not-found
// misfires when a server-side copy targets a freshly created destination that
// is already visible by path but not yet accepted by Graph's copy verifier.
func CopyDestinationPolicy() Policy {
	return Policy{
		MaxAttempts: copyDestinationAttempts,
		Base:        copyDestinationBaseDelay,
		Max:         copyDestinationMaxDelay,
		Multiplier:  standardMultiplier,
		Jitter:      noJitter,
	}
}

// PathVisibilityPolicy is the bounded post-mutation visibility wait for
// ordinary path reads after Graph has already acknowledged a create, upload, or
// move. The schedule is intentionally deterministic because callers use it as a
// user-facing readiness gate rather than a best-effort background retry.
func PathVisibilityPolicy() Policy {
	return Policy{
		MaxAttempts: pathVisibilityAttempts,
		Base:        pathVisibilityBaseDelay,
		Max:         pathVisibilityMaxDelay,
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
