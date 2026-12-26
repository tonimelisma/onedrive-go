package cli

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"sync"

	"github.com/tonimelisma/onedrive-go/internal/authstate"
	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/humanunit"
)

type accountAuthRequirement struct {
	Email       string           `json:"email"`
	DisplayName string           `json:"display_name,omitempty"`
	DriveType   string           `json:"drive_type,omitempty"`
	Reason      authstate.Reason `json:"reason"`
	Action      string           `json:"action,omitempty"`
	StateDBs    int              `json:"state_dbs,omitempty"`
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
	// Only check the file: the command loads the token for real later, and
	// that load is the one that logs "loaded saved token".
	err := graph.CheckSavedLogin(tokenPath)
	if err == nil {
		return answer("", nil)
	}
	reason := savedLoginReason(err)
	if reason == authstate.ReasonSavedLoginUnreadable {
		logger.Warn("cannot read this account's saved login",
			"account", account.String(), "path", tokenPath, "error", err)
	}

	return answer(reason, err)
}

// accountSignIn is why the account cid, whose catalog record is account, needs a
// sign-in, "" when it needs none: something is wrong with its saved login, or a
// request found that Microsoft no longer accepts it and the catalog holds that
// until another proves it wrong. savedLogin is the first of the two alone.
func accountSignIn(
	account *config.CatalogAccount, cid driveid.CanonicalID, logger *slog.Logger,
) (savedLogin, needed authstate.Reason) {
	savedLogin = inspectSavedLogin(cid, logger)

	return savedLogin, cmp.Or(savedLogin, account.AuthRequirementReason)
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

// authRequirement is the sign-in notice of an account whose sign-in is
// required.
func authRequirement(account *accountView) accountAuthRequirement {
	return accountAuthRequirement{
		Email:       account.Email,
		DisplayName: account.DisplayName,
		DriveType:   account.DriveType,
		Reason:      account.SignIn,
		Action:      authReasonTextFor(account.SignIn).Action,
		StateDBs:    account.StateDBCount,
	}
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
		stateDBLabel := "no state databases"
		if acct.StateDBs > 0 {
			stateDBLabel = humanunit.Count(acct.StateDBs, "state database")
		}

		details := acct.DriveType + ", " + stateDBLabel
		what := authReasonTextFor(acct.Reason).Reason
		if err := printAccountNotice(w, acct.DisplayName, acct.Email, details, what, acct.Action); err != nil {
			return err
		}
	}

	return nil
}

// savedLoginReason names why loading a saved login failed with err: one that
// a sign-in does not mend could not be read, and the user is told to look at
// the data directory instead.
func savedLoginReason(err error) authstate.Reason {
	return cmp.Or(graph.SignInReason(err), authstate.ReasonSavedLoginUnreadable)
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
	case isSignInRequired(err):
		presentation := authReasonTextFor(graph.SignInReason(err))

		return presentation.Title + ": " + presentation.Reason + " " + presentation.Action
	default:
		return ""
	}
}
