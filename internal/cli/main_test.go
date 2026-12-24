package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// TestMain gives the whole package its own data and config folders: a command
// logs to its data folder unless its config says otherwise, so a test that
// runs one without isolating itself would write to the developer's own logs.
// No test reaches past this machine either: every HTTPS request, a token
// refresh to Microsoft's sign-in service above all, meets a proxy nobody
// serves. Requests to a test's own local servers use no proxy.
//
// Temporary files go into the package's folder too, so the folder a command
// makes for its control socket goes with it. A test that runs this binary
// again, perhaps to be killed, gives it a folder inside its own.
func TestMain(m *testing.M) { os.Exit(runIsolated(m)) }

// testRunNestedEnv tells a test binary that one of the package's tests started
// it, so its temporary folder is already the package's.
const testRunNestedEnv = "ONEDRIVE_GO_TEST_RUN_NESTED"

func runIsolated(m *testing.M) (code int) {
	// The system's temporary folder on macOS is too long a path for a socket.
	if os.Getenv(testRunNestedEnv) == "" {
		if err := os.Setenv("TMPDIR", "/tmp"); err != nil {
			fmt.Fprintln(os.Stderr, "isolate the package's tests:", err)
			return 1
		}
	}

	root, err := os.MkdirTemp("", "odgo-cli-")
	if err != nil {
		fmt.Fprintln(os.Stderr, "create the package's test folder:", err)
		return 1
	}
	defer func() {
		if removeErr := os.RemoveAll(root); removeErr != nil {
			fmt.Fprintln(os.Stderr, "remove the package's test folder:", removeErr)
			code = 1
		}
	}()

	for name, value := range map[string]string{
		testRunNestedEnv: "1", "TMPDIR": root,
		"XDG_DATA_HOME": filepath.Join(root, "data"), "XDG_CONFIG_HOME": filepath.Join(root, "config"),
		"HTTPS_PROXY": "http://127.0.0.1:1", "https_proxy": "http://127.0.0.1:1", "NO_PROXY": "", "no_proxy": "",
	} {
		if err := os.Setenv(name, value); err != nil {
			fmt.Fprintln(os.Stderr, "isolate the package's tests:", err)
			return 1
		}
	}

	return m.Run()
}
