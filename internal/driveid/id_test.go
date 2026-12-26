package driveid

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNew(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "empty string produces zero ID",
			raw:  "",
			want: "",
		},
		{
			name: "15-char personal ID gets zero-padded",
			raw:  "abc123def456789",
			want: "0abc123def456789",
		},
		{
			name: "16-char ID unchanged (already minimum length)",
			raw:  "abc123def4567890",
			want: "abc123def4567890",
		},
		{
			name: "uppercase lowercased",
			raw:  "ABC123DEF4567890",
			want: "abc123def4567890",
		},
		{
			name: "business ID with b! prefix lowercased, no padding",
			raw:  "b!SomeLongBase64",
			want: "b!somelongbase64",
		},
		{
			name: "long business ID stays as-is except lowercase",
			raw:  "b!Q2xF_a9S0k-2mDjR4cZOvH_ABCDEFGHIJKLMNOP",
			want: "b!q2xf_a9s0k-2mdjr4czovh_abcdefghijklmnop",
		},
		{
			name: "short 3-char ID padded to 16",
			raw:  "abc",
			want: "0000000000000abc",
		},
		{
			name: "idempotent - already normalized",
			raw:  "0abc123def456789",
			want: "0abc123def456789",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := New(tt.raw)
			assert.Equal(t, tt.want, got.String())
		})
	}
}

func TestID_IsZero(t *testing.T) {
	tests := []struct {
		name string
		id   ID
		want bool
	}{
		{"zero value struct", ID{}, true},
		{"empty string via New", New(""), true},
		{"non-zero ID", New("abc123def4567890"), false},
		{"padded but non-zero", New("abc"), false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.id.IsZero())
		})
	}
}

func TestID_MarshalText(t *testing.T) {
	id := New("ABC123DEF4567890")

	data, err := id.MarshalText()
	require.NoError(t, err)
	assert.Equal(t, "abc123def4567890", string(data))
}

func TestID_UnmarshalText(t *testing.T) {
	var id ID

	err := id.UnmarshalText([]byte("ABC123DEF4567890"))
	require.NoError(t, err)
	assert.Equal(t, "abc123def4567890", id.String())
}
