package cli

import (
	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The sign-in states of an account.
const (
	authStateReady    = "ready"
	authStateRequired = "authentication_required"
)

// authReasonText is what a person reads about a sign-in reason.
type authReasonText struct {
	Title  string
	Reason string
	Action string
}

// authStateOf is the state drive list prints beside a sign-in reason, which is
// empty for an account that needs no sign-in.
func authStateOf(reason authstate.Reason) string {
	if reason == "" {
		return authStateReady
	}

	return authStateRequired
}

// authReasonTextFor words reason. A reason this version does not know is a
// saved login it cannot use.
func authReasonTextFor(reason authstate.Reason) authReasonText {
	switch reason {
	case authstate.ReasonMissingLogin:
		return authReasonText{
			Title:  "Authentication required",
			Reason: "No saved login was found for this account.",
			Action: "Run 'onedrive-go login' to sign in.",
		}
	case authstate.ReasonSavedLoginExpired:
		return authReasonText{
			Title:  "Authentication required",
			Reason: "Microsoft no longer accepts the saved login for this account (it expired or was revoked).",
			Action: "Run 'onedrive-go login' to sign in again.",
		}
	case authstate.ReasonSavedLoginUnreadable:
		return authReasonText{
			Title:  "Saved login cannot be read",
			Reason: "The saved login for this account could not be read from the data directory.",
			Action: "Check that the data directory is readable, then run 'onedrive-go status' again.",
		}
	case authstate.ReasonSyncAuthRejected:
		// Sync found it, and status says the same where it lists sync's conditions.
		rejected := describeStatusCondition(syncdomain.ConditionAuthenticationRequired)
		return authReasonText{Title: "Authentication required", Reason: rejected.Reason, Action: rejected.Action}
	case authstate.ReasonInvalidSavedLogin:
	}

	return authReasonText{
		Title:  "Authentication required",
		Reason: "The saved login for this account is invalid or unreadable.",
		Action: "Run 'onedrive-go login' to sign in.",
	}
}
