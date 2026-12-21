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
func TestMain(m *testing.M) { os.Exit(runIsolated(m)) }

func runIsolated(m *testing.M) (code int) {
	root, err := os.MkdirTemp("", "onedrive-go-cli-test-")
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

	for name, dir := range map[string]string{"XDG_DATA_HOME": "data", "XDG_CONFIG_HOME": "config"} {
		if err := os.Setenv(name, filepath.Join(root, dir)); err != nil {
			fmt.Fprintln(os.Stderr, "isolate the package's tests:", err)
			return 1
		}
	}

	return m.Run()
}
