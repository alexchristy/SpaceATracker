package match_test

import (
	"testing"

	"github.com/alexchristy/SpaceATracker/internal/match"
)

func TestAny(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		targets []string
		want    bool
	}{
		{
			name:  "empty string",
			input: "",
			targets: []string{
				"target1",
				"target2",
			},
			want: false,
		},
		{
			name:    "empty targets",
			input:   "this is a string",
			targets: []string{},
			want:    false,
		},
		{
			name:  "finds targets",
			input: "this is a string",
			targets: []string{
				"this",
				"string",
			},
			want: true,
		},
		{
			name:  "finds case insenstive targets",
			input: "This Is A String",
			targets: []string{
				"this",
				"string",
			},
			want: true,
		},
		{
			name:  "contains no targets",
			input: "come down and waste away with me",
			targets: []string{
				"this",
				"string",
			},
			want: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := match.Any(tt.input, tt.targets)
			if got != tt.want {
				t.Errorf("match.Any(%v) = %v, want %v", tt.input, got, tt.want)
			}
		})
	}
}
