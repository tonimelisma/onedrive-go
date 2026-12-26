package devtool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Each design doc under docs/design names the files it owns in its GOVERNS:
// line, the one place that says which doc to read for a file. No compiler
// reads it, so it drifts silently as files are added, renamed and removed.
// This check makes it fail loudly, and PrintGoverningDocs answers from it.
const (
	designDocsDir = "docs/design"
	governsPrefix = "GOVERNS:"
)

// governedRoots returns the directories whose production Go files must each be
// owned by exactly one design doc.
func governedRoots() []string {
	return []string{"internal", "pkg", "cmd"}
}

// governsClaim is one design doc's claim on one file, carrying the specificity
// of the pattern that produced it.
type governsClaim struct {
	doc         string
	specificity int
}

// patternSpecificity scores how narrowly a GOVERNS pattern targets files, so a
// doc can own a subset of a directory another doc owns broadly. Docs are
// written as "cli.md owns internal/cli/*.go" plus "drive-identity.md owns
// internal/cli/drive*.go", and the narrower claim is the intended owner.
//
// The score is the number of literal (non-wildcard) characters. Two claims of
// equal specificity are a genuine ambiguity and are reported.
func patternSpecificity(pattern string) int {
	score := 0

	for _, r := range pattern {
		if r != '*' && r != '?' && r != '[' && r != ']' {
			score++
		}
	}

	return score
}

func runSpecGoverns(
	_ context.Context,
	_ commandRunner,
	repoRoot string,
	_ []string,
	stdout, _ io.Writer,
) error {
	return runViolationCheck(stdout, "spec governs", "spec governs check failed",
		func() ([]checkViolation, error) { return findGovernsViolations(repoRoot) })
}

func findGovernsViolations(repoRoot string) ([]checkViolation, error) {
	ownership, patternViolations, err := readGovernsOwnership(repoRoot)
	if err != nil {
		return nil, err
	}

	violations := patternViolations

	productionFiles, err := collectProductionGoFiles(repoRoot)
	if err != nil {
		return nil, err
	}

	for _, rel := range productionFiles {
		owners := resolveOwners(ownership[rel])
		switch len(owners) {
		case 0:
			violations = append(violations, checkViolation{
				Location: rel,
				Detail:   "no design doc GOVERNS this file; add it to the owning doc's GOVERNS: line",
			})
		case 1:
		default:
			violations = append(violations, checkViolation{
				Location: rel,
				Detail: "governed by multiple design docs at equal pattern specificity (" +
					strings.Join(owners, ", ") + "); exactly one doc must own it",
			})
		}
	}

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].Location != violations[j].Location {
			return violations[i].Location < violations[j].Location
		}

		return violations[i].Detail < violations[j].Detail
	})

	return violations, nil
}

// PrintGoverningDocs prints the design doc that governs each of files, named
// relative to repoRoot, as `file: doc`. A file no doc governs is an error,
// after the others are printed.
func PrintGoverningDocs(repoRoot string, files []string, stdout io.Writer) error {
	ownership, _, err := readGovernsOwnership(repoRoot)
	if err != nil {
		return err
	}

	var missing []error
	for _, file := range files {
		owners := resolveOwners(ownership[filepath.ToSlash(filepath.Clean(file))])
		if len(owners) == 0 {
			missing = append(missing, fmt.Errorf("no design doc's GOVERNS: line names %s", file))
			continue
		}
		if err := writeStatus(stdout, file+": "+strings.Join(owners, ", ")+"\n"); err != nil {
			return err
		}
	}

	return errors.Join(missing...)
}

// resolveOwners reduces the claims on one file to the most specific ones. A
// single winner is correct ownership; more than one means two docs claim the
// file just as narrowly, which no precedence rule can resolve for them.
func resolveOwners(claims []governsClaim) []string {
	best := -1
	for _, claim := range claims {
		if claim.specificity > best {
			best = claim.specificity
		}
	}

	seen := make(map[string]bool)

	var owners []string

	for _, claim := range claims {
		if claim.specificity != best || seen[claim.doc] {
			continue
		}

		seen[claim.doc] = true

		owners = append(owners, claim.doc)
	}

	sort.Strings(owners)

	return owners
}

// readGovernsOwnership maps each governed repo-relative path to the design docs
// claiming it, and reports patterns that match nothing. A pattern matching
// nothing is always a defect: either the file moved and the doc was not
// updated, or the pattern was mistyped.
func readGovernsOwnership(repoRoot string) (map[string][]governsClaim, []checkViolation, error) {
	docs, err := filepath.Glob(filepath.Join(repoRoot, designDocsDir, "*.md"))
	if err != nil {
		return nil, nil, fmt.Errorf("list design docs: %w", err)
	}

	sort.Strings(docs)

	ownership := make(map[string][]governsClaim)

	var violations []checkViolation

	for _, doc := range docs {
		docRel := repoRelative(repoRoot, doc)

		patterns, readErr := readGovernsPatterns(doc)
		if readErr != nil {
			return nil, nil, readErr
		}

		for _, pattern := range patterns {
			matches, matchErr := filepath.Glob(filepath.Join(repoRoot, filepath.FromSlash(pattern)))
			if matchErr != nil {
				return nil, nil, fmt.Errorf("expand GOVERNS pattern %q in %s: %w", pattern, docRel, matchErr)
			}

			if len(matches) == 0 {
				violations = append(violations, checkViolation{
					Location: docRel,
					Detail:   fmt.Sprintf("GOVERNS pattern %q matches no file", pattern),
				})

				continue
			}

			specificity := patternSpecificity(pattern)
			for _, match := range matches {
				rel := repoRelative(repoRoot, match)
				ownership[rel] = append(ownership[rel], governsClaim{doc: docRel, specificity: specificity})
			}
		}
	}

	return ownership, violations, nil
}

// readGovernsPatterns extracts the comma-separated patterns from a doc's
// GOVERNS: line. Entries containing a parenthesis are prose references such as
// "README.md (Representative Performance section)" and are not path patterns.
func readGovernsPatterns(docPath string) ([]string, error) {
	data, err := readFile(docPath)
	if err != nil {
		return nil, fmt.Errorf("read design doc %s: %w", docPath, err)
	}

	for line := range strings.Lines(string(data)) {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, governsPrefix) {
			continue
		}

		var patterns []string

		for _, raw := range strings.Split(strings.TrimPrefix(trimmed, governsPrefix), ",") {
			pattern := strings.TrimSpace(raw)
			if pattern == "" || strings.Contains(pattern, "(") {
				continue
			}

			patterns = append(patterns, pattern)
		}

		return patterns, nil
	}

	return nil, nil
}

// collectProductionGoFiles lists the non-test Go files that must be governed.
func collectProductionGoFiles(repoRoot string) ([]string, error) {
	var files []string
	err := walkRepositoryFiles(repoRoot, func(_, rel string) error {
		top, _, _ := strings.Cut(rel, "/")
		if slices.Contains(governedRoots(), top) && strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") {
			files = append(files, rel)
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("list the governed files: %w", err)
	}

	return files, nil
}
