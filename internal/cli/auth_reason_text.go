package cli

import "github.com/tonimelisma/onedrive-go/internal/authstate"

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

// authHealth is an account's sign-in state as status and drive list report
// it: ready, or the reason it needs a sign-in and what to do.
type authHealth struct {
	State  string
	Reason authstate.Reason
	Action string
}

func readyAuthHealth() authHealth {
	return authHealth{State: authStateReady}
}

// requiredAuthHealth is the health of an account that needs a sign-in for
// reason; a reason no text knows gives the zero health.
func requiredAuthHealth(reason authstate.Reason) authHealth {
	text := authReasonTextFor(reason)
	if text.Title == "" {
		return authHealth{}
	}

	return authHealth{
		State:  authStateRequired,
		Reason: reason,
		Action: text.Action,
	}
}

// authReasonTextFor words reason; the zero text means it is not one of them.
func authReasonTextFor(reason authstate.Reason) authReasonText {
	switch reason {
	case authstate.ReasonMissingLogin:
		return authReasonText{
			Title:  "Authentication required",
			Reason: "No saved login was found for this account.",
			Action: "Run 'onedrive-go login' to sign in.",
		}
	case authstate.ReasonInvalidSavedLogin:
		return authReasonText{
			Title:  "Authentication required",
			Reason: "The saved login for this account is invalid or unreadable.",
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
		return authReasonText{
			Title:  "Authentication required",
			Reason: "OneDrive rejected the saved login for this account.",
			Action: "Run 'onedrive-go status' to re-check access, or 'onedrive-go login' to sign in again.",
		}
	default:
		return authReasonText{}
	}
}
