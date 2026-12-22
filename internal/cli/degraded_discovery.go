package cli

import (
	"fmt"
	"io"
	"sort"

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

func driveCatalogDegradedNotice(email, displayName, driveType string) accountDegradedNotice {
	return accountDegradedNotice{
		Email:       email,
		DisplayName: displayName,
		DriveType:   driveType,
		Reason:      driveCatalogUnavailableReason,
		Action:      degradedAction(driveCatalogUnavailableReason),
	}
}

func sharedDiscoveryDegradedNotice(email, displayName, driveType string) accountDegradedNotice {
	return accountDegradedNotice{
		Email:       email,
		DisplayName: displayName,
		DriveType:   driveType,
		Reason:      sharedDiscoveryUnavailableReason,
		Action:      degradedAction(sharedDiscoveryUnavailableReason),
	}
}

// mergeDegradedNotices merges the reports of one account's failure from several
// sources into one notice, by accountMergeKey.
func mergeDegradedNotices(groups ...[]accountDegradedNotice) []accountDegradedNotice {
	type degradedKey struct {
		account string
		reason  string
	}

	merged := make(map[degradedKey]accountDegradedNotice)

	for _, group := range groups {
		for i := range group {
			if group[i].Email == "" {
				continue
			}

			key := degradedKey{account: accountMergeKey(group[i].Email, group[i].DriveType), reason: group[i].Reason}

			if existing, ok := merged[key]; ok {
				if existing.DisplayName == "" {
					existing.DisplayName = group[i].DisplayName
				}
				merged[key] = existing
				continue
			}

			merged[key] = group[i]
		}
	}

	result := make([]accountDegradedNotice, 0, len(merged))
	for _, item := range merged {
		result = append(result, item)
	}

	sort.Slice(result, func(i, j int) bool {
		if result[i].Email != result[j].Email {
			return result[i].Email < result[j].Email
		}
		if result[i].DriveType != result[j].DriveType {
			return result[i].DriveType < result[j].DriveType
		}

		return result[i].Reason < result[j].Reason
	})

	return result
}

func printAccountDegradedText(w io.Writer, header string, items []accountDegradedNotice) error {
	if len(items) == 0 {
		return nil
	}

	if err := writeln(w, header); err != nil {
		return err
	}

	for _, acct := range items {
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
