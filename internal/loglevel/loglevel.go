// Package loglevel defines the log levels the program adds to log/slog, and
// the names a user gives a level by.
package loglevel

import (
	"log/slog"
	"slices"
)

// Names are the levels log_level can name, the most detailed first.
func Names() []string {
	return []string{"debug", "info", "warn", "error"}
}

// Parse returns the level name stands for, and whether it is one of Names.
// slog would also read "INFO" and "warn+1", which log_level does not take.
func Parse(name string) (slog.Level, bool) {
	var level slog.Level
	if !slices.Contains(Names(), name) || level.UnmarshalText([]byte(name)) != nil {
		return 0, false
	}

	return level, true
}

// Notice is for a record a person should see at default verbosity although
// nothing is wrong: chiefly the all-clear after a warning, such as OneDrive
// being reachable again. The default console shows WARN and above, so a
// recovery logged at INFO left a warned outage looking permanent. It sits
// between INFO and WARN, so the log file (INFO by default) keeps it too, and
// it maps to journald's own notice priority.
const Notice = slog.LevelInfo + 2

// noticeName is how Notice is spelled in log output.
const noticeName = "NOTICE"

// ReplaceLevelName is a slog.HandlerOptions.ReplaceAttr that prints NOTICE
// instead of slog's default "INFO+2".
func ReplaceLevelName(groups []string, attr slog.Attr) slog.Attr {
	if len(groups) != 0 || attr.Key != slog.LevelKey {
		return attr
	}
	level, ok := attr.Value.Any().(slog.Level)
	if !ok || level != Notice {
		return attr
	}

	return slog.String(slog.LevelKey, noticeName)
}
