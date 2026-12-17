package scraper_test

import (
	"testing"
	"time"

	"github.com/alexchristy/SpaceATracker/internal/scraper"
	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

func TestFormatSortableTime(t *testing.T) {
	t.Parallel()

	minusFive := time.FixedZone("UTC-5", -5*60*60)

	tests := []struct {
		name  string
		input time.Time
		want  string
	}{
		{
			name:  "utc timestamp with milliseconds",
			input: time.Date(2026, 9, 16, 14, 30, 45, 123_000_000, time.UTC),
			want:  "2026-09-16T14-30-45.123Z",
		},
		{
			name:  "zero-padded milliseconds and truncated nanoseconds",
			input: time.Date(2026, 1, 2, 3, 4, 5, 5_999_999, time.UTC),
			want:  "2026-01-02T03-04-05.005Z",
		},
		{
			name:  "non-utc offset converted to utc",
			input: time.Date(2026, 9, 16, 22, 15, 0, 50_000_000, minusFive),
			want:  "2026-09-17T03-15-00.050Z",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := scraper.FormatSortableTime(tt.input); got != tt.want {
				t.Errorf("FormatSortableTime(%v) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestNameDocument(t *testing.T) {
	t.Parallel()

	plusThree := time.FixedZone("UTC+3", 3*60*60)

	tests := []struct {
		name         string
		docType      terminal.DocumentType
		terminalName string
		hash         string
		discoveredAt time.Time
		format       terminal.DocumentFormat
		want         string
	}{
		{
			name:         "pdf schedule in utc",
			docType:      terminal.DocumentTypeSchedule72h,
			terminalName: "Altus AFB Passenger Terminal",
			hash:         "deadbeef",
			discoveredAt: time.Date(2026, 9, 16, 14, 30, 45, 123_000_000, time.UTC),
			format:       terminal.DocumentFormatPdf,
			want:         "schedule_72h-Altus AFB Passenger Terminal-deadbeef-2026-09-16T14-30-45.123Z.pdf",
		},
		{
			name:         "pptx schedule with non-utc timezone",
			docType:      terminal.DocumentTypeSchedule72h,
			terminalName: "JB Lewis-McChord",
			hash:         "0123456789abcdef",
			discoveredAt: time.Date(2026, 9, 16, 17, 5, 9, 7_000_000, plusThree),
			format:       terminal.DocumentFormatPptx,
			want:         "schedule_72h-JB Lewis-McChord-0123456789abcdef-2026-09-16T14-05-09.007Z.pptx",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := scraper.NameDocument(tt.docType, tt.terminalName, tt.hash, tt.discoveredAt, tt.format)
			if got != tt.want {
				t.Errorf("NameDocument() = %q, want %q", got, tt.want)
			}
		})
	}
}
