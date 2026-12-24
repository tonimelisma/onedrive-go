package sharelink

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Validates: R-6.6.42
func TestRedact_KeepsOnlyTheHostOfALink(t *testing.T) {
	testCases := []struct {
		name, input, want string
	}{
		{"short link", "https://1drv.ms/u/s!Secret", "https://1drv.ms/[REDACTED]"},
		{"tenant link with a key", "https://contoso.sharepoint.com/:w:/g/Secret?e=Secret", "https://contoso.sharepoint.com/[REDACTED]"},
		{"host with a query only", "https://onedrive.live.com?authkey=Secret", "https://onedrive.live.com/[REDACTED]"},
		{"upper-case scheme", "HTTPS://1drv.ms/u/Secret", "HTTPS://1drv.ms/[REDACTED]"},
		{"link cleaned as a path", `reading "/https:/1drv.ms/u/Secret": not found`, `reading "/https://1drv.ms/[REDACTED]": not found`},
		{"link without its scheme", "1drv.ms/u/s!Secret", "1drv.ms/[REDACTED]"},
		{"two links in one text", "https://a.example/Secret and wss://b.example/Secret", "https://a.example/[REDACTED] and wss://b.example/[REDACTED]"},
		{"credentials in the address", "https://user:Secret@host.example/x", "https://host.example/[REDACTED]"},
		{"shared item ID", "shared:4x4liijxfons:b!abc:01DEF", "shared:4x4liijxfons:b!abc:01DEF"},
		{"path", "/Documents/report.pdf", "/Documents/report.pdf"},
		{"bare host", "https://1drv.ms", "https://1drv.ms"},
		{"empty", "", ""},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := Redact(tc.input)
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, "Secret")
		})
	}
}
