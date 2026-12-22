package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIsSelfReference(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		sourceID string
		dest     destInfo
		want     bool
	}{
		{
			name:     "same ID",
			sourceID: "item-1",
			dest:     destInfo{existingID: "item-1"},
			want:     true,
		},
		{
			name:     "different ID",
			sourceID: "item-1",
			dest:     destInfo{existingID: "item-2"},
			want:     false,
		},
		{
			name:     "no existing ID",
			sourceID: "item-1",
			dest:     destInfo{existingID: ""},
			want:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isSelfReference(tt.sourceID, tt.dest))
		})
	}
}

func TestSelfCopyReturnsEarly(t *testing.T) {
	// cp --force file.txt file.txt should error, not proceed to CopyItem
	// which would fail with conflict or create an unwanted duplicate.
	t.Parallel()

	dest := destInfo{parentID: "p1", newName: "file.txt", existingID: "item-1"}
	assert.True(t, isSelfReference("item-1", dest))

	err := checkSelfCopy("item-1", dest)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot copy")
}

// Validates: R-1.8.1
func TestCpJSONOutput(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, writeJSONDocument(&buf, cpJSONOutput{Source: "/docs/report.pdf", Destination: "/backup/report.pdf", ID: "item-789"}))
	assert.JSONEq(t, `{"source":"/docs/report.pdf","destination":"/backup/report.pdf","id":"item-789"}`, buf.String())
}
