// Package config implements TOML configuration loading, validation, and
// platform-specific path resolution for onedrive-go. It supports a four-layer
// override chain (defaults -> config file -> environment -> CLI flags) with
// per-drive overrides that selectively replace global values.
//
// The config file uses flat TOML keys for global settings and quoted section
// names containing ":" for drive configuration (e.g. ["personal:user@example.com"]).
package config

import (
	"time"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// Config is the top-level configuration structure. Global settings live in
// embedded sub-structs, which BurntSushi/toml promotes to flat TOML keys.
// Drive sections use quoted headers containing ":" and are parsed in a
// separate decode pass. Map keys are validated CanonicalIDs — invalid keys
// are rejected at parse time.
type Config struct {
	TransfersConfig
	SafetyConfig
	SyncConfig
	LoggingConfig
	Drives map[driveid.CanonicalID]Drive `toml:"-"` // parsed via two-pass decode, keyed by canonical ID
}

// TransfersConfig controls live worker counts. Upload fragment sizing is a
// fixed graph-boundary constant rather than user configuration, so the config
// surface owns only concurrency here.
//
// transfer_workers controls the number of concurrent upload/download goroutines.
// check_workers controls the number of concurrent file hashing goroutines.
type TransfersConfig struct {
	TransferWorkers int `toml:"transfer_workers"`
	CheckWorkers    int `toml:"check_workers"`
}

// SafetyConfig controls protective defaults and thresholds that prevent
// accidental data loss during sync operations.
type SafetyConfig struct {
	MinFreeSpace string `toml:"min_free_space"`
}

// SyncConfig controls live sync behavior: remote observation, periodic safety
// scans, and one-shot dry-run execution.
type SyncConfig struct {
	PollInterval string `toml:"poll_interval"`
	Websocket    bool   `toml:"websocket"`
	DryRun       bool   `toml:"dry_run"`
}

// LoggingConfig controls the logs kept on disk and the console log format. The
// log file is diagnostics for whoever debugs the program; the activity log
// (ActivityLog) is the record of what sync did to the user's files.
type LoggingConfig struct {
	LogLevel         string `toml:"log_level"`
	LogFile          string `toml:"log_file"`
	LogFormat        string `toml:"log_format"`
	LogRetentionDays int    `toml:"log_retention_days"`
	ActivityLog      bool   `toml:"activity_log"`
}

// LogFilePath is the log file's path with a leading ~ expanded, or empty when
// file logging is off.
func (c *LoggingConfig) LogFilePath() string {
	return expandTilde(c.LogFile)
}

// Drive represents a single synced drive in the config file.
// Drive sections are keyed by canonical IDs like "personal:user@example.com".
// Per-drive fields override global settings when set (pointer fields distinguish
// "not specified" from "set to zero value").
type Drive struct {
	SyncDir     string  `toml:"sync_dir"`
	Paused      *bool   `toml:"paused,omitempty"`
	PausedUntil *string `toml:"paused_until,omitempty"`
	DisplayName string  `toml:"display_name,omitempty"`
	Owner       string  `toml:"owner,omitempty"` // drive owner name; for shared drives: "{Owner}'s {FolderName}"
	DriveFilterConfig
}

// DriveFilterConfig controls per-drive sync visibility. These options affect
// sync observation and planning only; direct file operations continue to show
// provider truth.
type DriveFilterConfig struct {
	IgnoredDirs    []string `toml:"ignored_dirs,omitempty"`
	IncludedDirs   []string `toml:"included_dirs,omitempty"`
	IgnoredPaths   []string `toml:"ignored_paths,omitempty"`
	IgnoreDotfiles bool     `toml:"ignore_dotfiles,omitempty"`
	// IgnoreJunkFiles is on unless a drive sets it to false (R-2.4.14): editor
	// swap files, OS metadata and database sidecars churn and confuse other
	// devices, and there are no existing users whose files it would hide.
	// It is a pointer so an explicit false survives; read it through
	// JunkFilesIgnored.
	IgnoreJunkFiles *bool `toml:"ignore_junk_files,omitempty"`
	FollowSymlinks  bool  `toml:"follow_symlinks,omitempty"`
	// CrossFilesystems lets sync descend into folders that are mount points
	// for another filesystem. Off by default (R-6.2.15): a disk mounted inside
	// the sync folder that is later not mounted leaves an empty folder, which
	// would otherwise read as every file in it deleted.
	CrossFilesystems bool `toml:"cross_filesystems,omitempty"`
}

// JunkFilesIgnored reports whether bundled junk is excluded: true unless the
// drive explicitly set ignore_junk_files = false.
func (c *DriveFilterConfig) JunkFilesIgnored() bool {
	return c.IgnoreJunkFiles == nil || *c.IgnoreJunkFiles
}

// IsPaused returns whether this drive is currently paused. This is the single
// source of truth for pause state — all callers should use this instead of
// checking Paused/PausedUntil fields directly.
//
// Logic:
//   - Paused nil or false → not paused
//   - Paused true, no PausedUntil → indefinitely paused
//   - Paused true, PausedUntil in the future → timed pause still active
//   - Paused true, PausedUntil in the past → timed pause expired → not paused
//   - Paused true, PausedUntil unparseable → treated as indefinite (safe default)
func (d *Drive) IsPaused(now time.Time) bool {
	if d.Paused == nil || !*d.Paused {
		return false
	}

	// No expiry timestamp → indefinite pause.
	if d.PausedUntil == nil {
		return true
	}

	until, err := time.Parse(time.RFC3339, *d.PausedUntil)
	if err != nil {
		// Unparseable timestamp → treat as indefinite to avoid accidentally
		// resuming a drive with a corrupt config value.
		return true
	}

	return now.Before(until)
}

// PauseExpiry returns when this drive's timed pause runs out. ok is false for
// a drive that is not paused, is paused indefinitely, or carries an
// unparseable paused_until (which IsPaused treats as indefinite). The watch
// arms its wake-up from this, so an expired pause lifts without a reload.
func (d *Drive) PauseExpiry() (until time.Time, ok bool) {
	if d.Paused == nil || !*d.Paused || d.PausedUntil == nil {
		return time.Time{}, false
	}

	until, err := time.Parse(time.RFC3339, *d.PausedUntil)
	if err != nil {
		return time.Time{}, false
	}

	return until, true
}

// CLIOverrides holds values from CLI flags that override config file and
// environment settings. Pointer fields distinguish "not specified" (nil)
// from "explicitly set to zero value" — this matters because --dry-run=false
// is different from not passing --dry-run at all.
type CLIOverrides struct {
	ConfigPath string // --config flag (empty = use default)
	Account    string // --account flag (auth commands)
	Drive      string // --drive flag (drive selection)
	DryRun     *bool  // --dry-run flag
}
