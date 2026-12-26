package config

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

func TestCatalogDriveFields_RoundTripPersonal(t *testing.T) {
	setTestDataDir(t)
	cid := driveid.MustCanonicalID("personal:alice-outlook-com")

	seedCatalogDrive(t, cid, func(drive *CatalogDrive) {
		drive.RemoteDriveID = "abc123"
	})

	loaded, found := loadCatalogDrive(t, cid)
	require.True(t, found)
	assert.Equal(t, "abc123", loaded.RemoteDriveID)
}

func TestCatalogDriveFields_RoundTripSharePoint(t *testing.T) {
	setTestDataDir(t)
	cid := driveid.MustCanonicalID("sharepoint:bob-contoso-com:marketing:Docs")

	seedCatalogDrive(t, cid, func(drive *CatalogDrive) {
		drive.RemoteDriveID = "sp789"
	})

	loaded, found := loadCatalogDrive(t, cid)
	require.True(t, found)
	assert.Equal(t, "sp789", loaded.RemoteDriveID)
}

func TestCatalogDriveFields_RoundTripShared(t *testing.T) {
	setTestDataDir(t)
	cid := driveid.MustCanonicalID("shared:alice-outlook-com:b!abc123:01DEFGH")

	seedCatalogDrive(t, cid, func(drive *CatalogDrive) {
		drive.RemoteDriveID = "b!abc123"
	})

	loaded, found := loadCatalogDrive(t, cid)
	require.True(t, found)
	assert.Equal(t, "b!abc123", loaded.RemoteDriveID)
}

func TestCatalogDrive_NotFound(t *testing.T) {
	setTestDataDir(t)
	cid := driveid.MustCanonicalID("personal:nobody-example-com")

	drive, found := loadCatalogDrive(t, cid)
	assert.False(t, found)
	assert.Empty(t, drive)
}

func TestCatalogDrive_Overwrites(t *testing.T) {
	setTestDataDir(t)
	cid := driveid.MustCanonicalID("personal:alice-outlook-com")

	seedCatalogDrive(t, cid, func(drive *CatalogDrive) {
		drive.RemoteDriveID = "old"
	})
	seedCatalogDrive(t, cid, func(drive *CatalogDrive) {
		drive.RemoteDriveID = "new"
	})

	loaded, found := loadCatalogDrive(t, cid)
	require.True(t, found)
	assert.Equal(t, "new", loaded.RemoteDriveID)
}

func TestCatalogDrive_CreatesDirectory(t *testing.T) {
	setTestDataDir(t)
	cid := driveid.MustCanonicalID("personal:alice-outlook-com")

	seedCatalogDrive(t, cid, func(drive *CatalogDrive) {
		drive.RemoteDriveID = "d123"
	})

	_, statErr := os.Stat(CatalogPathForDataDir(DefaultDataDir()))
	require.NoError(t, statErr)

	loaded, found := loadCatalogDrive(t, cid)
	require.True(t, found)
	assert.Equal(t, "d123", loaded.RemoteDriveID)
}
