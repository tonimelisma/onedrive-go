package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Validates: R-2.11.11
func TestTruncateUTF8_CutsAtABoundaryAndNeverEmpties(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		n    int
		want string
	}{
		{name: "fits", in: "abc", n: 5, want: "abc"},
		{name: "ascii", in: "abcdef", n: 3, want: "abc"},
		{name: "inside a rune", in: "a\u65e5b", n: 2, want: "a"},
		{name: "invalid byte before the cut", in: "a\xffbcdef", n: 4, want: "a\xffbc"},
		{name: "first rune longer than n", in: "\u65e5\u672c", n: 1, want: "\u65e5"},
		{name: "no room at all", in: "abc", n: 0, want: "a"},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, TruncateUTF8(tt.in, tt.n), tt.name)
	}
}
