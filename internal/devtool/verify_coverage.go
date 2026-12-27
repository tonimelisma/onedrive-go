package devtool

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

const (
	// coverageRequirementFile and coverageRequirementID name the one line that
	// states the coverage gate's number. devtool reads the number there, the
	// way the lint check reads its pin from the workflow, so no second copy of
	// it can drift from the requirement: devtool and CI once gated on two
	// different values.
	coverageRequirementFile = "docs/requirements-non-functional.md"
	coverageRequirementID   = "R-6.10.4"

	maxCoveragePercent = 100.0
)

// coveragePercentPattern matches a percentage such as `83.5%` in prose.
var coveragePercentPattern = regexp.MustCompile(`(\d+(?:\.\d+)?)%`)

// requiredCoverage reads the percentage requirement R-6.10.4 states. The line
// must state exactly one percentage, so an edit that adds a second number
// fails here instead of letting the gate pick one.
func requiredCoverage(repoRoot string) (float64, error) {
	relPath := coverageRequirementFile

	data, err := readFile(filepath.Join(repoRoot, relPath))
	if err != nil {
		return 0, fmt.Errorf("read coverage requirement: %w", err)
	}

	prefix := "- " + coverageRequirementID + ":"
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, prefix) {
			continue
		}

		matches := coveragePercentPattern.FindAllStringSubmatch(line, -1)
		if len(matches) != 1 {
			return 0, fmt.Errorf(
				"%s in %s must state exactly one percentage, found %d",
				coverageRequirementID, relPath, len(matches))
		}

		required, parseErr := strconv.ParseFloat(matches[0][1], 64)
		if parseErr != nil {
			return 0, fmt.Errorf("parse %s percentage %q: %w", coverageRequirementID, matches[0][1], parseErr)
		}
		if required <= 0 || required > maxCoveragePercent {
			return 0, fmt.Errorf("%s states %.1f%%, out of range", coverageRequirementID, required)
		}

		return required, nil
	}

	return 0, fmt.Errorf("%s does not state %s", relPath, coverageRequirementID)
}

// coverageGate is the coverage profile that the unit tests write and the
// coverage step gates, and the threshold of that gate.
type coverageGate struct {
	file      string
	threshold float64
}

// prepare settles the gate before any step runs, so that an unreadable
// requirement fails in seconds, not after the race tier. The threshold is
// --coverage-threshold: zero, the flag's default, means the number R-6.10.4
// states, a positive value overrides it and a negative one reports coverage
// without gating. The profile is written to --coverage-file, else to a
// temporary file that the returned cleanup removes.
func (g *coverageGate) prepare(opts *VerifyOptions) (cleanup func() error, err error) {
	g.threshold = opts.CoverageThreshold
	if g.threshold == 0 {
		if g.threshold, err = requiredCoverage(opts.RepoRoot); err != nil {
			return nil, err
		}
	}
	if opts.CoverageFile != "" {
		g.file = opts.CoverageFile
		return func() error { return nil }, nil
	}

	f, err := createTemp(os.TempDir(), defaultCoveragePattern)
	if err != nil {
		return nil, fmt.Errorf("create coverage file: %w", err)
	}
	g.file = f.Name()
	if err := f.Close(); err != nil {
		return nil, fmt.Errorf("close coverage file: %w", err)
	}

	return func() error {
		if err := remove(g.file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("remove coverage file %s: %w", g.file, err)
		}

		return nil
	}, nil
}

// coverageStepName names the coverage gate's step.
const coverageStepName verifyStepName = "coverage"

// coverageStep gates the profile the unit tests wrote. A failed run leaves a
// partial one, and gating it would add a second failure that is only the first
// one's shadow.
func coverageStep(gate *coverageGate) verifyStep {
	step := plainStep(coverageStepName, func(
		ctx context.Context, runner commandRunner, repoRoot string, env []string, stdout, _ io.Writer,
	) error {
		if err := writeStatus(stdout, "==> coverage\n"); err != nil {
			return fmt.Errorf("write status: %w", err)
		}
		report, err := runner.Output(ctx, repoRoot, env, "go", "tool", "cover", "-func="+gate.file)
		if err != nil {
			return fmt.Errorf("coverage report: %w", err)
		}

		if writeErr := writeStatus(stdout, string(report)); writeErr != nil {
			return fmt.Errorf("write coverage report: %w", writeErr)
		}

		coverageTotal, err := parseCoverageTotal(string(report))
		if err != nil {
			return err
		}

		// A negative threshold reports coverage without gating on it. The gate is
		// a single authoritative number owned by one platform; secondary
		// platforms compile a different file set (build-tagged sources) and would
		// legitimately land on a different percentage.
		if gate.threshold < 0 {
			return writeStatus(stdout, fmt.Sprintf("coverage gate disabled (total %.1f%%)\n", coverageTotal))
		}

		if coverageTotal < gate.threshold {
			return fmt.Errorf("coverage gate failed: %.1f%% < %.1f%%", coverageTotal, gate.threshold)
		}

		return nil
	})
	step.needs = unitTestsStepName

	return step
}

func parseCoverageTotal(report string) (float64, error) {
	for _, line := range strings.Split(report, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[0] != "total:" {
			continue
		}

		value := strings.TrimSuffix(fields[2], "%")
		coverageTotal, err := strconv.ParseFloat(value, 64)
		if err != nil {
			return 0, fmt.Errorf("parse coverage total %q: %w", value, err)
		}

		return coverageTotal, nil
	}

	return 0, errors.New("parse coverage total: total line not found")
}
