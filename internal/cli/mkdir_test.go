package cli

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Validates: R-1.5.1
func TestMkdirJSONOutput(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	require.NoError(t, writeJSONDocument(&buf, mkdirJSONOutput{Created: "/projects/new-folder", ID: "folder-abc123"}))
	assert.JSONEq(t, `{"created":"/projects/new-folder","id":"folder-abc123"}`, buf.String())
}
