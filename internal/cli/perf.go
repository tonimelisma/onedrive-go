package cli

import (
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/spf13/cobra"

	"github.com/tonimelisma/onedrive-go/internal/synccontrol"
)

const (
	perfCaptureDefaultDuration = 15 * time.Second
	perfCaptureMinDuration     = 5 * time.Second
	perfCaptureMaxDuration     = 60 * time.Second
)

func newPerfCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "perf",
		Short:       "Inspect and capture live sync performance data",
		Annotations: map[string]string{skipConfigAnnotation: skipConfigValue},
	}

	cmd.AddCommand(newPerfCaptureCmd())

	return cmd
}

func newPerfCaptureCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:         "capture",
		Short:       "Capture CPU, heap, mutex, block, and goroutine profiles from the active sync owner",
		Annotations: map[string]string{skipConfigAnnotation: skipConfigValue},
		RunE:        runPerfCapture,
	}

	cmd.Flags().Duration("duration", perfCaptureDefaultDuration, "capture duration")
	cmd.Flags().String("output", "", "output directory for the capture bundle")
	cmd.Flags().Bool("trace", false, "include a Go execution trace in the bundle")
	cmd.Flags().Bool("full-detail", false, "include per-mount live perf details in the capture manifest")

	return cmd
}

func runPerfCapture(cmd *cobra.Command, _ []string) error {
	cc := mustCLIContext(cmd.Context())

	duration, err := cmd.Flags().GetDuration("duration")
	if err != nil {
		return fmt.Errorf("read --duration flag: %w", err)
	}
	if duration < perfCaptureMinDuration || duration > perfCaptureMaxDuration {
		return fmt.Errorf(
			"--duration must be between %s and %s",
			perfCaptureMinDuration,
			perfCaptureMaxDuration,
		)
	}

	outputDir, err := cmd.Flags().GetString("output")
	if err != nil {
		return fmt.Errorf("read --output flag: %w", err)
	}
	includeTrace, err := cmd.Flags().GetBool("trace")
	if err != nil {
		return fmt.Errorf("read --trace flag: %w", err)
	}
	fullDetail, err := cmd.Flags().GetBool("full-detail")
	if err != nil {
		return fmt.Errorf("read --full-detail flag: %w", err)
	}

	probe, err := probeControlOwner(cmd.Context(), cc.Logger)
	if err != nil {
		return fmt.Errorf("probe active sync owner: %w", err)
	}
	// The probe reports every other state without a client as an error.
	if probe.state == controlOwnerStateNoSocket {
		return errors.New("no active sync owner; check logs for historical performance summaries")
	}

	response, err := probe.client.capturePerf(cmd.Context(), synccontrol.PerfCaptureRequest{
		DurationMS: duration.Milliseconds(),
		OutputDir:  outputDir,
		Trace:      includeTrace,
		FullDetail: fullDetail,
	})
	if err != nil {
		return err
	}

	cc.Logger.Info("performance capture saved", "path", response.Result.OutputDir, "duration", duration)

	if cc.Flags.JSON {
		return writeJSONDocument(cc.Output(), &response)
	}

	return printPerfCaptureText(cc.Output(), &response)
}

func printPerfCaptureText(w io.Writer, response *synccontrol.PerfCaptureResponse) error {
	result := response.Result
	for _, line := range []struct{ label, path string }{
		{label: "Capture bundle", path: result.OutputDir},
		{label: "Manifest", path: result.ManifestPath},
		{label: "CPU profile", path: result.CPUProfile},
		{label: "Heap profile", path: result.HeapProfile},
		{label: "Block profile", path: result.BlockProfile},
		{label: "Mutex profile", path: result.MutexProfile},
		{label: "Goroutines", path: result.GoroutineDump},
		{label: "Trace", path: result.TracePath},
	} {
		// Only the trace is optional.
		if line.path == "" {
			continue
		}
		if err := writef(w, "%s: %s\n", line.label, line.path); err != nil {
			return err
		}
	}

	return nil
}
