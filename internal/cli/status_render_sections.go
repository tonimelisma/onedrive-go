package cli

import (
	"io"
	"slices"
	"strings"
)

func printDriveSyncSections(w io.Writer, indent string, ss *syncStateInfo) error {
	if len(ss.Conditions) > 0 {
		if err := writeln(w); err != nil {
			return err
		}
		if err := writeln(w, indent+"Issues:"); err != nil {
			return err
		}
		if err := printIssueSection(w, indent+"  ", ss.Conditions); err != nil {
			return err
		}
	}

	return printRetryingSection(w, indent, ss)
}

func printRetryingSection(w io.Writer, indent string, ss *syncStateInfo) error {
	if len(ss.RetryingPaths) == 0 {
		return nil
	}
	if err := writeln(w); err != nil {
		return err
	}
	if err := writeln(w, indent+"Retrying:"); err != nil {
		return err
	}
	if err := writef(w, "%s  Sync keeps retrying these; the sync log has each error.\n", indent); err != nil {
		return err
	}

	return printIssuePaths(w, indent+"  ", ss.RetryingPaths, ss.Retrying)
}

func printIssueSection(w io.Writer, indent string, groups []statusConditionJSON) error {
	for i := range groups {
		group := groups[i]
		if i > 0 {
			if err := writeln(w); err != nil {
				return err
			}
		}
		if err := writef(w, "%s%s: %s\n", indent, issueTitle(group.Title), countItems(group.Count)); err != nil {
			return err
		}
		if group.Reason != "" {
			if err := writef(w, "%s  %s\n", indent, group.Reason); err != nil {
				return err
			}
		}
		if group.Action != "" {
			if err := writef(w, "%s  Action: %s\n", indent, group.Action); err != nil {
				return err
			}
		}
		if group.WaitingDeletes > 0 {
			if err := writef(w, "%s  Missing here and kept on OneDrive until this is fixed: %s that may have been moved there\n",
				indent, countItems(group.WaitingDeletes)); err != nil {
				return err
			}
		}
		if group.Scope != "" {
			if err := writef(w, "%s  Scope: %s\n", indent, group.Scope); err != nil {
				return err
			}
		}
		if err := printIssuePaths(w, indent+"  ", issueLines(&group), group.Count); err != nil {
			return err
		}
	}

	return nil
}

// issueLines are the paths of the issue, each with what the change there waits for.
func issueLines(group *statusConditionJSON) []string {
	lines := slices.Clone(group.Paths)
	for i, path := range lines {
		if why := group.WaitsFor[path]; why != "" {
			lines[i] = path + ": " + why
		}
	}

	return lines
}

func issueTitle(title string) string {
	if title == "" {
		return "Issue"
	}
	return strings.ToUpper(title[:1]) + title[1:]
}

func printIssuePaths(w io.Writer, indent string, paths []string, totalCount int) error {
	if len(paths) == 0 {
		return nil
	}
	if err := writeln(w); err != nil {
		return err
	}
	for i := range paths {
		if err := writef(w, "%s%s\n", indent, paths[i]); err != nil {
			return err
		}
	}

	remaining := totalCount - len(paths)
	if remaining > 0 {
		if err := writef(w, "%s... and %d more (use --verbose to see all)\n", indent, remaining); err != nil {
			return err
		}
	}

	return nil
}
