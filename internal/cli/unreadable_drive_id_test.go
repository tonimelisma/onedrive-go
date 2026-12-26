package cli

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/multisync"
	syncengine "github.com/tonimelisma/onedrive-go/internal/sync"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncdomain"
)

// The config sections and the catalog that version 0.1.278 leaves after two
// sign-ins and after `drive add` of a SharePoint ID without its site and of one
// without its library, both of which it accepts. `drive remove` takes the two
// sections away and leaves the catalog as it is. %s in the catalog is when the
// accounts are next asked for their identity.
const (
	signedInSectionsOf278 = `["personal:a-example-com"] # a@example.com
sync_dir = "~/OneDrive"

["business:b-example-com"] # b@example.com
sync_dir = "~/OneDrive - Business"
`
	incompleteSectionsOf278 = `
["sharepoint:b-example-com"] # b@example.com
sync_dir = "~/SharePoint"

["sharepoint:b-example-com:site"] # b@example.com
sync_dir = "~/SharePoint - B Example"
`
	catalogOf278 = `{
  "schema_version": 2,
  "accounts": {
    "business:b-example-com": {
      "canonical_id": "business:b-example-com",
      "email": "b@example.com",
      "drive_type": "business",
      "user_id": "user-b",
      "display_name": "B Example",
      "primary_drive_id": "0000000b!drive-b",
      "primary_drive_canonical_id": "business:b-example-com",
      "identity_check_due_at": %[1]q
    },
    "personal:a-example-com": {
      "canonical_id": "personal:a-example-com",
      "email": "a@example.com",
      "drive_type": "personal",
      "user_id": "user-a",
      "display_name": "A Example",
      "primary_drive_id": "00a1b2c3d4e5f607",
      "primary_drive_canonical_id": "personal:a-example-com",
      "identity_check_due_at": %[1]q
    }
  },
  "drives": {
    "business:b-example-com": {
      "canonical_id": "business:b-example-com",
      "drive_type": "business",
      "cached_at": "2026-12-26T01:00:00Z",
      "primary_for_account": true,
      "remote_drive_id": "0000000b!drive-b"
    },
    "personal:a-example-com": {
      "canonical_id": "personal:a-example-com",
      "drive_type": "personal",
      "cached_at": "2026-12-26T01:00:00Z",
      "primary_for_account": true,
      "remote_drive_id": "00a1b2c3d4e5f607"
    },
    "sharepoint:b-example-com": {
      "canonical_id": "sharepoint:b-example-com",
      "drive_type": "sharepoint"
    },
    "sharepoint:b-example-com:site": {
      "canonical_id": "sharepoint:b-example-com:site",
      "drive_type": "sharepoint"
    }
  }
}`
)

// installIncompleteDrivesOf278 writes the catalog of 0.1.278, and its config file
// with sections, whose path it returns.
func installIncompleteDrivesOf278(t *testing.T, sections string) string {
	t.Helper()

	setTestDriveHome(t)
	catalog := fmt.Sprintf(catalogOf278, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	catalogPath := config.CatalogPathForDataDir(config.DefaultDataDir())
	require.NoError(t, os.MkdirAll(filepath.Dir(catalogPath), 0o700))
	require.NoError(t, os.WriteFile(catalogPath, []byte(catalog), 0o600))

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte(sections), 0o600))

	return cfgPath
}

// drivesSynced runs `sync` with the config at cfgPath and returns the ID on
// OneDrive of each drive it hands to the engines.
func drivesSynced(t *testing.T, cfgPath string) (map[string]string, error) {
	t.Helper()

	cc := &CLIContext{Logger: slog.New(slog.DiscardHandler), CfgPath: cfgPath}
	synced := make(map[string]string)
	cc.seams.syncRunOnce = func(
		_ context.Context, _ *config.Holder, drives []*config.ResolvedDrive,
		_ syncdomain.SyncMode, _ syncengine.RunOptions, _ *slog.Logger, _ string,
	) multisync.RunOnceResult {
		for _, drive := range drives {
			synced[drive.CanonicalID.String()] = drive.DriveID.String()
		}

		return multisync.RunOnceResult{}
	}
	err := runSyncCommand(t.Context(), cc, syncCommandOptions{Mode: syncdomain.SyncBidirectional})

	return synced, err
}

// A drive ID that cannot be read, as 0.1.278 stored for an incomplete SharePoint
// ID, costs nobody a sign-in and no other drive its place. Its record in the
// catalog is passed over. Its section in the config is the user's to complete
// or remove, as any section whose name is no drive ID.
//
// Validates: R-3.2.5, R-4.1.4, R-4.1.5
func TestSync_AnIncompleteDriveIDOf278CostsNoOtherDrive(t *testing.T) {
	bothDrives := map[string]string{
		"personal:a-example-com": driveid.New("00a1b2c3d4e5f607").String(),
		"business:b-example-com": driveid.New("0000000b!drive-b").String(),
	}

	t.Run("added", func(t *testing.T) {
		cfgPath := installIncompleteDrivesOf278(t, signedInSectionsOf278+incompleteSectionsOf278)

		_, err := drivesSynced(t, cfgPath)
		require.ErrorContains(t, err, cfgPath)
		for _, section := range []string{"sharepoint:b-example-com", "sharepoint:b-example-com:site"} {
			require.ErrorContains(t, err, fmt.Sprintf("drive section [%q]", section))
		}
		require.ErrorContains(t, err, "correct or complete the ID, or remove the section")
		assert.NotContains(t, err.Error(), "login")

		require.NoError(t, os.WriteFile(cfgPath, []byte(signedInSectionsOf278), 0o600))
		synced, err := drivesSynced(t, cfgPath)
		require.NoError(t, err)
		assert.Equal(t, bothDrives, synced)
	})

	t.Run("added and removed", func(t *testing.T) {
		cfgPath := installIncompleteDrivesOf278(t, signedInSectionsOf278)

		synced, err := drivesSynced(t, cfgPath)
		require.NoError(t, err)
		assert.Equal(t, bothDrives, synced)
	})
}

// Each command says once which records it passed over, until something writes
// the catalog, which leaves them out.
//
// Validates: R-3.2.5, R-4.1.5
func TestMainWithWriters_WarnsOnceOfDriveRecordsPassedOver(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "onedrive-go.log")
	cfgPath := installIncompleteDrivesOf278(t, fmt.Sprintf("log_file = %q\n\n", logPath)+signedInSectionsOf278)
	const warning = "drive records passed over: their names in the catalog are no drive IDs"

	var stdout, stderr bytes.Buffer
	require.Equal(t, exitSuccess, mainWithWriters([]string{"--config", cfgPath, "resume"}, &stdout, &stderr), stderr.String())
	contents := readLogFile(t, logPath)
	require.Equal(t, 1, strings.Count(contents, warning), contents)
	record := logFileRecord(t, contents, warning)
	assert.Equal(t, "WARN", record["level"])
	assert.Equal(t, []any{"sharepoint:b-example-com", "sharepoint:b-example-com:site"}, record["drives"])

	require.NoError(t, config.UpdateCatalog(t.Context(), func(*config.Catalog) error { return nil }))
	require.Equal(t, exitSuccess, mainWithWriters([]string{"--config", cfgPath, "resume"}, &stdout, &stderr), stderr.String())
	assert.Equal(t, 1, strings.Count(readLogFile(t, logPath), warning))
}
