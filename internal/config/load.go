package config

import (
	"errors"
	"fmt"
	"log/slog"

	"github.com/BurntSushi/toml"
)

// ConfigWarning represents a non-fatal issue found during lenient config
// loading. Used by informational commands (drive list, status, shared) that
// want to show what they can even when the config has errors.
type ConfigWarning struct {
	Message string // human-readable description of the issue
}

// LogWarnings logs each warning at Warn level. Used by informational commands
// (drive list, status, shared) to surface config issues without failing.
func LogWarnings(path string, warnings []ConfigWarning, logger *slog.Logger) {
	for _, w := range warnings {
		// The message is the warning; a "config issue (message=...)" wrapper
		// hid it in an attribute and never said which file to edit.
		logger.Warn(configWarningText(path, w.Message))
	}
}

func configWarningText(path, message string) string {
	if path == "" {
		return "config: " + message
	}

	return path + ": " + message
}

// LoadOrDefault reads the config file at path; a file that does not exist is
// a Config of default values. Anything wrong with the file is an error that
// names every problem in it: a key it does not know, with a "did you mean?"
// suggestion, a drive section it cannot read, or a value it refuses.
func LoadOrDefault(path string, logger *slog.Logger) (*Config, error) {
	return loadOrDefaultWithIO(path, logger, defaultConfigIO())
}

func loadOrDefaultWithIO(path string, logger *slog.Logger, io configIO) (*Config, error) {
	cfg, problems, err := readConfig(path, logger, io)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		return nil, configProblems(path, problems)
	}

	return cfg, nil
}

// LoadOrDefaultLenient is LoadOrDefault for the commands that show what they
// can (drive list, status, shared): the problems come back as warnings, beside
// the settings and drives that could be read. A file that cannot be read or is
// not TOML is still an error.
func LoadOrDefaultLenient(path string, logger *slog.Logger) (*Config, []ConfigWarning, error) {
	cfg, problems, err := readConfig(path, logger, defaultConfigIO())
	if err != nil {
		return nil, nil, err
	}

	return cfg, appendWarnings(nil, problems), nil
}

// readConfig is the config in the file at path, the defaults when there is
// none, and everything wrong with it (parseConfig).
func readConfig(path string, logger *slog.Logger, io configIO) (*Config, []error, error) {
	data, exists, err := readManagedFileIfExists(io, path)
	if err != nil {
		return nil, nil, markInvalidConfig(fmt.Errorf("reading config file %s: %w", path, err))
	}
	if !exists {
		logger.Debug("config file not found, using defaults", "path", path)

		return DefaultConfig(), nil, nil
	}

	cfg, problems, err := parseConfig(path, data)
	if err != nil {
		return nil, nil, err
	}
	logger.Debug("config file loaded", "path", path, "drive_count", len(cfg.Drives), "problem_count", len(problems))

	return cfg, problems, nil
}

// parseConfig decodes the config bytes data and returns what it could read
// and, apart from it, everything wrong with them. It fails when they are not
// TOML. path only names the file in errors.
func parseConfig(path string, data []byte) (*Config, []error, error) {
	cfg := DefaultConfig()
	md, err := toml.Decode(string(data), cfg)
	if err != nil {
		return nil, nil, markInvalidConfig(fmt.Errorf("parsing config file %s: %w", path, err))
	}

	problems := decodeDriveSections(data, cfg)
	problems = append(problems, collectUnknownGlobalKeyErrors(&md)...)
	problems = append(problems, collectValidationErrors(cfg)...)

	return cfg, problems, nil
}

// parseValidConfig is parseConfig for bytes that must have no problem.
func parseValidConfig(path string, data []byte) (*Config, error) {
	cfg, problems, err := parseConfig(path, data)
	if err != nil {
		return nil, err
	}
	if len(problems) > 0 {
		return nil, configProblems(path, problems)
	}

	return cfg, nil
}

// configProblems is the error that names every problem of the file at path.
func configProblems(path string, problems []error) error {
	return markInvalidConfig(fmt.Errorf("invalid config file %s: %w", path, errors.Join(problems...)))
}

func appendWarnings(warnings []ConfigWarning, errs []error) []ConfigWarning {
	for _, err := range errs {
		warnings = append(warnings, ConfigWarning{
			Message: err.Error(),
		})
	}

	return warnings
}
