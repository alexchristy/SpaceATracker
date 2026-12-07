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
			name:  "finds case-insensitive targets",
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
				t.Errorf("match.Any(%q, %q) = %v, want %v", tt.input, tt.targets, got, tt.want)
			}
		})
	}
}

func TestAnySuffix(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		input   string
		targets []string
		want    bool
	}{
		{
			name:    "empty input",
			input:   "",
			targets: []string{"terminal"},
			want:    false,
		},
		{
			name:    "empty targets",
			input:   "Ramstein Passenger Terminal",
			targets: []string{},
			want:    false,
		},
		{
			name:    "nil targets",
			input:   "Ramstein Passenger Terminal",
			targets: nil,
			want:    false,
		},
		{
			name:    "matches exact lowercase suffix",
			input:   "ramstein passenger terminal",
			targets: []string{"center", "terminal"},
			want:    true,
		},
		{
			name:    "matches case-insensitive input",
			input:   "Ramstein Passenger TERMINAL",
			targets: []string{"terminal"},
			want:    true,
		},
		{
			name:    "matches case-insensitive target",
			input:   "ramstein passenger terminal",
			targets: []string{"TERMINAL"},
			want:    true,
		},
		{
			name:    "matches entire input",
			input:   "terminal",
			targets: []string{"terminal"},
			want:    true,
		},
		{
			name:    "target at start not suffix",
			input:   "terminal passenger center",
			targets: []string{"terminal"},
			want:    false,
		},
		{
			name:    "target in middle not suffix",
			input:   "passenger terminal center",
			targets: []string{"terminal"},
			want:    false,
		},
		{
			name:    "target longer than input",
			input:   "term",
			targets: []string{"terminal"},
			want:    false,
		},
		{
			name:    "no matching suffix",
			input:   "Ramstein Passenger Center",
			targets: []string{"terminal", "gateway"},
			want:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := match.AnySuffix(tt.input, tt.targets)
			if got != tt.want {
				t.Errorf("match.AnySuffix(%q, %q) = %v, want %v", tt.input, tt.targets, got, tt.want)
			}
		})
	}
}

func TestDelimitedToken(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		identifier  string
		targetToken string
		delimiter   string
		want        bool
	}{
		{
			name:        "token in middle",
			identifier:  "mcas_iwakuni_error_page",
			targetToken: "error",
			delimiter:   "_",
			want:        true,
		},
		{
			name:        "token at start",
			identifier:  "error_page_2026",
			targetToken: "error",
			delimiter:   "_",
			want:        true,
		},
		{
			name:        "token at end",
			identifier:  "mcas_iwakuni_error",
			targetToken: "error",
			delimiter:   "_",
			want:        true,
		},
		{
			name:        "single token matches without delimiter",
			identifier:  "error",
			targetToken: "error",
			delimiter:   "_",
			want:        true,
		},
		{
			name:        "single token does not match",
			identifier:  "page",
			targetToken: "error",
			delimiter:   "_",
			want:        false,
		},
		{
			name:        "target absent",
			identifier:  "mcas_iwakuni_page_2026",
			targetToken: "error",
			delimiter:   "_",
			want:        false,
		},
		{
			name:        "substring of token does not match",
			identifier:  "mcas_myerror_page",
			targetToken: "error",
			delimiter:   "_",
			want:        false,
		},
		{
			name:        "case-sensitive mismatch",
			identifier:  "mcas_ERROR_page",
			targetToken: "error",
			delimiter:   "_",
			want:        false,
		},
		{
			name:        "multi-character delimiter",
			identifier:  "alpha::error::omega",
			targetToken: "error",
			delimiter:   "::",
			want:        true,
		},
		{
			name:        "leading and trailing delimiters",
			identifier:  "_error_",
			targetToken: "error",
			delimiter:   "_",
			want:        true,
		},
		{
			name:        "consecutive delimiters produce empty token",
			identifier:  "foo__bar",
			targetToken: "",
			delimiter:   "_",
			want:        true,
		},
		{
			name:        "empty target without consecutive delimiters",
			identifier:  "foo_bar",
			targetToken: "",
			delimiter:   "_",
			want:        false,
		},
		{
			name:        "empty identifier with non-empty target",
			identifier:  "",
			targetToken: "error",
			delimiter:   "_",
			want:        false,
		},
		{
			name:        "empty identifier with empty target",
			identifier:  "",
			targetToken: "",
			delimiter:   "_",
			want:        true,
		},
		{
			name:        "empty delimiter splits by character",
			identifier:  "abc",
			targetToken: "b",
			delimiter:   "",
			want:        true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := match.DelimitedToken(tt.identifier, tt.targetToken, tt.delimiter)
			if got != tt.want {
				t.Errorf("match.DelimitedToken(%q, %q, %q) = %v, want %v", tt.identifier, tt.targetToken, tt.delimiter, got, tt.want)
			}
		})
	}
}
