package config

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tonimelisma/onedrive-go/internal/loglevel"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// Validation range constants.
const (
	minTransferWorkers = 4
	maxTransferWorkers = 64
	minCheckWorkers    = 1
	maxCheckWorkers    = 16
	minLogRetention    = 1
)

func validateTransfers(t *TransfersConfig) []error {
	var errs []error

	if t.TransferWorkers < minTransferWorkers || t.TransferWorkers > maxTransferWorkers {
		errs = append(errs, fmt.Errorf("transfer_workers: must be between %d and %d, got %d",
			minTransferWorkers, maxTransferWorkers, t.TransferWorkers))
	}

	if t.CheckWorkers < minCheckWorkers || t.CheckWorkers > maxCheckWorkers {
		errs = append(errs, fmt.Errorf("check_workers: must be between %d and %d, got %d",
			minCheckWorkers, maxCheckWorkers, t.CheckWorkers))
	}

	return errs
}

func validateSafety(s *SafetyConfig) []error {
	var errs []error

	if s.MinFreeSpace != "" && s.MinFreeSpace != "0" {
		if _, err := ParseSize(s.MinFreeSpace); err != nil {
			errs = append(errs, fmt.Errorf("min_free_space: %w", err))
		}
	}

	return errs
}

func validateSync(s *SyncConfig) []error {
	d, err := time.ParseDuration(s.PollInterval)
	if err != nil {
		return []error{fmt.Errorf("poll_interval: invalid duration %q: %w", s.PollInterval, err)}
	}
	if d < syncdomain.MinPollInterval {
		return []error{fmt.Errorf("poll_interval: must be >= %s, got %s", syncdomain.MinPollInterval, d)}
	}

	return nil
}

func validateLogging(l *LoggingConfig) []error {
	var errs []error

	errs = append(errs, validateLogLevel(l.LogLevel)...)
	errs = append(errs, validateLogFormat(l.LogFormat)...)

	if l.LogRetentionDays < minLogRetention {
		errs = append(errs, fmt.Errorf("log_retention_days: must be >= %d, got %d",
			minLogRetention, l.LogRetentionDays))
	}

	return errs
}

// The console's formats, as log_format names them.
const (
	LogFormatAuto = "auto"
	LogFormatText = "text"
	LogFormatJSON = "json"
)

func validateLogLevel(level string) []error {
	if _, known := loglevel.Parse(level); !known {
		return []error{fmt.Errorf("log_level: must be one of %s; got %q", strings.Join(loglevel.Names(), ", "), level)}
	}

	return nil
}

func validateLogFormat(format string) []error {
	formats := []string{LogFormatAuto, LogFormatText, LogFormatJSON}
	if !slices.Contains(formats, format) {
		return []error{fmt.Errorf("log_format: must be one of %s; got %q", strings.Join(formats, ", "), format)}
	}

	return nil
}
