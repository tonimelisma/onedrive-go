// Package tokenfile handles reading and writing OAuth2 token files. Token
// files store a pure OAuth2 token — no metadata. Both config/ and graph/
// import it, which avoids duplication and breaks the config→graph import
// cycle. It imports no internal package but fsroot, through which every token
// file is read and written, and filelock, through which it is locked; the
// tokenfile-only-fsroot-and-filelock depguard rule holds it to that.
package tokenfile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"

	"golang.org/x/oauth2"

	"github.com/tonimelisma/onedrive-go/internal/fsroot"
)

// ErrNotFound is returned by Load when the token file does not exist.
var ErrNotFound = errors.New("token file not found")

// ErrInvalid is returned by Load when the token file was read and holds no
// login that can be used.
var ErrInvalid = errors.New("no usable login in the token file")

// FilePerms restricts token files to owner-only read/write.
const FilePerms = 0o600

// DirPerms is used when creating the tokens directory.
const DirPerms = 0o700

// File is the on-disk format for token files. Contains only the OAuth token.
// Old bare oauth2.Token files are not supported — re-login is required.
type File struct {
	Token *oauth2.Token `json:"token"`
}

// Load reads a saved token file from disk. Returns the OAuth token.
// Returns ErrNotFound if the file does not exist, ErrInvalid if what it holds
// is no login.
// Old bare oauth2.Token files (without the "token" wrapper) will fail with
// "missing token field" — re-login is required.
func Load(path string) (*oauth2.Token, error) {
	root, name, err := fsroot.OpenPath(path)
	if err != nil {
		return nil, fmt.Errorf("tokenfile: opening token root: %w", err)
	}

	data, err := root.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, ErrNotFound
	}

	if err != nil {
		return nil, fmt.Errorf("tokenfile: reading %s: %w", path, err)
	}

	var tf File

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&tf); err != nil {
		return nil, fmt.Errorf("tokenfile: decoding %s: %w: %w", path, ErrInvalid, err)
	}

	if tf.Token == nil {
		return nil, fmt.Errorf("tokenfile: %s missing token field: %w", path, ErrInvalid)
	}

	if tf.Token.AccessToken == "" && tf.Token.RefreshToken == "" {
		return nil, fmt.Errorf("tokenfile: %s has empty credentials: %w", path, ErrInvalid)
	}

	return tf.Token, nil
}

// Save writes a token file to disk atomically (write-to-temp + rename)
// with 0600 permissions. Never logs token values. Writes only the OAuth
// token — no metadata.
func Save(path string, tok *oauth2.Token) (err error) {
	if tok == nil {
		return errors.New("tokenfile: refusing to save nil token")
	}
	data, err := json.MarshalIndent(File{Token: tok}, "", "  ")
	if err != nil {
		return fmt.Errorf("tokenfile: encoding: %w", err)
	}

	root, name, err := fsroot.OpenPath(path)
	if err != nil {
		return fmt.Errorf("tokenfile: opening managed root: %w", err)
	}

	// AtomicWrite creates the token folder, and any missing one above it,
	// with DirPerms.
	if err := root.AtomicWrite(name, data, FilePerms, DirPerms, ".token-*.tmp"); err != nil {
		return fmt.Errorf("tokenfile: writing token file: %w", err)
	}

	return nil
}

// Delete removes a token file from disk.
// Returns ErrNotFound if the file does not exist.
func Delete(path string) error {
	root, name, err := fsroot.OpenPath(path)
	if err != nil {
		return fmt.Errorf("tokenfile: opening token root: %w", err)
	}

	if err := root.Remove(name); errors.Is(err, fs.ErrNotExist) {
		return ErrNotFound
	} else if err != nil {
		return fmt.Errorf("tokenfile: removing %s: %w", path, err)
	}

	return nil
}
