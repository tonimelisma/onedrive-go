package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sort"
	"sync"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
)

type accountAuthRequirement struct {
	// Account is what merges the reports of one account; Email is its label.
	Account     driveid.CanonicalID `json:"-"`
	Email       string              `json:"email"`
	DisplayName string              `json:"display_name,omitempty"`
	DriveType   string              `json:"drive_type,omitempty"`
	Reason      authstate.Reason    `json:"reason"`
	Action      string              `json:"action,omitempty"`
	StateDBs    int                 `json:"state_dbs,omitempty"`
}

// authProofRecorder ends an account's sign-in requirement once a request made
// with its saved login succeeded, naming the account by the owner of the token
// the request used.
type authProofRecorder struct {
	logger  *slog.Logger
	mu      sync.Mutex // guards cleared so one successful proof clears scopes once per account
	cleared map[driveid.CanonicalID]bool
}

func newAuthProofRecorder(logger *slog.Logger) *authProofRecorder {
	return &authProofRecorder{
		logger:  logger,
		cleared: make(map[driveid.CanonicalID]bool),
	}
}

func (r *authProofRecorder) Hook(account driveid.CanonicalID, proofSource string) func(context.Context) {
	return func(ctx context.Context) {
		r.recordSuccess(ctx, account, proofSource)
	}
}

func (r *authProofRecorder) recordSuccess(ctx context.Context, account driveid.CanonicalID, proofSource string) {
	if account.IsZero() {
		return
	}

	r.mu.Lock()
	if r.cleared[account] {
		r.mu.Unlock()
		return
	}
	r.cleared[account] = true
	r.mu.Unlock()

	if err := clearAccountAuthRequirement(ctx, account, config.AuthClearSourceCLIProof, r.logger); err != nil {
		// Best-effort upkeep: the command itself succeeded.
		r.logger.Debug("could not clear a sign-in requirement a request disproved",
			"account", account.String(),
			"proof_source", proofSource,
			"error", err,
		)
	}
}

// attachAccountAuthProof makes every authenticated success of client a proof
// for account, the owner of the token client signs in with.
func attachAccountAuthProof(client *graph.Client, recorder *authProofRecorder, account driveid.CanonicalID, proofSource string) {
	if client == nil || recorder == nil || account.IsZero() {
		return
	}

	client.SetAuthenticatedSuccessHook(recorder.Hook(account, proofSource))
}

// attachDriveAuthProof is attachAccountAuthProof for both clients of a drive
// session, whose token account owns.
func attachDriveAuthProof(session interface {
	SetAuthenticatedSuccessHooks(func(context.Context))
}, recorder *authProofRecorder, account driveid.CanonicalID, proofSource string,
) {
	if session == nil || account.IsZero() {
		return
	}

	session.SetAuthenticatedSuccessHooks(recorder.Hook(account, proofSource))
}

// inspectSavedLogin says what is wrong with the saved login of account, ""
// when its file can be used.
func inspectSavedLogin(account driveid.CanonicalID, logger *slog.Logger) authstate.Reason {
	tokenPath := config.DriveTokenPath(account)
	answer := func(reason authstate.Reason, err error) authstate.Reason {
		logger.Debug("saved login checked",
			"account", account.String(), "path", tokenPath, "reason", string(reason), "error", err)

		return reason
	}
	if tokenPath == "" {
		return answer(authstate.ReasonMissingLogin, nil)
	}
	exists, err := managedPathExists(tokenPath)
	if err != nil {
		// Not "missing login": a sign-in would write to the same unreadable
		// place, so the user is told to look at the directory instead.
		logger.Warn("cannot check whether this account has a saved login",
			"account", account.String(), "path", tokenPath, "error", err)

		return authstate.ReasonSavedLoginUnreadable
	}
	if !exists {
		return answer(authstate.ReasonMissingLogin, nil)
	}

	// Only check the file: the command loads the token for real later, and
	// that load is the one that logs "loaded saved token".
	err = graph.CheckSavedLogin(tokenPath)
	if err == nil {
		return answer("", nil)
	}

	return answer(signInFailureReason(err), err)
}

// clearAccountAuthRequirement ends the sign-in requirement of account, if
// one stands. It reads the catalog first so a proof that
// finds nothing to end writes nothing.
func clearAccountAuthRequirement(
	ctx context.Context,
	account driveid.CanonicalID,
	source config.AuthClearSource,
	logger *slog.Logger,
) error {
	if account.IsZero() {
		return nil
	}

	required, err := config.LoadHasPersistedAccountAuthRequirement(config.DefaultDataDir(), account)
	if err != nil {
		return fmt.Errorf("loading catalog: %w", err)
	}
	if !required {
		return nil
	}

	if err := config.ClearAccountAuthRequirement(ctx, config.DefaultDataDir(), account); err != nil {
		return fmt.Errorf("clearing auth requirement: %w", err)
	}

	logger.Info("cleared the account's sign-in requirement",
		"account", account.String(),
		"source", source,
	)

	return nil
}

func authRequirement(account *accountView, health authHealth) accountAuthRequirement {
	return accountAuthRequirement{
		Account:     account.AccountCanonicalID,
		Email:       account.Email,
		DisplayName: account.DisplayName,
		DriveType:   account.DriveType,
		Reason:      health.Reason,
		Action:      health.Action,
		StateDBs:    account.StateDBCount,
	}
}

// mergeAuthRequirements merges the reports of one account from several
// sources into one entry.
func mergeAuthRequirements(groups ...[]accountAuthRequirement) []accountAuthRequirement {
	merged := make(map[driveid.CanonicalID]accountAuthRequirement)

	for _, group := range groups {
		for i := range group {
			if group[i].Account.IsZero() {
				continue
			}

			key := group[i].Account
			if existing, ok := merged[key]; ok {
				if existing.DisplayName == "" {
					existing.DisplayName = group[i].DisplayName
				}
				if existing.StateDBs == 0 {
					existing.StateDBs = group[i].StateDBs
				}
				if existing.Reason == "" {
					existing.Reason = group[i].Reason
				}
				if existing.Action == "" {
					existing.Action = group[i].Action
				}
				merged[key] = existing
				continue
			}

			merged[key] = group[i]
		}
	}

	result := make([]accountAuthRequirement, 0, len(merged))
	for key := range merged {
		result = append(result, merged[key])
	}

	sortAccountAuthRequirements(result)

	return result
}

func sortAccountAuthRequirements(items []accountAuthRequirement) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Email != items[j].Email {
			return items[i].Email < items[j].Email
		}

		return items[i].Account.String() < items[j].Account.String()
	})
}

func printAccountAuthRequirementsText(w io.Writer, items []accountAuthRequirement) error {
	if len(items) == 0 {
		return nil
	}

	if err := writeln(w, "Authentication required:"); err != nil {
		return err
	}

	for i := range items {
		acct := &items[i]
		nameLabel := acct.Email
		if acct.DisplayName != "" {
			nameLabel = fmt.Sprintf("%s (%s)", acct.DisplayName, acct.Email)
		}

		stateDBLabel := "no state databases"
		if acct.StateDBs > 0 {
			stateDBLabel = humanunit.Count(acct.StateDBs, "state database")
		}

		if err := writef(w, "  %s — %s, %s\n", nameLabel, acct.DriveType, stateDBLabel); err != nil {
			return err
		}
		if reasonText := authReasonTextFor(acct.Reason).Reason; reasonText != "" {
			if err := writef(w, "    %s\n", reasonText); err != nil {
				return err
			}
		}
		if acct.Action != "" {
			if err := writef(w, "    %s\n", acct.Action); err != nil {
				return err
			}
		}
	}

	return nil
}

// signInFailureReason names why a token load or a request failed on the
// saved login: there is none, Microsoft expired or revoked it, OneDrive
// rejected a request made with it, or, for every other error, the login could
// not be used.
func signInFailureReason(err error) authstate.Reason {
	switch {
	case errors.Is(err, graph.ErrNotLoggedIn):
		return authstate.ReasonMissingLogin
	case errors.Is(err, graph.ErrLoginExpired):
		return authstate.ReasonSavedLoginExpired
	case errors.Is(err, graph.ErrUnauthorized):
		return authstate.ReasonSyncAuthRejected
	default:
		return authstate.ReasonInvalidSavedLogin
	}
}

func authErrorMessage(err error) string {
	switch {
	case errors.Is(err, graph.ErrLoginCodeExpired):
		return "Error: the sign-in code expired before sign-in finished. Run 'onedrive-go login' again to get a new code."
	case errors.Is(err, graph.ErrLoginDeclined):
		return "Error: sign-in was canceled or declined. Run 'onedrive-go login' again."
	case errors.Is(err, graph.ErrLoginInteractionRequired):
		return "Authentication required: Microsoft requires you to sign in again (multi-factor authentication or a " +
			"sign-in policy asks for it). Run 'onedrive-go login'."
	case errors.Is(err, graph.ErrLoginAppNotAllowed):
		return "Error: this account or its organization has not allowed onedrive-go to access OneDrive. " +
			"Ask your administrator to approve the app, or sign in with a different account."
	case errors.Is(err, graph.ErrLoginConsumerNotEnabled):
		return "Error: this app registration accepts only work or school accounts, not personal Microsoft accounts. " +
			"Sign in with a work or school account, or use an app registration that allows personal accounts."
	case errors.Is(err, graph.ErrNotLoggedIn), errors.Is(err, graph.ErrUnauthorized):
		presentation := authReasonTextFor(signInFailureReason(err))

		return presentation.Title + ": " + presentation.Reason + " " + presentation.Action
	default:
		return ""
	}
}
