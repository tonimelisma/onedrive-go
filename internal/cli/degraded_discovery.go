package cli

import (
	"fmt"
	"io"

	"github.com/tonimelisma/onedrive-go/internal/graph"
)

const (
	driveCatalogUnavailableReason    = "drive_catalog_unavailable"
	sharedDiscoveryUnavailableReason = "shared_discovery_unavailable"
	graphMeDrivesEndpoint            = "/me/drives"
)

type accountDegradedNotice struct {
	Email       string `json:"email"`
	DisplayName string `json:"display_name,omitempty"`
	DriveType   string `json:"drive_type,omitempty"`
	Reason      string `json:"reason"`
	Action      string `json:"action,omitempty"`
}

func degradedReasonText(reason string) string {
	switch reason {
	case driveCatalogUnavailableReason:
		return "Couldn't finish loading live drive information for this account."
	case sharedDiscoveryUnavailableReason:
		return "Couldn't finish loading live shared items for this account."
	default:
		return ""
	}
}

func degradedAction(reason string) string {
	switch reason {
	case driveCatalogUnavailableReason:
		return "No action is needed. Try 'onedrive-go status' or " +
			"'onedrive-go drive list' again later. Configured drives and " +
			"commands against known drives may still work."
	case sharedDiscoveryUnavailableReason:
		return "No action is needed. Try 'onedrive-go shared' or " +
			"'onedrive-go drive list' again later. Commands against already-known " +
			"shared targets may still work."
	default:
		return ""
	}
}

func degradedNotice(account *accountView, reason string) accountDegradedNotice {
	return accountDegradedNotice{
		Email:       account.Email,
		DisplayName: account.DisplayName,
		DriveType:   account.DriveType,
		Reason:      reason,
		Action:      degradedAction(reason),
	}
}

func printAccountDegradedText(w io.Writer, header string, items []accountDegradedNotice) error {
	if len(items) == 0 {
		return nil
	}

	if err := writeln(w, header); err != nil {
		return err
	}

	for i := range items {
		acct := &items[i]
		nameLabel := acct.Email
		if acct.DisplayName != "" {
			nameLabel = fmt.Sprintf("%s (%s)", acct.DisplayName, acct.Email)
		}

		if err := writef(w, "  %s — %s\n", nameLabel, acct.DriveType); err != nil {
			return err
		}
		if reasonText := degradedReasonText(acct.Reason); reasonText != "" {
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

func degradedDiscoveryLogAttrs(account, endpoint string, err error) []any {
	attrs := []any{
		"account", account,
		"endpoint", endpoint,
		"error", err,
	}

	evidence, ok := graph.ExtractQuirkEvidence(err)
	if !ok {
		return attrs
	}

	return append(attrs,
		"graph_quirk", evidence.Quirk,
		"graph_quirk_attempt_count", len(evidence.Attempts),
		"graph_quirk_attempts", evidence.Attempts,
	)
}
