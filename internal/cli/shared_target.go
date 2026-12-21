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

type sharedTarget struct {
	Ref           sharedref.Ref
	OriginalInput string
}

func (t sharedTarget) Selector() string {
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

		if cc.Flags.Account != "" && cc.Flags.Account != ref.AccountEmail {
			return nil, false, fmt.Errorf("--account %q does not match shared target account %q", cc.Flags.Account, ref.AccountEmail)
		}

		cc.Logger.Debug("shared target read from its selector", "account", ref.AccountEmail,
			"remote_drive_id", ref.RemoteDriveID, "remote_item_id", ref.RemoteItemID)

		return &sharedTarget{
			Ref:           ref,
			OriginalInput: input,
		}, true, nil
	}

	accountEmail, err := resolveRawShareAccountEmail(cc.Flags.Account)
	if err != nil {
		return nil, false, err
	}

	client, accountEmail, err := cc.sharedBootstrapMetaClient(ctx, accountEmail)
	if err != nil {
		return nil, false, err
	}

	item, err := client.ResolveShareURL(ctx, input)
	if err != nil {
		return nil, false, fmt.Errorf("resolving share URL: %w", err)
	}

	cc.Logger.Debug("shared target resolved from a sharing link", "account", accountEmail,
		"account_from_flag", cc.Flags.Account != "",
		"remote_drive_id", item.RemoteDriveID, "remote_item_id", item.RemoteItemID)

	return &sharedTarget{
		Ref: sharedref.Ref{
			AccountEmail:  accountEmail,
			RemoteDriveID: item.RemoteDriveID,
			RemoteItemID:  item.RemoteItemID,
		},
		OriginalInput: input,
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

func resolveRawShareAccountEmail(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}

	emails, err := config.AuthenticatedAccountEmails(config.DefaultDataDir())
	if err != nil {
		return "", fmt.Errorf("loading catalog: %w", err)
	}

	switch len(emails) {
	case 0:
		return "", errors.New("no authenticated accounts found — run 'onedrive-go login' first")
	case 1:
		return emails[0], nil
	default:
		return "", errors.New("multiple authenticated accounts found — use --account with the share URL")
	}
}

func (cc *CLIContext) sharedBootstrapMetaClient(
	ctx context.Context,
	accountEmail string,
) (*graph.Client, string, error) {
	accountCID, err := config.LoadAccountCanonicalIDByEmail(config.DefaultDataDir(), accountEmail)
	if err != nil {
		return nil, "", fmt.Errorf("loading catalog: %w", err)
	}
	result, err := cc.probeAccountIdentity(ctx, accountCID, "shared-account")
	if err != nil {
		return nil, "", fmt.Errorf("probe account identity: %w", err)
	}

	accountCID = remapCanonicalIDWithResult(accountCID, &result)
	tokenPath := config.DriveTokenPath(accountCID)
	if tokenPath == "" {
		return nil, "", fmt.Errorf("cannot determine token path for account %q", accountCID)
	}

	// The same runtime token source the identity probe above used, unless the
	// probe moved the sign-in file to a renamed account's path.
	client, err := cc.runtime().BootstrapClient(tokenPath)
	if err != nil {
		return nil, "", fmt.Errorf("load sign-in for shared target: %w", err)
	}

	recorder := newAuthProofRecorder(cc.Logger)
	attachAccountAuthProof(client, recorder, accountCID, "shared-bootstrap")

	return client, accountCID.Email(), nil
}

func (cc *CLIContext) sharedTargetClients(ctx context.Context, ref sharedref.Ref) (*driveops.AccountClients, error) {
	accountCID, err := config.LoadAccountCanonicalIDByEmail(config.DefaultDataDir(), ref.AccountEmail)
	if err != nil {
		return nil, fmt.Errorf("loading catalog: %w", err)
	}
	result, err := cc.probeAccountIdentity(ctx, accountCID, "shared-account")
	if err != nil {
		return nil, fmt.Errorf("probe account identity: %w", err)
	}

	accountCID = remapCanonicalIDWithResult(accountCID, &result)

	clients, err := cc.runtime().SharedTargetClients(accountCID, ref.RemoteDriveID, ref.RemoteItemID)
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

	clients, err := cc.sharedTargetClients(ctx, cc.SharedTarget.Ref)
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
