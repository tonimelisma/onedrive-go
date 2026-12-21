package devtool

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

// undefinedLabelPattern matches the labels nothing in the repository defines:
// a principle label such as "P-4", an identifier of the dissolved backlog,
// such as "B-207", or "_B207_" where it is part of a Go name, and a defect
// audit's identifier, such as "D-059c". A rule is a requirement and new work
// is a GitHub issue, which is what code and docs cite.
var undefinedLabelPattern = regexp.MustCompile(`\b(?:P-\d+|B-\d{3}|D-\d{3}[a-z]?)\b|_B\d{3}_`)

func runUndefinedLabels(
	_ context.Context,
	_ commandRunner,
	repoRoot string,
	_ []string,
	stdout, _ io.Writer,
) error {
	return runViolationCheck(stdout, "undefined labels", "undefined label check failed",
		func() ([]checkViolation, error) { return findUndefinedLabelViolations(repoRoot) })
}

// findUndefinedLabelViolations reports every undefined label in the Go files
// and in the Markdown.
func findUndefinedLabelViolations(repoRoot string) ([]checkViolation, error) {
	var violations []checkViolation
	err := filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel := repoRelative(repoRoot, path)
		if d.IsDir() {
			if skipRepositoryRuleDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") && !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		// The rule and its test spell the labels they reject.
		if d.Name() == "verify_undefined_labels.go" || d.Name() == "verify_undefined_labels_test.go" {
			return nil
		}
		fileViolations, err := scanFileForUndefinedLabels(rel, path)
		if err != nil {
			return err
		}
		violations = append(violations, fileViolations...)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan for undefined labels: %w", err)
	}

	return violations, nil
}

func scanFileForUndefinedLabels(rel string, path string) ([]checkViolation, error) {
	f, err := os.Open(path) //nolint:gosec // repo-relative verifier input
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	defer f.Close() //nolint:errcheck // read-only scan

	var violations []checkViolation
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, sourceScanInitialBufBytes), sourceScanMaxLineBytes)
	for lineNo := 1; scanner.Scan(); lineNo++ {
		for _, label := range undefinedLabelPattern.FindAllString(scanner.Text(), -1) {
			violations = append(violations, checkViolation{
				Location: fmt.Sprintf("%s:%d", rel, lineNo),
				Detail: strings.Trim(label, "_") +
					" is a label nothing defines; cite the requirement or the issue it stands for",
			})
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan %s: %w", path, err)
	}

	return violations, nil
}
