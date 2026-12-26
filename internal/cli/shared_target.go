package cli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strconv"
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

	account, err := sharedLinkAccount(cc.Flags.Account, cc.Logger)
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

// sharedTargetArgAnnotation is the index of the argument of a command that may
// name a shared item, by its ID or a sharing link, in place of a path.
const sharedTargetArgAnnotation = "sharedTargetArg"

// sharedTargetInput is the argument of cmd that names a shared item, if it
// takes one and args has it.
func sharedTargetInput(cmd *cobra.Command, args []string) (string, bool) {
	i, err := strconv.Atoi(cmd.Annotations[sharedTargetArgAnnotation])
	if err != nil || i >= len(args) || !isSharedTargetInput(args[i]) {
		return "", false
	}

	return args[i], true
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
		if named.Account != account {
			return nil, fmt.Errorf("--account %q is not the account of the shared item, %s", selector, account)
		}
	}

	return &sharedTarget{ID: id, Account: account, Email: stored.AccountEmail(account)}, nil
}

// sharedLinkAccount is the account a sharing link is opened with: the one
// selector (--account) names, or else the only one that needs no sign-in. When
// every account needs one it is the only account, whose request then says why.
func sharedLinkAccount(selector string, logger *slog.Logger) (driveid.CanonicalID, error) {
	if selector != "" {
		return signedInAccount(selector)
	}

	stored, err := config.LoadCatalog()
	if err != nil {
		return driveid.CanonicalID{}, fmt.Errorf("loading catalog: %w", err)
	}

	var all, signedIn []driveid.CanonicalID
	for _, key := range stored.SortedAccountKeys() {
		account := stored.Accounts[key]
		cid, hasID := account.ID()
		if !hasID {
			continue
		}
		all = append(all, cid)
		if _, needed := accountSignIn(&account, cid, logger); needed == "" {
			signedIn = append(signedIn, cid)
		}
	}
	accounts := signedIn
	if len(accounts) == 0 {
		accounts = all
	}

	switch len(accounts) {
	case 0:
		return driveid.CanonicalID{}, fmt.Errorf("choose the account of the share link: %w", graph.ErrNotLoggedIn)
	case 1:
		return accounts[0], nil
	default:
		return driveid.CanonicalID{}, errors.New("more than one account could open the sharing link — use --account to choose one")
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

	client, err := cc.runtime().BootstrapClient(config.DriveTokenPath(accountCID))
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
