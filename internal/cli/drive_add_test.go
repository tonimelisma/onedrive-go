package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/driveops"
	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

const driveAddTestSharedName = "Shared Folder"

// sharedDriveContextForTest is a command with the config at cfgPath that
// prints to out, and shared as the target of account.
func sharedDriveContextForTest(
	t *testing.T, cfgPath string, out io.Writer, shared, account driveid.CanonicalID,
) (*CLIContext, *sharedTarget) {
	t.Helper()

	return &CLIContext{
		Logger: testDriveLogger(t), CfgPath: cfgPath, OutputWriter: out, StatusWriter: io.Discard,
		Runtime: driveops.NewSessionRuntime("test-agent", testDriveLogger(t)),
	}, &sharedTarget{ID: shared, Account: account, Email: emailForTest(account)}
}

func addSharedDriveForTest(
	t *testing.T, cfgPath string, out io.Writer, shared, account driveid.CanonicalID, name string,
) (driveAddResult, error) {
	t.Helper()

	cc, target := sharedDriveContextForTest(t, cfgPath, out, shared, account)

	return addSharedDrive(t.Context(), cc, target, name)
}

// Validates: R-3.3.5
func TestDriveAdd_RerunCompletesASectionWithoutItsCatalogRecord(t *testing.T) {
	setTestDriveHome(t)

	cid := synctest.CanonicalID("business:add-example-com")
	writeTestTokenFile(t, config.DefaultDataDir(), "token_business_add-example-com.json")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	syncDir := filepath.Join(t.TempDir(), "Business")
	// A section with no catalog record: written by hand, or by an earlier
	// version of the client that wrote the config before the catalog.
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))

	cc, stdout, _ := newJSONCommandContext(cfgPath)
	require.NoError(t, runDriveAddWithContext(t.Context(), cc, []string{cid.String()}))

	// Decoded by field name, so the test also pins the JSON names.
	var got map[string]any
	require.NoError(t, json.Unmarshal(stdout.Bytes(), &got))
	added, ok := got["added"].(bool)
	require.True(t, ok, "added is a JSON boolean")
	assert.False(t, added)
	completed, ok := got["completed"].(bool)
	require.True(t, ok, "completed is a JSON boolean")
	assert.True(t, completed)
	assert.Equal(t, syncDir, got["sync_dir"])

	drive, found := loadCatalogDrive(t, cid)
	require.True(t, found, "the rerun must record the drive in the catalog")
	assert.Equal(t, cid.String(), drive.CanonicalID)

	info, err := os.Stat(syncDir)
	require.NoError(t, err)
	assert.True(t, info.IsDir())
}

// Validates: R-3.3.5
func TestDriveAdd_SharedRerunWritesTheMissingDisplayName(t *testing.T) {
	setTestDriveHome(t)

	ownerCID := synctest.CanonicalID("personal:owner-example-com")
	sharedCID := synctest.CanonicalID("shared:owner-example-com:driveX:itemY")
	writeTestTokenFile(t, config.DefaultDataDir(), "token_personal_owner-example-com.json")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	// A shared section without display_name: written by hand, or by an
	// earlier version of the client that wrote the name in a second step.
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, sharedCID, "~/OneDrive-Shared/"+driveAddTestSharedName))
	seedCatalogDrive(t, sharedCID, nil)

	var out bytes.Buffer
	result, err := addSharedDriveForTest(t, cfgPath, &out, sharedCID, ownerCID, driveAddTestSharedName)
	require.NoError(t, err)
	assert.False(t, result.Added)
	assert.Contains(t, out.String(), "Completed")

	require.FileExists(t, cfgPath)
	cfg, err := config.LoadOrDefault(cfgPath, testDriveLogger(t))
	require.NoError(t, err)
	assert.Equal(t, driveAddTestSharedName, cfg.Drives[sharedCID].DisplayName)
}
