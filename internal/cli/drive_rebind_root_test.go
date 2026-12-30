package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/config"
	"github.com/tonimelisma/onedrive-go/internal/driveid"
	"github.com/tonimelisma/onedrive-go/internal/sync/syncstore"
)

// Validates: R-6.2.12
func TestRunDriveRebindRoot_RequiresDrive(t *testing.T) {
	setTestDriveHome(t)

	cc := &CLIContext{
		Logger:       testDriveLogger(t),
		OutputWriter: &bytes.Buffer{},
		StatusWriter: &bytes.Buffer{},
		CfgPath:      filepath.Join(t.TempDir(), "config.toml"),
	}

	err := runDriveRebindRootWithInput(t.Context(), cc, bytes.NewBufferString(""), true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--drive is required")
}

// Validates: R-4.8.6
func TestRunDriveRebindRoot_ADriveWithoutASyncDirSaysHowToGiveItOne(t *testing.T) {
	setTestDriveHome(t)

	cid := driveid.MustCanonicalID("personal:rebind-no-folder-example-com")
	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("[\""+cid.String()+"\"]\n"), 0o600))
	cc := newCommandContext(&bytes.Buffer{}, cfgPath)
	cc.Flags.Drive = []string{cid.String()}

	err := runDriveRebindRootWithInput(t.Context(), cc, strings.NewReader(""), true)

	require.EqualError(t, err, (&config.NoSyncDirError{Drive: cid}).Error())
	require.ErrorContains(t, err, "onedrive-go drive add "+cid.String())
}

// Validates: R-6.2.12
func TestRunDriveRebindRoot_KeepsStateAndReportsRebind(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:rebind-example-com")
	syncDir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(syncDir, "a.txt"), []byte("a"), 0o600))
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, syncDir))

	statePath := config.DriveStatePath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	store, err := syncstore.NewSyncStore(t.Context(), statePath, testDriveLogger(t))
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{Drive: []string{cid.String()}},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      cfgPath,
	}

	require.NoError(t, runDriveRebindRootWithInput(t.Context(), cc, bytes.NewBufferString(""), true))
	assert.Contains(t, out.String(),
		"Sync state for "+cid.String()+" remembers 0 files; "+syncDir+" holds 1 file now.\n")
	assert.Contains(t, out.String(), "will use the folder now at its sync path")
	assert.FileExists(t, statePath, "rebinding keeps the sync state")
}

// Validates: R-6.2.12
func TestConfirmRebindRootIntent_CountsOneFileInTheSingular(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	require.NoError(t, confirmRebindRootIntent(bytes.NewBufferString(""), &out, "personal:rebind-example-com",
		"/home/user/OneDrive", 1, 1, true))

	assert.Equal(t, "Sync state for personal:rebind-example-com remembers 1 file; /home/user/OneDrive holds 1 file now.\n",
		out.String())
}

// Validates: R-6.2.12
func TestRunDriveRebindRoot_RefusesLiveSyncOwner(t *testing.T) {
	cc := liveSyncOwnerContext(t, "personal:rebind-example-com")

	err := runDriveRebindRootWithInput(t.Context(), cc, bytes.NewBufferString(""), true)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot rebind the sync folder while a sync owner is active")
}

// Validates: R-6.2.12
func TestRunDriveRebindRoot_RequiresConfirmationWithoutYes(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:rebind-example-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, t.TempDir()))
	statePath := config.DriveStatePath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	store, err := syncstore.NewSyncStore(t.Context(), statePath, testDriveLogger(t))
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{Drive: []string{cid.String()}},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      cfgPath,
	}

	err = runDriveRebindRootWithInput(t.Context(), cc, bytes.NewBufferString("REBIND\n"), false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "requires confirmation")
	assert.Contains(t, out.String(), "remembers 0 files", "the counts are shown before asking")
}

// Validates: R-6.2.12
func TestRunDriveRebindRoot_UnreadableStateStillRebindsWithYes(t *testing.T) {
	setTestDriveHome(t)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:rebind-example-com")
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, t.TempDir()))
	statePath := config.DriveStatePath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	require.NoError(t, os.WriteFile(statePath, []byte("not a sqlite database"), 0o600))

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{Drive: []string{cid.String()}},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      cfgPath,
	}

	err := runDriveRebindRootWithInput(t.Context(), cc, bytes.NewBufferString(""), true)
	assert.Contains(t, out.String(), "remembers an unknown number of files")
	if err != nil {
		assert.NotContains(t, err.Error(), "read sync state", "an unreadable count must not block the rebind")
	}
}

// A sync_dir written as "~/..." (the form `login` writes) is expanded before
// the folder is counted; unexpanded it read as an absent, empty folder.
//
// Validates: R-6.2.12
func TestRunDriveRebindRoot_CountsFilesInATildeSyncDir(t *testing.T) {
	setTestDriveHome(t)
	home := t.TempDir()
	t.Setenv("HOME", home)

	cfgPath := filepath.Join(t.TempDir(), "config.toml")
	cid := driveid.MustCanonicalID("personal:tilde-example-com")
	require.NoError(t, os.MkdirAll(filepath.Join(home, "sync", "sub"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(home, "sync", "a.txt"), []byte("a"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(home, "sync", "sub", "b.txt"), []byte("b"), 0o600))
	require.NoError(t, config.AppendDriveSectionForTest(t.Context(), cfgPath, cid, "~/sync"))

	statePath := config.DriveStatePath(cid)
	require.NoError(t, os.MkdirAll(filepath.Dir(statePath), 0o700))
	store, err := syncstore.NewSyncStore(t.Context(), statePath, testDriveLogger(t))
	require.NoError(t, err)
	require.NoError(t, store.Close(t.Context()))

	var out bytes.Buffer
	cc := &CLIContext{
		Flags:        CLIFlags{Drive: []string{cid.String()}},
		Logger:       testDriveLogger(t),
		OutputWriter: &out,
		StatusWriter: &out,
		CfgPath:      cfgPath,
	}

	require.NoError(t, runDriveRebindRootWithInput(t.Context(), cc, bytes.NewBufferString(""), true))
	assert.Contains(t, out.String(), "holds 2 files now")
	assert.Contains(t, out.String(), "; ~/sync holds", "the folder is shown as the config writes it")
}
