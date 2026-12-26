package config

import (
	"log/slog"
	"os"
)

// Environment variable names for overrides. These form the third layer in the
// four-layer override chain (defaults -> file -> environment -> CLI flags).
const (
	envConfig = "ONEDRIVE_GO_CONFIG"
	envDrive  = "ONEDRIVE_GO_DRIVE"
)

// EnvOverrides holds values derived from environment variables.
// These are resolved by ReadEnvOverrides and passed to ResolveDrive() for
// application in the correct precedence order.
type EnvOverrides struct {
	ConfigPath string // ONEDRIVE_GO_CONFIG: override config file path
	Drive      string // ONEDRIVE_GO_DRIVE: drive selector (canonical ID, display name, or partial match)
}

// ReadEnvOverrides reads environment variables and returns any overrides found.
// This does not modify the Config; callers pass the result to ResolveDrive().
func ReadEnvOverrides(logger *slog.Logger) EnvOverrides {
	configPath := os.Getenv(envConfig)
	drive := os.Getenv(envDrive)

	logger.Debug("reading env overrides",
		"ONEDRIVE_GO_CONFIG_set", configPath != "",
		"ONEDRIVE_GO_DRIVE_set", drive != "",
	)

	return EnvOverrides{
		ConfigPath: configPath,
		Drive:      drive,
	}
}
