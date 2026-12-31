package config

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/synctest"
)

func TestDefaultDisplayName_Personal(t *testing.T) {
	cid := synctest.CanonicalID("personal:me-outlook-com")
	assert.Equal(t, "me@outlook.com", DefaultDisplayName(cid, emailForTest(cid)))
}

func TestDefaultDisplayName_Business(t *testing.T) {
	cid := synctest.CanonicalID("business:alice-contoso-com")
	assert.Equal(t, "alice@contoso.com", DefaultDisplayName(cid, emailForTest(cid)))
}

func TestDefaultDisplayName_SharePoint(t *testing.T) {
	cid := synctest.CanonicalID("sharepoint:alice-contoso-com:marketing:Docs")
	assert.Equal(t, "marketing / Docs", DefaultDisplayName(cid, emailForTest(cid)))
}

func TestDefaultDisplayName_Shared(t *testing.T) {
	cid := synctest.CanonicalID("shared:me-outlook-com:b!TG9yZW0:01ABCDEF")
	name := DefaultDisplayName(cid, emailForTest(cid))
	// Fallback when display_name is not stored in config.
	assert.Equal(t, "Shared from me@outlook.com", name)
}
