package cli

import (
	"bytes"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tonimelisma/onedrive-go/internal/graph"
)

func TestPrintRecycleBinTable_Empty(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, printRecycleBinTable(&buf, nil))
	assert.Equal(t, "Recycle bin is empty\n", buf.String())
}

// OneDrive reports when an item was last modified, not when it was deleted, so
// the listing does not claim the latter.
//
// Validates: R-1.9.1
func TestPrintRecycleBinTable_Items(t *testing.T) {
	t.Parallel()

	items := []graph.Item{
		{
			ID:       "id-1",
			Name:     "deleted-file.txt",
			Size:     1024,
			IsFolder: false,
			ModifiedAt: time.Date(
				2024, 6, 15, 10, 30, 0, 0, time.UTC),
		},
		{
			ID:       "id-2",
			Name:     "deleted-folder",
			IsFolder: true,
			ModifiedAt: time.Date(
				2024, 6, 14, 8, 0, 0, 0, time.UTC),
		},
	}

	var buf bytes.Buffer
	require.NoError(t, printRecycleBinTable(&buf, items))
	output := buf.String()

	assert.Contains(t, output, "NAME")
	assert.Contains(t, output, "SIZE")
	assert.Contains(t, output, "TYPE")
	assert.Contains(t, output, "MODIFIED")
	assert.NotContains(t, output, "DELETED")
	assert.Contains(t, output, "ID")
	assert.Contains(t, output, "deleted-file.txt")
	assert.Contains(t, output, "file")
	assert.Contains(t, output, "deleted-folder")
	assert.Contains(t, output, "folder")
	assert.Contains(t, output, "id-1")
}

// OneDrive can leave out what a deleted item was.
//
// Validates: R-1.9.6
func TestPrintRecycleBin_AnItemOfUnknownKindIsNoFile(t *testing.T) {
	t.Parallel()

	items := []graph.Item{{ID: "id-1", Name: "bare", TypeFacetMissing: true}}
	var table, doc bytes.Buffer
	require.NoError(t, printRecycleBinTable(&table, items))
	require.NoError(t, printRecycleBinJSON(&doc, items))

	assert.Regexp(t, `bare +0 B +unknown `, table.String())
	assert.Contains(t, doc.String(), `"type": "unknown"`)
}

// Validates: R-1.9.4
func TestPrintRecycleBinJSON(t *testing.T) {
	t.Parallel()

	items := []graph.Item{
		{
			ID:       "id-1",
			Name:     "file.txt",
			Size:     512,
			IsFolder: false,
			ModifiedAt: time.Date(
				2024, 6, 15, 10, 30, 0, 0, time.UTC),
		},
	}

	var buf bytes.Buffer
	err := printRecycleBinJSON(&buf, items)
	require.NoError(t, err)

	output := buf.String()
	assert.Contains(t, output, `"name": "file.txt"`)
	assert.Contains(t, output, `"id": "id-1"`)
	assert.Contains(t, output, `"type": "file"`)
	assert.Contains(t, output, `"modified": "2024-06-15T10:30:00Z"`)
	assert.NotContains(t, output, `"deleted"`)
}

func TestNewRecycleBinCmd_EmptyRequiresConfirm(t *testing.T) {
	t.Parallel()

	cmd := newRecycleBinCmd()
	emptySub, _, err := cmd.Find([]string{"empty"})
	require.NoError(t, err)
	assert.NotNil(t, emptySub.Flags().Lookup("confirm"))
}

func TestPrintRecycleBinJSON_Empty(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	err := printRecycleBinJSON(&buf, nil)
	require.NoError(t, err)
	assert.Contains(t, buf.String(), "[]")
}

// Validates: R-1.9.4
func TestRecycleBinRestoreJSONOutput(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, writeJSONDocument(&buf, recycleBinJSONItem{
		ID: "item-1", Name: "recovered.txt", Size: 2048, Type: "file", Modified: "2024-06-15T10:30:00Z",
	}))
	assert.JSONEq(t, `{"id":"item-1","name":"recovered.txt","size":2048,"type":"file","modified":"2024-06-15T10:30:00Z"}`, buf.String())
}
