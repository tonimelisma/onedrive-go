//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-1.1, R-1.2, R-1.3
func TestE2E_FileOpsSmokeCRUD(t *testing.T) {
	registerLogDump(t)

	cfgPath := writeMinimalConfig(t)

	testFolder := fmt.Sprintf("onedrive-go-e2e-smoke-%d", time.Now().UnixNano())
	remoteFolder := "/" + testFolder
	remotePath := remoteFolder + "/smoke.txt"
	content := []byte("fast file-ops smoke\n")

	t.Cleanup(func() {
		cleanupRemoteFolder(t, testFolder)
	})

	_, stderr := runCLIWithConfig(t, cfgPath, nil, "mkdir", remoteFolder)
	assertOutputContains(t, stderr, "Created")

	tmpFile, err := os.CreateTemp("", "e2e-smoke-upload-*")
	require.NoError(t, err)
	defer os.Remove(tmpFile.Name())

	_, err = tmpFile.Write(content)
	require.NoError(t, err)
	require.NoError(t, tmpFile.Close())

	_, stderr = runCLIWithConfig(t, cfgPath, nil, "put", tmpFile.Name(), remotePath)
	assertOutputContains(t, stderr, "Uploaded")
	waitForRemoteFixtureSeedVisible(t, cfgPath, nil, drive, remotePath)

	localPath := filepath.Join(t.TempDir(), "smoke.txt")
	_, stderr = runCLIWithConfig(t, cfgPath, nil, "get", remotePath, localPath)
	assertOutputContains(t, stderr, "Downloaded")

	downloaded := mustReadFile(t, localPath)
	assert.Equal(t, content, downloaded)

	_, stderr = runCLIWithConfig(t, cfgPath, nil, "rm", remotePath)
	assertOutputContains(t, stderr, "Deleted")
	waitForRemoteDeleteDisappearance(t, cfgPath, nil, drive, "smoke.txt", "ls", remoteFolder)
}

// TestE2E_ReservedNameProbe is a one-off live probe (issue #1068), never
// merged: it uploads names that OneDrive's name key makes equal to a reserved
// name while ASCII folding does not, and logs what the service answers. Every
// name goes into one folder the cleanup removes.
func TestE2E_ReservedNameProbe(t *testing.T) {
	registerLogDump(t)

	cfgPath := writeMinimalConfig(t)
	testFolder := fmt.Sprintf("onedrive-go-e2e-probe-%d", time.Now().UnixNano())
	remoteFolder := "/" + testFolder
	t.Cleanup(func() {
		cleanupRemoteFolder(t, testFolder)
		_, stderr, err := runCLIWithConfigAllowError(t, cfgPath, nil, "stat", remoteFolder)
		t.Logf("probe cleanup: stat after rm: err=%v stderr=%q", err, stderr)
	})

	_, stderr := runCLIWithConfig(t, cfgPath, nil, "mkdir", remoteFolder)
	assertOutputContains(t, stderr, "Created")

	src := filepath.Join(t.TempDir(), "probe.txt")
	require.NoError(t, os.WriteFile(src, []byte("probe\n"), 0o600))

	names := []string{
		"con.txt",
		"cons.txt",
		"\uff23\uff2f\uff2e.txt",
		"con\U0001F600.txt",
		"\U0001F600nul.txt",
		"CON\u200d.txt",
		"con\ufe0f.txt",
		"c\u2060on.txt",
		"aux\U0001F600",
		"com1\u200d.txt",
		"lpt\U0001F6001.txt",
		"a_vti_b.txt",
		"a_v\U0001F600ti_b.txt",
		"a_vti\u200d_b.txt",
		"Con.txt",
		"\u0441on.txt",
		"NUL\u180b",
		"aux\u2061.txt",
	}
	summary := []string{}
	for i, name := range names {
		// One folder per name, so no two names can collide under OneDrive's key.
		sub := fmt.Sprintf("%s/n%02d", remoteFolder, i)
		_, stderr := runCLIWithConfig(t, cfgPath, nil, "mkdir", sub)
		assertOutputContains(t, stderr, "Created")
		_, stderr, err := runCLIWithConfigAllowError(t, cfgPath, nil, "put", src, sub+"/"+name)
		verdict := "accepted"
		if err != nil {
			verdict = "refused"
		}
		lines := strings.Split(strings.TrimSpace(stderr), "\n")
		summary = append(summary, fmt.Sprintf("probe-1068: name=%+q verdict=%s last=%+q", name, verdict, lines[len(lines)-1]))
	}
	for i := range names {
		stdout, _, err := runCLIWithConfigAllowError(t, cfgPath, nil, "ls", fmt.Sprintf("%s/n%02d", remoteFolder, i))
		summary = append(summary, fmt.Sprintf("probe-1068: ls n%02d err=%v stdout=%+q", i, err, stdout))
	}
	// Fail on purpose so the lane prints the results.
	t.Errorf("probe results:\n%s", strings.Join(summary, "\n"))
}
