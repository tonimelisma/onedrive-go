package logfile

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkFile_Write(b *testing.B) {
	file, err := Open(filepath.Join(b.TempDir(), "bench.log"), Limits{MaxBytes: 20_000_000, Rotations: 4})
	require.NoError(b, err)
	defer func() { require.NoError(b, file.Close()) }()

	record := []byte(strings.Repeat("r", 299) + "\n")
	for b.Loop() {
		_, err := file.Write(record)
		require.NoError(b, err)
	}
}
