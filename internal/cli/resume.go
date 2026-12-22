package cli

import (
	"time"

	"github.com/spf13/cobra"
)

func newResumeCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "resume",
		Short: "Resume syncing for a paused drive",
		Long: `Resume syncing for the specified drive. With --drive, resumes that drive.
Without --drive, resumes ALL paused drives.

A running sync --watch picks up the change immediately.

Examples:
  onedrive-go resume --drive personal:user@example.com
  onedrive-go resume`,
		Annotations: map[string]string{skipConfigAnnotation: skipConfigValue},
		RunE:        runResume,
	}
}

func runResume(cmd *cobra.Command, _ []string) error {
	ctx := cmd.Context()

	return runResumeCommand(ctx, mustCLIContext(ctx), time.Now)
}
