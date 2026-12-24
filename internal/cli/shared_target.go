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
)

// sharedTargetPrefix starts the ID of a shared item.
const sharedTargetPrefix = driveid.DriveTypeShared + ":"

// sharedTarget is a shared item named on the command line, and the signed-in
// account it is reached with.
type sharedTarget struct {
	// ID is the item's shared:<account>:<drive>:<item> ID, which is also the
	// ID a shared folder has as a drive.
	ID      driveid.CanonicalID
	Account driveid.CanonicalID
	// Email is the account's address, for what the command prints.
	Email string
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

	if strings.HasPrefix(input, sharedTargetPrefix) {
		id, err := driveid.NewCanonicalID(input)
		if err != nil {
			return nil, false, fmt.Errorf("parse shared item ID: %w", err)
		}

		target, err := newSharedTarget(cc.Flags.Account, id)
		if err != nil {
			return nil, false, err
		}

		cc.Logger.Debug("shared target read from its ID", "account", target.Account.String(),
			"remote_drive_id", id.SourceDriveID(), "remote_item_id", id.SourceItemID())

		return target, true, nil
	}

	account, err := sharedLinkAccount(cc.Flags.Account)
	if err != nil {
		return nil, false, err
	}

	client, err := cc.sharedBootstrapMetaClient(ctx, account)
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

	id, err := driveid.ConstructShared(account.AccountID(), item.RemoteDriveID, item.RemoteItemID)
	if err != nil {
		return nil, false, fmt.Errorf("resolving share URL: %w", err)
	}

	target, err := newSharedTarget("", id)
	if err != nil {
		return nil, false, err
	}

	return target, true, nil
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
	if strings.HasPrefix(raw, sharedTargetPrefix) {
		return true
	}

	parsed, err := url.Parse(raw)
	if err != nil {
		return false
	}

	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// sharedItemAction completes "name the account to ..." when an address belongs
// to two accounts.
const sharedItemAction = "open the shared item with"

// newSharedTarget is the shared item id with the signed-in account its ID
// names. selector (--account), when given, must name that account.
func newSharedTarget(selector string, id driveid.CanonicalID) (*sharedTarget, error) {
	stored, err := config.LoadCatalog()
	if err != nil {
		return nil, fmt.Errorf("loading catalog: %w", err)
	}
	account := stored.OwnerOf(id)
	if account.IsZero() {
		return nil, fmt.Errorf("no account %s is signed in — run 'onedrive-go login' first", id.AccountID())
	}
	if selector != "" {
		named, err := resolveAccountSelector(stored, selector, sharedItemAction)
		if err != nil {
			return nil, err
		}
		if !named.Account.Equal(account) {
			return nil, fmt.Errorf("--account %q is not the account of the shared item, %s", selector, account)
		}
	}

	return &sharedTarget{ID: id, Account: account, Email: stored.AccountEmail(account)}, nil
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
) (*graph.Client, error) {
	if _, err := cc.probeAccountIdentity(ctx, accountCID, "shared-account"); err != nil {
		return nil, fmt.Errorf("probe account identity: %w", err)
	}

	tokenPath := config.DriveTokenPath(accountCID)
	if tokenPath == "" {
		return nil, fmt.Errorf("cannot determine token path for account %q", accountCID)
	}

	client, err := cc.runtime().BootstrapClient(tokenPath)
	if err != nil {
		return nil, fmt.Errorf("load sign-in for shared target: %w", err)
	}

	recorder := newAuthProofRecorder(cc.Logger)
	attachAccountAuthProof(client, recorder, accountCID, "shared-bootstrap")

	return client, nil
}

func (cc *CLIContext) sharedTargetClients(ctx context.Context, target *sharedTarget) (*driveops.AccountClients, error) {
	newEmail, err := cc.probeAccountIdentity(ctx, target.Account, "shared-account")
	if err != nil {
		return nil, fmt.Errorf("probe account identity: %w", err)
	}
	if newEmail != "" {
		target.Email = newEmail
	}

	clients, err := cc.runtime().SharedTargetClients(target.Account, target.ID.SourceDriveID(), target.ID.SourceItemID())
	if err != nil {
		return nil, fmt.Errorf("create account clients: %w", err)
	}

	recorder := newAuthProofRecorder(cc.Logger)
	attachAccountAuthProof(clients.Meta, recorder, target.Account, "shared-meta")
	attachAccountAuthProof(clients.Transfer, recorder, target.Account, "shared-transfer")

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

	item, err := clients.Meta.GetItem(ctx, driveid.New(cc.SharedTarget.ID.SourceDriveID()), cc.SharedTarget.ID.SourceItemID())
	if err != nil {
		return nil, nil, fmt.Errorf("loading shared item: %w", err)
	}

	if item.RemoteDriveID == "" {
		item.RemoteDriveID = cc.SharedTarget.ID.SourceDriveID()
	}
	if item.RemoteItemID == "" {
		item.RemoteItemID = cc.SharedTarget.ID.SourceItemID()
	}

	return item, clients, nil
}
