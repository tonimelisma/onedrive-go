package humanunit

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Validates: R-6.6.19, R-6.6.29
func TestCount_OneIsSingular(t *testing.T) {
	t.Parallel()

	assert.Equal(t, "0 files", Count(0, "file"))
	assert.Equal(t, "1 file", Count(1, "file"))
	assert.Equal(t, "2 folders", Count(2, "folder"))
	assert.Equal(t, "1 retry", Count(1, "retry"))
	assert.Equal(t, "2 retries", Count(2, "retry"))
	assert.Equal(t, "2 days", Count(2, "day"), "a vowel before the y keeps it")
	const sizeAboveInt32 int64 = 5_000_000_000
	assert.Equal(t, "1 byte", Count(int64(1), "byte"))
	assert.Equal(t, "5000000000 bytes", Count(sizeAboveInt32, "byte"))
}
