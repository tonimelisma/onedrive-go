package devtool

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
)

// The design docs under docs/design carry two pieces of navigational metadata
// that the rest of the repo's documentation model rests on: a GOVERNS: line
// naming the files a doc owns, and inline `TestXxx` citations that back a
// requirement's status. Neither is compiler-checked, so both drift silently as
// files are added, renamed, and removed. This check makes them fail loudly.
const (
	designDocsDir   = "docs/design"
	governsPrefix   = "GOVERNS:"
	routingTableDoc = "CLAUDE.md"
)

// governedRoots returns the directories whose production Go files must each be
// owned by exactly one design doc.
func governedRoots() []string {
	return []string{"internal", "pkg", "cmd"}
}

// citedTestPattern matches a backticked Go test identifier in design-doc prose,
// which is how requirement evidence is recorded.
var citedTestPattern = regexp.MustCompile("`((?:Test|Benchmark|Fuzz)[A-Za-z0-9_]*)`")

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

	citationViolations, err := findMissingCitedTests(repoRoot)
	if err != nil {
		return nil, err
	}

	violations = append(violations, citationViolations...)

	routingViolations, err := findDeadRoutingTablePaths(repoRoot)
	if err != nil {
		return nil, err
	}

	violations = append(violations, routingViolations...)

	sort.Slice(violations, func(i, j int) bool {
		if violations[i].Location != violations[j].Location {
			return violations[i].Location < violations[j].Location
		}

		return violations[i].Detail < violations[j].Detail
	})

	return violations, nil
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

// findMissingCitedTests reports design-doc test citations with no matching test
// function. A requirement marked verified on the strength of a test that no
// longer exists is a false claim, not a stale comment.
func findMissingCitedTests(repoRoot string) ([]checkViolation, error) {
	existing, err := collectTestFunctionNames(repoRoot)
	if err != nil {
		return nil, err
	}

	docs, err := filepath.Glob(filepath.Join(repoRoot, designDocsDir, "*.md"))
	if err != nil {
		return nil, fmt.Errorf("list design docs: %w", err)
	}

	sort.Strings(docs)

	var violations []checkViolation

	for _, doc := range docs {
		data, readErr := readFile(doc)
		if readErr != nil {
			return nil, fmt.Errorf("read design doc %s: %w", doc, readErr)
		}

		seen := make(map[string]bool)

		for _, match := range citedTestPattern.FindAllStringSubmatch(string(data), -1) {
			name := match[1]
			if seen[name] || existing[name] {
				continue
			}

			seen[name] = true

			violations = append(violations, checkViolation{
				Location: repoRelative(repoRoot, doc),
				Detail:   fmt.Sprintf("cites test %s, which does not exist", name),
			})
		}
	}

	return violations, nil
}

// routingPathPattern matches the backticked file and directory references in
// CLAUDE.md's routing table.
var routingPathPattern = regexp.MustCompile("`([A-Za-z0-9_./*-]+\\.(?:go|md)|[A-Za-z0-9_/*-]+/)`")

// The routing table is the rows, the lines that start with routingRowStart
// after any spaces, of the section of CLAUDE.md under routingTableHeading,
// which ends at the next heading of its level (routingSectionStart).
const (
	routingTableHeading = "## Routing Table"
	routingSectionStart = "## "
	routingRowStart     = "|"
)

// routingTableRow is one row of the routing table and its line in CLAUDE.md,
// counted from 1.
type routingTableRow struct {
	line int
	text string
}

// routingTableRows are the rows of the routing table: the lines that start
// with `|`, after any spaces, which markdown renders as rows too, in the
// section under routingTableHeading. The rest of the guide is
// prose, where a path-like text (a git ref prefix, a directory of another
// checkout) is not a routing entry and is not checked.
func routingTableRows(guide string) []routingTableRow {
	rows := []routingTableRow{}
	inTable := false
	number := 0
	for line := range strings.Lines(guide) {
		number++
		text := strings.TrimRight(line, "\r\n")
		if strings.HasPrefix(text, routingSectionStart) {
			inTable = text == routingTableHeading
			continue
		}
		if inTable && strings.HasPrefix(strings.TrimLeft(text, " "), routingRowStart) {
			rows = append(rows, routingTableRow{line: number, text: text})
		}
	}

	return rows
}

// findDeadRoutingTablePaths reports routing-table entries that point at
// nothing, each with its line. CLAUDE.md is the first thing a contributor or
// agent reads to decide which design doc governs the code they are about to
// touch, so a reference that no longer resolves sends them to the wrong place
// — or nowhere. Only the table's rows are read (routingTableRows).
func findDeadRoutingTablePaths(repoRoot string) ([]checkViolation, error) {
	routingDoc := filepath.Join(repoRoot, routingTableDoc)

	data, err := readFile(routingDoc)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("read %s: %w", routingTableDoc, err)
	}

	seen := make(map[string]bool)

	var violations []checkViolation

	for _, row := range routingTableRows(string(data)) {
		for _, match := range routingPathPattern.FindAllStringSubmatch(row.text, -1) {
			reference := match[1]
			if seen[reference] {
				continue
			}

			seen[reference] = true

			matches, globErr := filepath.Glob(filepath.Join(repoRoot, filepath.FromSlash(reference)))
			if globErr != nil {
				return nil, fmt.Errorf("expand routing reference %q: %w", reference, globErr)
			}

			if len(matches) == 0 {
				violations = append(violations, checkViolation{
					Location: routingTableDoc,
					Detail:   fmt.Sprintf("line %d: routing table references %q, which matches no file", row.line, reference),
				})
			}
		}
	}

	return violations, nil
}

func collectTestFunctionNames(repoRoot string) (map[string]bool, error) {
	names := make(map[string]bool)
	fset := token.NewFileSet()

	err := walkRepositoryFiles(repoRoot, func(path, rel string) error {
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}

		file, parseErr := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if parseErr != nil {
			return fmt.Errorf("parse %s: %w", rel, parseErr)
		}

		for _, decl := range file.Decls {
			funcDecl, ok := decl.(*ast.FuncDecl)
			if !ok || funcDecl.Recv != nil {
				continue
			}

			names[funcDecl.Name.Name] = true
		}

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk test sources: %w", err)
	}

	return names, nil
}
