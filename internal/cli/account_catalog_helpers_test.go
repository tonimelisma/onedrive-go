package cli

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

// Validates: R-3.1.3
func TestCanonicalIDHelpers(t *testing.T) {
	t.Parallel()

	personal := synctest.CanonicalID("personal:b-example-com")
	business := synctest.CanonicalID("business:a-example-com")

	assert.Positive(t, compareCanonicalID(personal, business))
	assert.Negative(t, compareCanonicalID(business, personal))
	assert.Zero(t, compareCanonicalID(personal, personal))
}
