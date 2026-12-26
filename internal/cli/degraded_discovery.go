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

// degradedText says what a source that did not answer means for the account
// and what to do about it.
func degradedText(reason string) (what, action string) {
	switch reason {
	case driveCatalogUnavailableReason:
		return "Couldn't finish loading live drive information for this account.",
			"No action is needed. Try 'onedrive-go status' or " +
				"'onedrive-go drive list' again later. Configured drives and " +
				"commands against known drives may still work."
	case sharedDiscoveryUnavailableReason:
		return "Couldn't finish loading live shared items for this account.",
			"No action is needed. Try 'onedrive-go shared' or " +
				"'onedrive-go drive list' again later. Commands against already-known " +
				"shared targets may still work."
	default:
		return "", ""
	}
}

func degradedNotice(account *accountView, reason string) accountDegradedNotice {
	_, action := degradedText(reason)

	return accountDegradedNotice{
		Email:       account.Email,
		DisplayName: account.DisplayName,
		DriveType:   account.DriveType,
		Reason:      reason,
		Action:      action,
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
		what, _ := degradedText(acct.Reason)
		if err := printAccountNotice(w, acct.DisplayName, acct.Email, acct.DriveType, what, acct.Action); err != nil {
			return err
		}
	}

	return nil
}

// printAccountNotice writes one account of a notice: its name and details on
// one line, then what is wrong and what to do, each when it is known.
func printAccountNotice(w io.Writer, displayName, email, details, what, action string) error {
	label := email
	if displayName != "" {
		label = fmt.Sprintf("%s (%s)", displayName, email)
	}
	if err := writef(w, "  %s — %s\n", label, details); err != nil {
		return err
	}

	for _, line := range []string{what, action} {
		if line == "" {
			continue
		}
		if err := writef(w, "    %s\n", line); err != nil {
			return err
		}
	}

	return nil
}

func degradedDiscoveryLogAttrs(account string, err error) []any {
	attrs := []any{
		"account", account,
		"endpoint", graphMeDrivesEndpoint,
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
