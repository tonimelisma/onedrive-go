package syncdomain

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/tonimelisma/onedrive-go/internal/driveid"
)

// Validates: R-2.10.11, R-6.8.4, R-6.8.12, R-6.8.13
func TestAction_ThrottleTargetKey(t *testing.T) {
	t.Parallel()

	driveID := driveid.New("0000000000000001")

	tests := []struct {
		name   string
		action *Action
		want   string
	}{
		{
			name:   "nil action",
			action: nil,
			want:   "",
		},
		{
			name: "uses action drive id",
			action: &Action{
				DriveID: driveID,
			},
			want: throttleDriveParam(driveID),
		},
		{
			name:   "zero value action",
			action: &Action{},
			want:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, tt.action.ThrottleTargetKey())
		})
	}
}
