package tokenfile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/tonimelisma/onedrive-go/internal/localpath"
)

func testToken() *oauth2.Token {
	return &oauth2.Token{
		AccessToken:  "access-test",
		RefreshToken: "refresh-test",
		TokenType:    "Bearer",
		Expiry:       time.Now().Add(time.Hour),
	}
}

// --- Load tests ---

// Validates: R-3.1
func TestLoad_FileNotFound(t *testing.T) {
	tok, err := Load("/nonexistent/path/token.json")
	assert.Nil(t, tok)
	assert.ErrorIs(t, err, ErrNotFound)
}

// Validates: R-3.1
func TestLoad_ValidFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	expiry := time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	original := &oauth2.Token{
		AccessToken:  "access-123",
		RefreshToken: "refresh-456",
		TokenType:    "Bearer",
		Expiry:       expiry,
	}

	require.NoError(t, Save(path, original))

	tok, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "access-123", tok.AccessToken)
	assert.Equal(t, "refresh-456", tok.RefreshToken)
	assert.Equal(t, "Bearer", tok.TokenType)
	assert.True(t, tok.Expiry.Equal(expiry))
}

// Validates: R-3.1
func TestLoad_BareTokenRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	// Write a bare oauth2.Token without the "token" wrapper — rejected as
	// unknown fields.
	require.NoError(t, os.WriteFile(path, []byte(`{"access_token":"old","refresh_token":"old"}`), 0o600))

	tok, err := Load(path)
	assert.Nil(t, tok)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "decoding")
}

// Validates: R-3.1
func TestLoad_InvalidJSON(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	require.NoError(t, os.WriteFile(path, []byte(`{not json}`), 0o600))

	tok, err := Load(path)
	assert.Nil(t, tok)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "decoding")
}

// Validates: R-3.1
func TestLoad_EmptyCredentials(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	// Write a token file with the wrapper but empty credentials.
	require.NoError(t, os.WriteFile(path, []byte(`{"token":{"token_type":"Bearer"}}`), 0o600))

	tok, err := Load(path)
	assert.Nil(t, tok)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "empty credentials")
}

// Validates: R-3.1
func TestLoad_RejectsUnknownKeys(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	// JSON with extra unknown keys alongside the token. Load should reject
	// the file — token files must contain only the "token" key.
	content := `{
		"token": {
			"access_token": "access-extra",
			"refresh_token": "refresh-extra",
			"token_type": "Bearer"
		},
		"extra_field": {
			"key": "value"
		}
	}`
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))

	tok, err := Load(path)
	assert.Nil(t, tok)
	require.ErrorIs(t, err, ErrInvalid)
	assert.Contains(t, err.Error(), "decoding")
}

// --- Save tests ---

// Validates: R-3.1
func TestSave_CreatesDirectory(t *testing.T) {
	dir := t.TempDir()
	nested := filepath.Join(dir, "sub", "dir", "token.json")

	err := Save(nested, testToken())
	require.NoError(t, err)

	info, err := os.Stat(nested)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(FilePerms), info.Mode().Perm())

	for _, created := range []string{filepath.Join(dir, "sub"), filepath.Dir(nested)} {
		dirInfo, dirErr := os.Stat(created)
		require.NoError(t, dirErr)
		assert.Equal(t, os.FileMode(DirPerms), dirInfo.Mode().Perm(), "a token folder the save creates is owner-only: %s", created)
	}
}

func TestSave_FilePermissions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	require.NoError(t, Save(path, testToken()))

	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(FilePerms), info.Mode().Perm())
}

// Validates: R-3.1
func TestSave_InvalidParentDirectory(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	require.NoError(t, os.WriteFile(blocker, []byte("not a directory"), 0o600))

	err := Save(filepath.Join(blocker, "token.json"), testToken())
	require.Error(t, err)
	assert.Contains(t, err.Error(), "creating root directory")
}

// Validates: R-3.1
func TestSave_RoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	expiry := time.Date(2099, 6, 15, 12, 0, 0, 0, time.UTC)
	original := &oauth2.Token{
		AccessToken:  "access",
		RefreshToken: "refresh",
		TokenType:    "Bearer",
		Expiry:       expiry,
	}

	require.NoError(t, Save(path, original))

	tok, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, original.AccessToken, tok.AccessToken)
	assert.Equal(t, original.RefreshToken, tok.RefreshToken)
	assert.True(t, tok.Expiry.Equal(expiry))
}

// Validates: R-3.1
//
// Saving over a sign-in replaces it whole and leaves no temporary file.
func TestSave_ReplacesTheFileAndLeavesNoTempFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")
	require.NoError(t, Save(path, &oauth2.Token{AccessToken: "first", RefreshToken: "r1"}))

	require.NoError(t, Save(path, &oauth2.Token{AccessToken: "second", RefreshToken: "r2"}))

	tok, err := Load(path)
	require.NoError(t, err)
	assert.Equal(t, "second", tok.AccessToken)
	assert.Equal(t, "r2", tok.RefreshToken)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	assert.Len(t, entries, 1)
}

// Validates: R-3.1
func TestSave_ReadOnlyDirectory(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root bypasses permission checks")
	}
	dir := t.TempDir()
	require.NoError(t, os.Chmod(dir, 0o500)) //nolint:gosec // a directory needs its execute bit
	t.Cleanup(func() { assert.NoError(t, os.Chmod(dir, DirPerms)) })

	err := Save(filepath.Join(dir, "token.json"), testToken())

	require.Error(t, err)
	assert.Contains(t, err.Error(), "creating temp file")
}

// Validates: R-3.1
func TestLoad_ADirectoryIsAReadError(t *testing.T) {
	_, err := Load(t.TempDir())

	require.Error(t, err)
	require.NotErrorIs(t, err, ErrNotFound)
	assert.Contains(t, err.Error(), "tokenfile: reading")
}

// Validates: R-3.1
func TestSave_NilToken(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	err := Save(path, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "refusing to save nil token")
}

// Validates: R-3.1
func TestSave_NoMetaInOutput(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	require.NoError(t, Save(path, testToken()))

	data, err := localpath.ReadFile(path)
	require.NoError(t, err)

	// Verify no "meta" key in the output JSON.
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	_, hasMeta := raw["meta"]
	assert.False(t, hasMeta, "saved token file should not contain a meta key")
}

// Validates: R-3.1.3, R-3.1.4
func TestDelete_RemovesFile(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")

	require.NoError(t, Save(path, testToken()))
	require.NoError(t, Delete(path))

	_, err := localpath.Stat(path)
	require.Error(t, err)
	assert.ErrorIs(t, err, os.ErrNotExist)
}

// Validates: R-3.1.3, R-3.1.4
func TestDelete_FileNotFound(t *testing.T) {
	t.Parallel()

	err := Delete(filepath.Join(t.TempDir(), "missing-token.json"))
	require.Error(t, err)
	assert.ErrorIs(t, err, ErrNotFound)
}
