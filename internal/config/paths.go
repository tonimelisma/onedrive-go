package config

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// platformDarwin is runtime.GOOS on macOS, whose default directories differ.
const platformDarwin = "darwin"

// Application directory name used across all platforms.
const appName = "onedrive-go"

// Config file name.
const configFileName = "config.toml"

// Unix socket paths are bounded by sockaddr_un.sun_path. macOS is the tighter
// platform in practice, so long isolated XDG roots use a short hash-based
// runtime path instead of failing bind(2) with EINVAL.
const unixSocketPathSoftLimit = 100

const (
	controlSocketName        = "control.sock"
	runtimeControlSocketName = "sock"
	// runtimeSocketDirPrefix starts the name of the directory in the system's
	// temporary one that holds such a socket.
	runtimeSocketDirPrefix = "odgo-"
)

// xdgRoot is the value of the XDG Base Directory variable name when it is an
// absolute path, and "" when it is unset, empty or relative. The
// specification says relative paths are invalid and should be ignored: a
// relative root would put the client's config or data below whatever folder
// a command happens to run in, while every other reader (a warning that
// names the data folder, a check of the folders the client keeps for itself)
// would name another one.
func xdgRoot(name string) string {
	value := os.Getenv(name)
	if !filepath.IsAbs(value) {
		return ""
	}

	return value
}

// DefaultConfigDir returns the platform-specific directory for config files:
// below XDG_CONFIG_HOME on every platform (enables test isolation), when it is
// absolute (xdgRoot), else ~/Library/Application Support on macOS and
// ~/.config elsewhere. It is empty when neither is known, which CheckFolders
// refuses before a command starts; nothing after it asks again.
func DefaultConfigDir() string {
	return appDir("XDG_CONFIG_HOME", ".config")
}

// DefaultDataDir returns the platform-specific directory for application data
// (state databases, logs, tokens), as DefaultConfigDir does: below
// XDG_DATA_HOME, else ~/Library/Application Support or ~/.local/share.
func DefaultDataDir() string {
	return appDir("XDG_DATA_HOME", filepath.Join(".local", "share"))
}

// appDir is the application's directory below the XDG root in the variable
// xdgName, else below its place in the home folder, which is belowHome
// everywhere but on macOS.
func appDir(xdgName, belowHome string) string {
	if xdg := xdgRoot(xdgName); xdg != "" {
		return filepath.Join(xdg, appName)
	}

	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return ""
	}
	if runtime.GOOS == platformDarwin {
		belowHome = filepath.Join("Library", "Application Support")
	}

	return filepath.Join(home, belowHome, appName)
}

// ErrNoHomeFolder reports that there is no folder to keep the configuration
// or the data in.
var ErrNoHomeFolder = errors.New("cannot tell where to keep the configuration and sign-ins")

// CheckFolders refuses an environment that names no folder for the
// configuration or none for the data: HOME is not set, and neither are the
// XDG roots that would do in its place.
func CheckFolders() error {
	if DefaultConfigDir() != "" && DefaultDataDir() != "" {
		return nil
	}

	return fmt.Errorf("%w: HOME is not set to an absolute path. Set it, "+
		"or set XDG_CONFIG_HOME and XDG_DATA_HOME to absolute paths", ErrNoHomeFolder)
}

// logDirName is the folder of the data directory both logs are kept in.
const logDirName = "logs"

// DefaultLogFilePath is where the log file goes unless log_file names another
// place.
func DefaultLogFilePath() string {
	return filepath.Join(DefaultDataDir(), logDirName, appName+".log")
}

// ActivityLogPath is where the activity log is kept.
func ActivityLogPath() string {
	return filepath.Join(DefaultDataDir(), logDirName, "activity.jsonl")
}

// ErrDevBuildUnsafe reports a development build started without full XDG
// isolation.
var ErrDevBuildUnsafe = errors.New("refusing to run a development build without XDG isolation")

// CheckDevSafe refuses a dev build (version=="dev") that is running without
// full XDG isolation. Partial isolation is unsafe: setting only one of the two
// XDG roots the client reads still leaves config or data operations falling
// back to production paths. A relative root is ignored like an unset one
// (xdgRoot), so it counts as missing. It returns a plain error rather than panicking,
// because anyone who builds from source without the version ldflag gets a dev
// build.
func CheckDevSafe() error {
	var missing []string
	for _, name := range []string{"XDG_DATA_HOME", "XDG_CONFIG_HOME"} {
		if xdgRoot(name) == "" {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}

	return fmt.Errorf("%w, so it cannot touch your real OneDrive settings or data. "+
		"For development, set XDG_DATA_HOME and XDG_CONFIG_HOME to absolute paths (missing: %s), "+
		"for example with 'source scripts/dev-env.sh'. To use it for real, build it with a version as shown "+
		"in README.md under Building from Source",
		ErrDevBuildUnsafe, strings.Join(missing, ", "))
}

// ControlSocketPath returns the Unix-domain control socket path. The socket is
// the single local IPC boundary for daemon status, reload, stop, and perf
// requests.
func ControlSocketPath() (string, error) {
	return ControlSocketPathForDataDir(DefaultDataDir())
}

// ControlSocketPathForDataDir derives the runtime control socket path for a
// resolved data directory. It exists so tests and helpers can share the same
// path-derivation rules as the live runtime instead of copying fallback logic.
func ControlSocketPathForDataDir(dir string) (string, error) {
	candidate := filepath.Join(dir, controlSocketName)
	if len(candidate) <= unixSocketPathSoftLimit {
		return candidate, nil
	}

	sum := sha256.Sum256([]byte(dir))
	fallback := filepath.Join(os.TempDir(), runtimeSocketDirPrefix+hex.EncodeToString(sum[:])[:16], runtimeControlSocketName)
	if len(fallback) <= unixSocketPathSoftLimit {
		return fallback, nil
	}

	return "", fmt.Errorf(
		"resolve control socket path: %q exceeds Unix socket limit %d and fallback %q also exceeds the limit",
		candidate,
		unixSocketPathSoftLimit,
		fallback,
	)
}

// IsRuntimeSocketDir reports whether dir is a directory
// ControlSocketPathForDataDir names for a socket whose data directory's path
// is too long.
func IsRuntimeSocketDir(dir string) bool {
	return filepath.Dir(dir) == filepath.Clean(os.TempDir()) && strings.HasPrefix(filepath.Base(dir), runtimeSocketDirPrefix)
}

// DefaultConfigPath returns the full path to the default config file.
// This is used as the fallback when neither ONEDRIVE_GO_CONFIG nor
// --config is specified.
func DefaultConfigPath() string {
	return filepath.Join(DefaultConfigDir(), configFileName)
}
