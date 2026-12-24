package driveid

import (
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"
)

// accountIDLength is how many base32 characters of the digest an account ID
// keeps: 60 bits, far more than the few accounts one person signs in to need
// to stay apart, and short enough to read and type.
const accountIDLength = 12

// accountIDDomain starts the hashed text, so an account ID equals no other
// digest somebody may have published of the same user ID.
const accountIDDomain = "onedrive-go account"

// AccountID is the permanent ID of the account whose primary drive has
// driveType (personal or business) and whose Graph user ID is userID.
//
// It is derived, so every sign-in to the account gives the same ID, on every
// computer and after a purge, and the config sections, sign-in file and state
// databases named by it fit again. It is a digest, so the names of files and
// the lines of logs that hold it tell nobody the user ID or the address. The
// user ID is normalized like a drive ID (New), because Graph spells both the
// same loose way.
func AccountID(driveType, userID string) (string, error) {
	if driveType != DriveTypePersonal && driveType != DriveTypeBusiness {
		return "", fmt.Errorf("driveid: an account's drive is personal or business, not %q", driveType)
	}

	user := New(userID)
	if user.IsZero() {
		return "", errors.New("driveid: an account ID needs the user ID Microsoft Graph gives the account")
	}

	digest := sha256.Sum256([]byte(strings.Join([]string{accountIDDomain, driveType, user.String()}, "\x00")))

	return strings.ToLower(base32.StdEncoding.EncodeToString(digest[:]))[:accountIDLength], nil
}

// checkAccountID refuses a string that cannot stand for an account in a
// canonical ID: anything but lower-case letters and digits, with single
// hyphens between them. Such a string needs no escaping in a file name, where
// "_" separates it from its neighbors, or in a config section name. An email
// address is not an account ID.
func checkAccountID(s string) error {
	afterHyphen := true
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			afterHyphen = false
		case r == '-' && !afterHyphen:
			afterHyphen = true
		default:
			return fmt.Errorf("%q is not an account ID", s)
		}
	}
	if afterHyphen {
		return fmt.Errorf("%q is not an account ID", s)
	}

	return nil
}
