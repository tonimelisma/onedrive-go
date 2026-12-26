package syncdomain

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-6.5.3
//
// Item types are stored as TEXT: each member writes its name and parses back
// as itself; another name is refused, and a value outside the enum names its
// number.
func TestItemType_StoredNamesRoundTrip(t *testing.T) {
	t.Parallel()

	for member, name := range map[ItemType]string{ItemTypeFile: "file", ItemTypeFolder: "folder", ItemTypeRoot: "root"} {
		assert.Equal(t, name, member.String())
		parsed, err := ParseItemType(name)
		require.NoError(t, err, name)
		assert.Equal(t, member, parsed, name)
	}
	assert.Equal(t, "ItemType(99)", ItemType(99).String())
	_, err := ParseItemType("unknown")
	require.ErrorContains(t, err, `unknown item type "unknown"`)
}

// Validates: R-6.5.3
//
// The names are what logs and status print.
func TestEnumStrings_AreTheLoggedNames(t *testing.T) {
	t.Parallel()

	for value, name := range map[fmt.Stringer]string{
		SyncBidirectional: "bidirectional", SyncDownloadOnly: "download-only", SyncUploadOnly: "upload-only",
	} {
		assert.Equal(t, name, value.String())
	}
}
