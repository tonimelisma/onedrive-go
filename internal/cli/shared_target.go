package cli

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/graph"
	"github.com/tonimelisma/onedrive-go/internal/sharedref"
)

// sharedTarget is a shared item named on the command line, and the signed-in
// account it is reached with. A selector names that account by its email only,
// which two accounts can share, so the account is settled once, when the
// target is read, and never looked up by its email again.
type sharedTarget struct {
	Ref     sharedref.Ref
	Account driveid.CanonicalID
}

func (t *sharedTarget) Selector() string {
	return t.Ref.String()
}

func resolveSharedTargetBootstrap(
	ctx context.Context,
	cmd *cobra.Command,
	args []string,
	cc *CLIContext,
) (*sharedTarget, bool, error) {
	input, ok := sharedTargetInput(cmd, args)
	if !ok {
		return nil, false, nil
	}

	if strings.HasPrefix(input, sharedref.Prefix) {
		ref, err := sharedref.Parse(input)
		if err != nil {
			return nil, false, fmt.Errorf("parse shared target selector: %w", err)
		}

		account, err := sharedItemAccount(cc.Flags.Account, ref.AccountEmail)
		if err != nil {
			return nil, false, err
		}

		cc.Logger.Debug("shared target read from its selector", "account", account.String(),
			"remote_drive_id", ref.RemoteDriveID, "remote_item_id", ref.RemoteItemID)

		return &sharedTarget{
			Ref:     ref,
			Account: account,
		}, true, nil
	}

	account, err := sharedLinkAccount(cc.Flags.Account)
	if err != nil {
		return nil, false, err
	}

	client, account, err := cc.sharedBootstrapMetaClient(ctx, account)
	if err != nil {
		return nil, false, err
	}

	item, err := client.ResolveShareURL(ctx, input)
	if err != nil {
		return nil, false, fmt.Errorf("resolving share URL: %w", err)
	}

	cc.Logger.Debug("shared target resolved from a sharing link", "account", account.String(),
		"account_from_flag", cc.Flags.Account != "",
		"remote_drive_id", item.RemoteDriveID, "remote_item_id", item.RemoteItemID)

	return &sharedTarget{
		Ref: sharedref.Ref{
			AccountEmail:  account.Email(),
			RemoteDriveID: item.RemoteDriveID,
			RemoteItemID:  item.RemoteItemID,
		},
		Account: account,
	}, true, nil
}

func sharedTargetInput(cmd *cobra.Command, args []string) (string, bool) {
	const driveCommandName = "drive"

	switch cmd.Name() {
	case "stat":
		if len(args) == 1 && isSharedTargetInput(args[0]) {
			return args[0], true
		}
	case "get":
		if len(args) >= 1 && isSharedTargetInput(args[0]) {
			return args[0], true
		}
	case "put":
		if len(args) >= 2 && isSharedTargetInput(args[1]) {
			return args[1], true
		}
	case "add":
		if parent := cmd.Parent(); parent != nil && parent.Name() == driveCommandName &&
			len(args) == 1 && isSharedTargetInput(args[0]) {
			return args[0], true
		}
	}

	return "", false
}

func isSharedTargetInput(raw string) bool {
	if strings.HasPrefix(raw, sharedref.Prefix) {
		return true
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}

	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// sharedItemAction completes "name the account to ..." when an email belongs
// to two accounts.
const sharedItemAction = "open the shared item with"

// sharedItemAccount is the account at email that a shared item is reached
// with: the one selector (--account) names, which must have that email, or
// else the only one there.
func sharedItemAccount(selector, email string) (driveid.CanonicalID, error) {
	named := selector != ""
	if !named {
		selector = email
	}
	account, err := signedInAccount(selector)
	if err != nil {
		return driveid.CanonicalID{}, err
	}
	if named && account.Email() != email {
		return driveid.CanonicalID{}, fmt.Errorf("--account %q does not match shared target account %q", selector, email)
	}

	return account, nil
}

// sharedLinkAccount is the account a sharing link is opened with: the one
// selector (--account) names, or else the only one signed in.
func sharedLinkAccount(selector string) (driveid.CanonicalID, error) {
	if selector != "" {
		return signedInAccount(selector)
	}

	accounts, err := config.AuthenticatedAccounts(config.DefaultDataDir())
	if err != nil {
		return driveid.CanonicalID{}, fmt.Errorf("loading catalog: %w", err)
	}

	switch len(accounts) {
	case 0:
		return driveid.CanonicalID{}, errors.New("no authenticated accounts found — run 'onedrive-go login' first")
	case 1:
		return accounts[0], nil
	default:
		return driveid.CanonicalID{}, errors.New("multiple authenticated accounts found — use --account with the share URL")
	}
}

// signedInAccount is the known account selector names (resolveAccountSelector).
func signedInAccount(selector string) (driveid.CanonicalID, error) {
	stored, err := config.LoadCatalog()
	if err != nil {
		return driveid.CanonicalID{}, fmt.Errorf("loading catalog: %w", err)
	}
	target, err := resolveAccountSelector(stored, selector, sharedItemAction)
	if err != nil {
		return driveid.CanonicalID{}, err
	}
	if target.Account.IsZero() {
		return driveid.CanonicalID{}, fmt.Errorf("no account %s is signed in — run 'onedrive-go login' first", selector)
	}

	return target.Account, nil
}

func (cc *CLIContext) sharedBootstrapMetaClient(
	ctx context.Context,
	accountCID driveid.CanonicalID,
) (*graph.Client, driveid.CanonicalID, error) {
	result, err := cc.probeAccountIdentity(ctx, accountCID, "shared-account")
	if err != nil {
		return nil, driveid.CanonicalID{}, fmt.Errorf("probe account identity: %w", err)
	}

	accountCID = remapCanonicalIDWithResult(accountCID, &result)
	tokenPath := config.DriveTokenPath(accountCID)
	if tokenPath == "" {
		return nil, driveid.CanonicalID{}, fmt.Errorf("cannot determine token path for account %q", accountCID)
	}

	// The same runtime token source the identity probe above used, unless the
	// probe moved the sign-in file to a renamed account's path.
	client, err := cc.runtime().BootstrapClient(tokenPath)
	if err != nil {
		return nil, driveid.CanonicalID{}, fmt.Errorf("load sign-in for shared target: %w", err)
	}

	recorder := newAuthProofRecorder(cc.Logger)
	attachAccountAuthProof(client, recorder, accountCID, "shared-bootstrap")

	return client, accountCID, nil
}

func (cc *CLIContext) sharedTargetClients(ctx context.Context, target *sharedTarget) (*driveops.AccountClients, error) {
	result, err := cc.probeAccountIdentity(ctx, target.Account, "shared-account")
	if err != nil {
		return nil, fmt.Errorf("probe account identity: %w", err)
	}

	accountCID := remapCanonicalIDWithResult(target.Account, &result)

	clients, err := cc.runtime().SharedTargetClients(accountCID, target.Ref.RemoteDriveID, target.Ref.RemoteItemID)
	if err != nil {
		return nil, fmt.Errorf("create account clients: %w", err)
	}

	recorder := newAuthProofRecorder(cc.Logger)
	attachAccountAuthProof(clients.Meta, recorder, accountCID, "shared-meta")
	attachAccountAuthProof(clients.Transfer, recorder, accountCID, "shared-transfer")

	return clients, nil
}

func (cc *CLIContext) resolveSharedItem(ctx context.Context) (*graph.Item, *driveops.AccountClients, error) {
	if cc.SharedTarget == nil {
		return nil, nil, errors.New("BUG: shared target not resolved")
	}

	clients, err := cc.sharedTargetClients(ctx, cc.SharedTarget)
	if err != nil {
		return nil, nil, err
	}

	item, err := clients.Meta.GetItem(ctx, driveid.New(cc.SharedTarget.Ref.RemoteDriveID), cc.SharedTarget.Ref.RemoteItemID)
	if err != nil {
		return nil, nil, fmt.Errorf("loading shared item: %w", err)
	}

	if item.RemoteDriveID == "" {
		item.RemoteDriveID = cc.SharedTarget.Ref.RemoteDriveID
	}
	if item.RemoteItemID == "" {
		item.RemoteItemID = cc.SharedTarget.Ref.RemoteItemID
	}

	return item, clients, nil
}
