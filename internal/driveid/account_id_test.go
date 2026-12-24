package driveid

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-3.2.6
func TestAccountID_IsTheSameForEverySignInToOneAccount(t *testing.T) {
	t.Parallel()

	first, err := AccountID(DriveTypePersonal, "0123456789ABCDEF")
	require.NoError(t, err)

	// Graph spells a personal account's ID in either case and can drop its
	// leading zero, as it does for drive IDs.
	for _, spelling := range []string{"0123456789ABCDEF", "0123456789abcdef", "123456789ABCDEF"} {
		again, err := AccountID(DriveTypePersonal, spelling)
		require.NoError(t, err)
		assert.Equal(t, first, again, spelling)
	}

	// The names of every section, sign-in file and state database hold this
	// value: another derivation orphans them all.
	assert.Equal(t, "4x4liijxfons", first)
}

// Validates: R-3.2.6
func TestAccountID_TellsAccountsApart(t *testing.T) {
	t.Parallel()

	personal, err := AccountID(DriveTypePersonal, "0123456789abcdef")
	require.NoError(t, err)
	business, err := AccountID(DriveTypeBusiness, "0123456789abcdef")
	require.NoError(t, err)
	other, err := AccountID(DriveTypePersonal, "0123456789abcdee")
	require.NoError(t, err)

	assert.NotEqual(t, personal, business, "the drive type is part of what is hashed")
	assert.NotEqual(t, personal, other)
}

// Validates: R-3.2.6
func TestAccountID_FitsNamesAndGivesNothingAway(t *testing.T) {
	t.Parallel()

	const userID = "00000000-1111-2222-3333-444444444444"
	id, err := AccountID(DriveTypeBusiness, userID)
	require.NoError(t, err)

	assert.Regexp(t, `^[a-z2-7]{12}$`, id)
	assert.NotContains(t, id, "4444", "no part of Graph's user ID is in it")
}

// Validates: R-3.2.6
func TestAccountID_RefusesWhatNamesNoAccount(t *testing.T) {
	t.Parallel()

	_, err := AccountID(DriveTypePersonal, "")
	require.Error(t, err, "an empty user ID would give every account one ID")

	for _, driveType := range []string{DriveTypeSharePoint, DriveTypeShared, "documentLibrary", ""} {
		_, err := AccountID(driveType, "0123456789abcdef")
		require.Error(t, err, driveType)
	}
}

// An address can change and can belong to two accounts, so no ID, wherever it
// is read or built, names its account by one.
//
// Validates: R-3.2.5, R-3.2.6
func TestCanonicalID_RefusesAnAccountThatIsNoID(t *testing.T) {
	t.Parallel()

	for _, account := range []string{
		"user@example.com", "User", "under_score", "a/b", "a.b", "a b", "-a", "a-", "a--b", "", "é",
	} {
		for _, raw := range []string{
			"personal:" + account,
			"business:" + account,
			"sharepoint:" + account + ":marketing:Docs",
			"shared:" + account + ":drive1:item1",
		} {
			_, err := NewCanonicalID(raw)
			require.Error(t, err, raw)
		}

		_, err := Construct(DriveTypePersonal, account)
		require.Error(t, err, account)
		_, err = ConstructSharePoint(account, "marketing", "Docs")
		require.Error(t, err, account)
		_, err = ConstructShared(account, "drive1", "item1")
		require.Error(t, err, account)
	}

	_, err := NewCanonicalID("personal:user@example.com")
	assert.ErrorContains(t, err, `"user@example.com" is not an account ID`)
}
