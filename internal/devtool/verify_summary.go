package devtool

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

func newVerifySummaryCollector(
	profile VerifyProfile, stdout, stderr io.Writer, summaryJSONPath string, e2eLogDir string,
) *verifySummaryCollector {
	return &verifySummaryCollector{
		summary: VerifySummary{
			Profile: string(profile),
		},
		stdout:          stdout,
		stderr:          stderr,
		summaryJSONPath: summaryJSONPath,
		e2eLogDir:       e2eLogDir,
		startedAt:       time.Now(),
	}
}

// keepStepLogs makes the collector keep the output of every go test step in
// logs, and returns the writers the profile hands its steps in place of
// stdout and stderr. The collector's own lines, the failure records and the
// summary, go to the unteed writers it was built with.
func (c *verifySummaryCollector) keepStepLogs(logs *stepLogs, stdout, stderr io.Writer) (io.Writer, io.Writer) {
	c.stepLogs = logs

	return logs.tee(stdout), logs.tee(stderr)
}

// stepOutcome is what a step reports beside its error.
type stepOutcome struct {
	slowTests []StressSlowTestSummary
	// overBudget are the stress members whose slowest run was over the
	// budget of one run.
	overBudget []stressTestKey
	// skipped means the step's tests skipped, so it verified nothing.
	skipped bool
	// failedTests names a failed step's failed top-level tests and logPath is
	// the file that kept its output; the collector fills both in from what a
	// go test step printed.
	failedTests []string
	logPath     string
}

// run is the one runner of every step a profile runs, a bucket of the full
// live suite included: it runs fn and times it, and when fn fails it prints
// the step's failure record on stderr, after everything the step printed
// (verifyStepFailure). A step that passes or skips prints none. A step that
// runs go test also writes what it prints to its log file (stepLogs), which a
// failed step keeps, names on the line after its record, and has its failed
// tests read from. runStepWithOutcome and runBucket record what
// it returns in the summary.
func (c *verifySummaryCollector) run(name verifyStepName, fn func() (stepOutcome, error)) (stepOutcome, int64, error) {
	startedAt := time.Now()
	outcome, logPath, err := c.runLogged(name, fn)
	elapsedMS := durationMS(time.Since(startedAt))
	if err == nil {
		return outcome, elapsedMS, nil
	}
	output := ""
	if logPath != "" {
		data, readErr := readFile(logPath)
		if readErr != nil {
			err = errors.Join(err, fmt.Errorf("read step log: %w", readErr))
		}
		output = string(data)
	}
	outcome.failedTests = parseGoTestLog(output).failedTopLevelTests()
	record, recordErr := newVerifyStepFailure(c.summary.Profile, name, output, outcome.overBudget).line()
	if recordErr == nil {
		recordErr = writeStatus(c.stderr, record)
	}
	if recordErr != nil {
		err = errors.Join(err, fmt.Errorf("write failed step record: %w", recordErr))
	}
	if logPath != "" {
		outcome.logPath = logPath
		if writeErr := writeStatus(c.stderr, stepLogLine(logPath)); writeErr != nil {
			err = errors.Join(err, fmt.Errorf("write step log line: %w", writeErr))
		}
	}

	return outcome, elapsedMS, err
}

// runLogged runs fn with the step's log open when the step runs go test and
// the collector keeps step logs. It returns the path of a log it kept.
func (c *verifySummaryCollector) runLogged(
	name verifyStepName, fn func() (stepOutcome, error),
) (stepOutcome, string, error) {
	if c.stepLogs == nil || !name.runsGoTest() {
		outcome, err := fn()
		return outcome, "", err
	}

	logPath, err := c.stepLogs.open(name)
	if err != nil {
		return stepOutcome{}, "", err
	}
	outcome, err := fn()
	kept, logErr := c.stepLogs.finish(logPath, err)
	err = errors.Join(err, logErr)
	if !kept {
		logPath = ""
	}

	return outcome, logPath, err
}

func (c *verifySummaryCollector) runStep(name verifyStepName, fn func() error) error {
	return c.runStepWithOutcome(name, func() (stepOutcome, error) {
		return stepOutcome{}, fn()
	})
}

// runStepWithOutcome runs one step through run and records it in the
// summary's steps.
func (c *verifySummaryCollector) runStepWithOutcome(name verifyStepName, fn func() (stepOutcome, error)) error {
	outcome, elapsedMS, err := c.run(name, fn)

	step := VerifyStepSummary{
		Name:       string(name),
		Status:     verifySummaryStatusPass,
		DurationMS: elapsedMS,
		SlowTests:  outcome.slowTests,
	}
	switch {
	case err != nil:
		step.Status = verifySummaryStatusFail
		step.Error = err.Error()
		step.FailedTests = outcome.failedTests
		step.LogPath = outcome.logPath
	case outcome.skipped:
		step.Status = verifySummaryStatusSkipped
	}

	c.summary.Steps = append(c.summary.Steps, step)
	return err
}

// recordStepNotRun records a step the profile did not start, and why.
func (c *verifySummaryCollector) recordStepNotRun(name verifyStepName, reason string) {
	c.summary.Steps = append(c.summary.Steps, VerifyStepSummary{
		Name:   string(name),
		Status: verifySummaryStatusNotRun,
		Error:  reason,
	})
}

// runBucket runs one full-suite bucket through run and records it in the
// summary's buckets.
func (c *verifySummaryCollector) runBucket(bucket fullE2EBucketSpec, fn func() error) error {
	outcome, elapsedMS, err := c.run(bucket.Name, func() (stepOutcome, error) {
		return stepOutcome{}, fn()
	})

	summary := newE2EBucketSummary(bucket)
	summary.Status = verifySummaryStatusPass
	summary.DurationMS = elapsedMS
	if err != nil {
		summary.Status = verifySummaryStatusFail
		summary.Error = err.Error()
		summary.FailedTests = outcome.failedTests
		summary.LogPath = outcome.logPath
	}

	c.summary.E2EFullBuckets = append(c.summary.E2EFullBuckets, summary)
	return err
}

// recordBucketsNotRun records buckets the profile did not start, and why, so
// the summary lists every bucket and "did not run" never reads as absent.
func (c *verifySummaryCollector) recordBucketsNotRun(buckets []fullE2EBucketSpec, reason string) {
	for _, bucket := range buckets {
		summary := newE2EBucketSummary(bucket)
		summary.Status = verifySummaryStatusNotRun
		summary.Error = reason
		c.summary.E2EFullBuckets = append(c.summary.E2EFullBuckets, summary)
	}
}

func newE2EBucketSummary(bucket fullE2EBucketSpec) E2EBucketSummary {
	return E2EBucketSummary{
		Name:       string(bucket.Name),
		Kind:       string(bucket.Kind),
		RunPattern: fullE2EBucketRunPattern(bucket.TestNames),
		Parallel:   bucket.Parallel,
		Timeout:    bucket.Timeout,
	}
}

func (c *verifySummaryCollector) recordClassifiedRerun(
	incidentID string,
	phase string,
	trigger string,
	rerunArgs []string,
	duration time.Duration,
	status string,
) {
	commandParts := append([]string{"go"}, rerunArgs...)
	c.summary.ClassifiedReruns = append(c.summary.ClassifiedReruns, ClassifiedRerunSummary{
		IncidentID:   incidentID,
		Phase:        phase,
		Trigger:      trigger,
		RerunCommand: strings.Join(commandParts, " "),
		DurationMS:   durationMS(duration),
		Status:       status,
	})
}

// finalize prints the run's summary and writes it as JSON. A quirk count it
// cannot read fails the run and costs none of the rest.
func (c *verifySummaryCollector) finalize(runErr error) error {
	quirkEventCount, quirkErr := readE2EQuirkEventCount(c.e2eLogDir)
	c.summary.QuirkEventCount = quirkEventCount

	return errors.Join(quirkErr, c.writeSummary(errors.Join(runErr, quirkErr)))
}

func (c *verifySummaryCollector) writeSummary(runErr error) error {
	c.summary.TotalDurationMS = durationMS(time.Since(c.startedAt))
	c.summary.Status = verifySummaryStatusPass
	if runErr != nil {
		c.summary.Status = verifySummaryStatusFail
	}

	if err := writeStatus(c.stdout, c.renderText()); err != nil {
		return fmt.Errorf("write verify summary: %w", err)
	}

	if c.summaryJSONPath == "" {
		return nil
	}

	data, err := json.MarshalIndent(c.summary, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal verify summary: %w", err)
	}
	data = append(data, '\n')
	if err := writeFile(c.summaryJSONPath, data); err != nil {
		return fmt.Errorf("write verify summary json: %w", err)
	}

	return nil
}

func (c *verifySummaryCollector) renderText() string {
	var builder strings.Builder
	builder.WriteString("==> verify summary\n")
	fmt.Fprintf(&builder, "status: %s\n", c.summary.Status)
	fmt.Fprintf(&builder, "total: %s\n", formatDurationMS(c.summary.TotalDurationMS))

	for _, step := range c.summary.Steps {
		builder.WriteString(renderSummaryLine(step.Name, step.Status, step.DurationMS, step.Error))
		builder.WriteString(renderSlowTestLines(step.SlowTests))
		builder.WriteString(renderFailedTestLines(step.FailedTests))
		builder.WriteString(renderStepLogLine(step.LogPath))
	}
	for i := range c.summary.E2EFullBuckets {
		bucket := &c.summary.E2EFullBuckets[i]
		errorText := bucket.Error
		if bucket.Parallel > 0 {
			if errorText == "" {
				errorText = fmt.Sprintf("parallel=%d", bucket.Parallel)
			} else {
				errorText = fmt.Sprintf("%s; parallel=%d", errorText, bucket.Parallel)
			}
		}
		builder.WriteString(renderSummaryLine(bucket.Name, bucket.Status, bucket.DurationMS, errorText))
		builder.WriteString(renderFailedTestLines(bucket.FailedTests))
		builder.WriteString(renderStepLogLine(bucket.LogPath))
	}
	fmt.Fprintf(&builder, "quirk events: %d\n", c.summary.QuirkEventCount)

	if len(c.summary.ClassifiedReruns) == 0 {
		builder.WriteString("classified reruns: none\n")
		return builder.String()
	}

	builder.WriteString("classified reruns:\n")
	for _, rerun := range c.summary.ClassifiedReruns {
		fmt.Fprintf(
			&builder,
			"- %s %s %s (%s)\n",
			rerun.IncidentID,
			rerun.Phase,
			rerun.Status,
			formatDurationMS(rerun.DurationMS),
		)
	}

	return builder.String()
}

func renderSummaryLine(name string, status string, durationMS int64, errorText string) string {
	var builder strings.Builder
	fmt.Fprintf(&builder, "%s: %s (%s)", name, status, formatDurationMS(durationMS))
	if errorText != "" {
		fmt.Fprintf(&builder, " [%s]", errorText)
	}
	builder.WriteByte('\n')
	return builder.String()
}

func renderSlowTestLines(slowTests []StressSlowTestSummary) string {
	if len(slowTests) == 0 {
		return ""
	}

	var builder strings.Builder
	for _, slow := range slowTests {
		fmt.Fprintf(
			&builder,
			"  slow test: %s runs=%d total=%s max=%s\n",
			slow.name(),
			slow.Runs,
			formatDurationMS(slow.TotalElapsedMS),
			formatDurationMS(slow.MaxElapsedMS),
		)
	}

	return builder.String()
}

func renderFailedTestLines(failedTests []string) string {
	var builder strings.Builder
	for _, test := range failedTests {
		fmt.Fprintf(&builder, "  failed test: %s\n", test)
	}

	return builder.String()
}

// renderStepLogLine is the summary's line naming a failed step's kept log,
// none for a step that kept no log.
func renderStepLogLine(logPath string) string {
	if logPath == "" {
		return ""
	}

	return "  log: " + logPath + "\n"
}

func durationMS(d time.Duration) int64 {
	return d.Milliseconds()
}

func formatDurationMS(durationMS int64) string {
	return (time.Duration(durationMS) * time.Millisecond).String()
}
