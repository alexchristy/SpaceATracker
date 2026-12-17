package scraper_test

import (
	"testing"

	"github.com/alexchristy/SpaceATracker/internal/scraper"
)

func TestNormalizeTerminalName_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "ordinal names",
			input: "133Rd Airlift Wing",
			want:  "133rd Airlift Wing",
		},
		{
			name:  "invariant token AFB",
			input: "altus afb passenger terminal",
			want:  "Altus AFB Passenger Terminal",
		},
		{
			name:  "invariant token JB",
			input: "jb andrews",
			want:  "JB Andrews",
		},
		{
			name:  "invariant token NAS",
			input: "nas jacksonville",
			want:  "NAS Jacksonville",
		},
		{
			name:  "invariant token AB",
			input: "aviano ab",
			want:  "Aviano AB",
		},
		{
			name:  "invariant token NSA",
			input: "nsa souda bay",
			want:  "NSA Souda Bay",
		},
		{
			name:  "invariant token RAF",
			input: "raf mildenhall",
			want:  "RAF Mildenhall",
		},
		{
			name:  "invariant token NS",
			input: "ns sigonella",
			want:  "NS Sigonella",
		},
		{
			name:  "invariant token AMC",
			input: "amc conus terminals",
			want:  "AMC Conus Terminals",
		},
		{
			name:  "invariant token MacDill",
			input: "macdill air transport function",
			want:  "MacDill Air Transport Function",
		},
		{
			name:  "invariant token McConnell",
			input: "joint base mcconnell",
			want:  "Joint Base McConnell",
		},
		{
			name:  "invariant token McChord",
			input: "jb lewis-mcchord",
			want:  "JB Lewis-McChord",
		},
		{
			name:  "invariant token NC",
			input: "nc air national guard",
			want:  "NC Air National Guard",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := scraper.NormalizeTerminalName(tt.input)
			if err != nil {
				t.Errorf("NormalizeTerminalName(%s) unexpected error: %v", tt.input, err)
			}

			if got != tt.want {
				t.Errorf("NormalizeTerminalName(%s) = %s, want %s", tt.input, got, tt.want)
			}
		})
	}
}

func TestNormalizeTerminalName_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "empty input",
			input: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, err := scraper.NormalizeTerminalName(tt.input)
			if err == nil {
				t.Errorf("NormalizeTerminalName(%s) expected error, got none", tt.input)
			}
		})
	}
}
