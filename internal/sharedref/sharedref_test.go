package sharedref

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParse(t *testing.T) {
	ref, err := Parse("shared:alice@example.com:b!AbC123:01DEF456")
	require.NoError(t, err)

	assert.Equal(t, "alice@example.com", ref.AccountEmail)
	assert.Equal(t, "b!AbC123", ref.RemoteDriveID)
	assert.Equal(t, "01DEF456", ref.RemoteItemID)
	assert.Equal(t, "shared:alice@example.com:b!AbC123:01DEF456", ref.String())
}

func TestParse_Invalid(t *testing.T) {
	testCases := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "missing prefix",
			input: "alice@example.com:b!abc123:01DEF456",
			want:  "must start with",
		},
		{
			name:  "too few parts",
			input: "shared:alice@example.com:b!abc123",
			want:  "must be",
		},
		{
			name:  "empty email",
			input: "shared::b!abc123:01DEF456",
			want:  "recipient email",
		},
		{
			name:  "empty drive id",
			input: "shared:alice@example.com::01DEF456",
			want:  "remote drive ID",
		},
		{
			name:  "empty item id",
			input: "shared:alice@example.com:b!abc123:",
			want:  "remote item ID",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ref, err := Parse(tc.input)
			require.Error(t, err)
			assert.True(t, ref.IsZero())
			assert.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestString_Zero(t *testing.T) {
	assert.Empty(t, Ref{}.String())
}

// Validates: R-6.6.42
func TestRedactLinks_KeepsOnlyTheHostOfALink(t *testing.T) {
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
		{"selector", "shared:alice@example.com:b!abc:01DEF", "shared:alice@example.com:b!abc:01DEF"},
		{"path", "/Documents/report.pdf", "/Documents/report.pdf"},
		{"bare host", "https://1drv.ms", "https://1drv.ms"},
		{"empty", "", ""},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactLinks(tc.input)
			assert.Equal(t, tc.want, got)
			assert.NotContains(t, got, "Secret")
		})
	}
}
