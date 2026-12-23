// Package authstate names the reasons an account needs a new sign-in, as the
// catalog records them and status prints them.
package authstate

// Reason is why an account needs a sign-in.
type Reason string

const (
	ReasonMissingLogin      Reason = "missing_login"
	ReasonInvalidSavedLogin Reason = "invalid_saved_login"
	ReasonSyncAuthRejected  Reason = "sync_auth_rejected"
	ReasonSavedLoginExpired Reason = "saved_login_expired"
	// ReasonSavedLoginUnreadable means the token file could not be checked
	// or read (permission denied, I/O error): distinct from a missing login,
	// because signing in again would write to the same unreadable place.
	ReasonSavedLoginUnreadable Reason = "saved_login_unreadable"
)
