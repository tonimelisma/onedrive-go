package devtool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var (
	markdownFencePattern    = regexp.MustCompile("^\\s*(```|~~~)")
	markdownCodeSpanPattern = regexp.MustCompile("`[^`]*`")
	markdownHeadingPattern  = regexp.MustCompile(`^#{1,6}\s+(.*?)\s*#*\s*$`)
	markdownLinkPattern     = regexp.MustCompile(`\]\(<?([^)\s>]+)>?(?:\s+"[^"]*")?\)`)
	markdownLinkTextPattern = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	markdownIDPattern       = regexp.MustCompile(`\b(?:id|name)="([^"]+)"`)
	markdownSchemePattern   = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)
)

// runMarkdownLinks enforces that every relative link in the repository's
// Markdown leads to a file that exists and, where it names one, to a heading
// of it. A renamed heading breaks its links without a sign: the page still
// opens, at its top.
func runMarkdownLinks(
	_ context.Context,
	_ commandRunner,
	repoRoot string,
	_ []string,
	stdout, _ io.Writer,
) error {
	return runViolationCheck(stdout, "markdown links",
		"markdown link check failed; point each link at a file and heading that exist",
		func() ([]checkViolation, error) { return findMarkdownLinkViolations(repoRoot) })
}

// markdownLine is a line of Markdown outside its fenced code blocks.
type markdownLine struct {
	number int
	text   string
}

func findMarkdownLinkViolations(repoRoot string) ([]checkViolation, error) {
	files := map[string][]markdownLine{}
	var order []string
	err := filepath.WalkDir(repoRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if skipRepositoryRuleDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".md") {
			return nil
		}
		content, err := os.ReadFile(path) //nolint:gosec // repo-relative verifier input
		if err != nil {
			return fmt.Errorf("read %s: %w", path, err)
		}
		files[path] = markdownLinesOutsideFences(string(content))
		order = append(order, path)

		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("scan for markdown links: %w", err)
	}

	anchors := make(map[string]map[string]bool, len(files))
	for path, lines := range files {
		anchors[path] = markdownAnchors(lines)
	}

	var violations []checkViolation
	for _, path := range order {
		for _, line := range files[path] {
			text := markdownCodeSpanPattern.ReplaceAllString(line.text, "")
			for _, link := range markdownLinkPattern.FindAllStringSubmatch(text, -1) {
				problem, err := markdownLinkProblem(repoRoot, path, link[1], anchors)
				if err != nil {
					return nil, err
				}
				if problem != "" {
					violations = append(violations, checkViolation{
						Location: fmt.Sprintf("%s:%d", repoRelative(repoRoot, path), line.number),
						Detail:   fmt.Sprintf("link %s: %s", link[1], problem),
					})
				}
			}
		}
	}

	return violations, nil
}

// markdownLinkProblem says what is wrong with a link in the file at from, or
// nothing. A link to another site is not this check's to judge.
func markdownLinkProblem(repoRoot, from, link string, anchors map[string]map[string]bool) (string, error) {
	if markdownSchemePattern.MatchString(link) || strings.HasPrefix(link, "//") {
		return "", nil
	}
	target, anchor, _ := strings.Cut(link, "#")
	target, err := url.PathUnescape(target)
	if err != nil {
		return "its path is not a valid URL path", nil //nolint:nilerr // a finding about the document, not a failed check
	}
	path := from
	switch {
	case strings.HasPrefix(target, "/"):
		path = filepath.Join(repoRoot, filepath.FromSlash(target))
	case target != "":
		path = filepath.Join(filepath.Dir(from), filepath.FromSlash(target))
	}
	if _, err := os.Stat(path); errors.Is(err, fs.ErrNotExist) {
		return "no such file", nil
	} else if err != nil {
		return "", fmt.Errorf("stat link target: %w", err)
	}
	if headings, isMarkdown := anchors[path]; isMarkdown && anchor != "" && !headings[anchor] {
		return "no such heading", nil
	}

	return "", nil
}

func markdownLinesOutsideFences(content string) []markdownLine {
	var lines []markdownLine
	fence := ""
	number := 0
	for text := range strings.Lines(content) {
		number++
		if mark := markdownFencePattern.FindStringSubmatch(text); mark != nil {
			switch fence {
			case "":
				fence = mark[1]
			case mark[1]:
				fence = ""
			}
			continue
		}
		if fence == "" {
			lines = append(lines, markdownLine{number: number, text: strings.TrimRight(text, "\r\n")})
		}
	}

	return lines
}

// markdownAnchors is every anchor of a document as GitHub makes them: one per
// heading, a repeated one numbered, and the ids its HTML sets.
func markdownAnchors(lines []markdownLine) map[string]bool {
	anchors := map[string]bool{}
	seen := map[string]int{}
	for _, line := range lines {
		for _, id := range markdownIDPattern.FindAllStringSubmatch(line.text, -1) {
			anchors[id[1]] = true
		}
		heading := markdownHeadingPattern.FindStringSubmatch(line.text)
		if heading == nil {
			continue
		}
		anchor := markdownHeadingAnchor(heading[1])
		repeat := seen[anchor]
		seen[anchor]++
		if repeat > 0 {
			anchor += "-" + strconv.Itoa(repeat)
		}
		anchors[anchor] = true
	}

	return anchors
}

// markdownHeadingAnchor is the anchor GitHub gives a heading: its text in
// lower case without punctuation, each space a hyphen.
func markdownHeadingAnchor(heading string) string {
	heading = markdownLinkTextPattern.ReplaceAllString(heading, "$1")

	return strings.Map(func(r rune) rune {
		switch {
		case r == ' ':
			return '-'
		case r == '-' || r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.IsMark(r):
			return unicode.ToLower(r)
		default:
			return -1
		}
	}, heading)
}
