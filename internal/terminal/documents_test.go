package terminal_test

import (
	"bytes"
	"errors"
	"io"
	"testing"
	"testing/iotest"

	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

func TestMatchDocFormat_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		newReader func() io.Reader
		want      terminal.DocumentFormat
	}{
		{
			name: "valid pdf header",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte("%PDF-1.7\n%fake-body"))
			},
			want: terminal.DocumentFormatPdf,
		},
		{
			name: "exact pdf magic bytes shorter than buffer",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte("%PDF-"))
			},
			want: terminal.DocumentFormatPdf,
		},
		{
			name: "valid pptx zip header",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte{0x50, 0x4B, 0x03, 0x04, 0x14, 0x00, 0x06, 0x00, 0x08})
			},
			want: terminal.DocumentFormatPptx,
		},
		{
			name: "exact pptx magic bytes shorter than buffer",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte{0x50, 0x4B, 0x03, 0x04})
			},
			want: terminal.DocumentFormatPptx,
		},
		{
			name: "chunked one-byte-at-a-time reader",
			newReader: func() io.Reader {
				return iotest.OneByteReader(bytes.NewReader([]byte("%PDF-1.4\n")))
			},
			want: terminal.DocumentFormatPdf,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := terminal.MatchDocFormat(tt.newReader())
			if err != nil {
				t.Fatalf("terminal.MatchDocFormat() unexpected error: %v", err)
			}

			if got != tt.want {
				t.Errorf("terminal.MatchDocFormat() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestMatchDocFormat_Error(t *testing.T) {
	t.Parallel()

	errRead := errors.New("boom")

	tests := []struct {
		name      string
		newReader func() io.Reader
		wantErr   error
	}{
		{
			name: "unknown bytes longer than signature buffer",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte("<html><body>not a doc</body></html>"))
			},
			wantErr: terminal.ErrUnknownFormat,
		},
		{
			name: "png magic bytes rejected",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A})
			},
			wantErr: terminal.ErrUnknownFormat,
		},
		{
			name: "magic bytes at non-zero offset",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte("  %PDF-1.7"))
			},
			wantErr: terminal.ErrUnknownFormat,
		},
		{
			name: "empty reader",
			newReader: func() io.Reader {
				return bytes.NewReader(nil)
			},
			wantErr: terminal.ErrUnknownFormat,
		},
		{
			name: "truncated pdf magic bytes",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte("%PDF"))
			},
			wantErr: terminal.ErrUnknownFormat,
		},
		{
			name: "truncated pptx magic bytes",
			newReader: func() io.Reader {
				return bytes.NewReader([]byte{0x50, 0x4B, 0x03})
			},
			wantErr: terminal.ErrUnknownFormat,
		},
		{
			name: "reader fails immediately",
			newReader: func() io.Reader {
				return iotest.ErrReader(errRead)
			},
			wantErr: errRead,
		},
		{
			name: "reader fails after partial bytes",
			newReader: func() io.Reader {
				return io.MultiReader(bytes.NewReader([]byte("%PDF-")), iotest.ErrReader(errRead))
			},
			wantErr: errRead,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got, err := terminal.MatchDocFormat(tt.newReader())
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("terminal.MatchDocFormat() error = %v, want %v", err, tt.wantErr)
			}

			if got != "" {
				t.Errorf("terminal.MatchDocFormat() = %q, want empty format on error", got)
			}
		})
	}
}
