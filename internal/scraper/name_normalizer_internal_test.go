package scraper

import "testing"

func TestFormatOrdinal_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "single digit ordinal",
			input: "1St",
			want:  "1st",
		},
		{
			name:  "multi digit ordinal",
			input: "232ND",
			want:  "232nd",
		},
		{
			name:  "mixed case ordinal",
			input: "5tH",
			want:  "5th",
		},
		{
			name:  "all upper ordinal",
			input: "3RD",
			want:  "3rd",
		},
		{
			name:  "all lower ordinal",
			input: "10th",
			want:  "10th",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, ok := formatOrdinal(tt.input)
			if !ok {
				t.Errorf("formatOrdinal(%s) failed to format, ok = %v", tt.input, ok)
			}

			if got != tt.want {
				t.Errorf("formatOrdinal(%s) = %s, want %s", tt.input, got, tt.want)
			}
		})
	}
}

func TestFormatOrdinal_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
	}{
		{
			name:  "not ordinal",
			input: "123",
		},
		{
			name:  "unknown suffix",
			input: "123gh",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, ok := formatOrdinal(tt.input)
			if ok {
				t.Errorf("formatOrdinal(%s) not ok, got ok", tt.input)
			}
		})
	}
}

func TestNormalizeWord_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		input string
		want  string
	}{
		{
			name:  "ordinal",
			input: "133Rd",
			want:  "133rd",
		},
		{
			name:  "invariant token AFB",
			input: "afb",
			want:  "AFB",
		},
		{
			name:  "invariant token JB",
			input: "jb",
			want:  "JB",
		},
		{
			name:  "invariant token NAS",
			input: "nas",
			want:  "NAS",
		},
		{
			name:  "invariant token AB",
			input: "ab",
			want:  "AB",
		},
		{
			name:  "invariant token NSA",
			input: "nsa",
			want:  "NSA",
		},
		{
			name:  "invariant token RAF",
			input: "raf",
			want:  "RAF",
		},
		{
			name:  "invariant token NS",
			input: "ns",
			want:  "NS",
		},
		{
			name:  "invariant token AMC",
			input: "amc",
			want:  "AMC",
		},
		{
			name:  "invariant token MacDill",
			input: "macdill",
			want:  "MacDill",
		},
		{
			name:  "invariant token McConnell",
			input: "mcconnell",
			want:  "McConnell",
		},
		{
			name:  "invariant token McChord",
			input: "lewis-mcchord",
			want:  "Lewis-McChord",
		},
		{
			name:  "invariant token NC",
			input: "nc",
			want:  "NC",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := normalizeWord(tt.input, invariantTokens)
			if got != tt.want {
				t.Errorf("normalizeWord(%s) = %s, want %s", tt.input, got, tt.want)
			}
		})
	}
}
