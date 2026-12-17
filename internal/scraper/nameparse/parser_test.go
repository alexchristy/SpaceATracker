package nameparse_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexchristy/SpaceATracker/internal/scraper/nameparse"
	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
)

const testDataDir = "testdata/"

func loadTestFile(t *testing.T, dir, filename string) []byte {
	t.Helper()

	cleanPath := filepath.Clean(filepath.Join(dir, filename))
	data, err := os.ReadFile(cleanPath)
	if err != nil {
		t.Fatalf("load test file: %q", filename)
	}

	return data
}

func TestParser_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		htmlFile string
		want     string
	}{
		{
			name:     "parse_seattle_tacoma_name_09-16-2026",
			htmlFile: "seattle_tacoma_page_20260916.html",
			want:     "Seattle-Tacoma International Gateway",
		},
		{
			name:     "parse_190th_arw_name_09-25-2026",
			htmlFile: "190th_arw_page_20260925.html",
			want:     "190th Air Refueling Wing",
		},
		{
			name:     "parse_mcas_iwakuni_name_09-24-2026",
			htmlFile: "mcas_iwakuni_page_20260924.html",
			want:     "MCAS Iwakuni Passenger Terminal",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			htmlBytes := loadTestFile(t, testDataDir, tt.htmlFile)

			_, meter := telemetrytest.SetupMeter(t)
			parser, err := nameparse.NewParser(meter)
			if err != nil {
				t.Fatalf("failed to create name parser")
			}

			// Registered in order of production name parser
			parser.Register(nameparse.NewPhotoDashboard())
			parser.Register(nameparse.NewHeadTitle())
			parser.Register(nameparse.NewSiteTitle())

			name, err := parser.Execute(t.Context(), htmlBytes)
			if err != nil {
				t.Fatalf("name parser failed to parse %q", tt.htmlFile)
			}

			if want, got := tt.want, name; got != want {
				t.Errorf("Execute() = %q, want %q", got, want)
			}
		})
	}
}

func TestNameParser_No_Strategies(t *testing.T) {
	_, meter := telemetrytest.SetupMeter(t)

	parser, err := nameparse.NewParser(meter)
	if err != nil {
		t.Fatalf("failed to create name parser: %v", err)
	}

	fileBytes := loadTestFile(t, testDataDir, "seattle_tacoma_page_20260916.html")
	_, err = parser.Execute(t.Context(), fileBytes)
	if err == nil {
		t.Fatalf("name parser expected error, got nil")
	}

	if !errors.Is(err, nameparse.ErrUnknownFormat) {
		t.Errorf("name parser expected error %v, got %v", nameparse.ErrUnknownFormat, err)
	}
}

// Mock name parse strategies.
// Always failing strategy.
type failStrategy struct {
	signature []byte
}

func newFailStrategy() nameparse.Strategy {
	return &failStrategy{
		signature: []byte(`mock`),
	}
}

func (f *failStrategy) Name() string {
	return "fail_strategy"
}

func (f *failStrategy) Match(data []byte) bool {
	return true
}

func (f *failStrategy) Parse(data []byte) (val string, ok bool, err error) {
	return "", true, errors.New("fail strategy mock error")
}

// Always not ok strategy.
type notOKStrategy struct {
	signature []byte
}

func newNotOKStrategy() nameparse.Strategy {
	return &notOKStrategy{
		signature: []byte(`mock`),
	}
}

func (n *notOKStrategy) Name() string {
	return "not_ok_strategy"
}

func (n *notOKStrategy) Match(data []byte) bool {
	return true
}

func (n *notOKStrategy) Parse(data []byte) (val string, ok bool, err error) {
	return "", false, nil
}

func TestFailStrategy_Error(t *testing.T) {
	_, meter := telemetrytest.SetupMeter(t)

	parser, err := nameparse.NewParser(meter)
	if err != nil {
		t.Fatalf("failed to create name parser: %v", err)
	}
	parser.Register(newFailStrategy())

	fileBytes := loadTestFile(t, testDataDir, "seattle_tacoma_page_20260916.html")
	_, err = parser.Execute(t.Context(), fileBytes)
	if err == nil {
		t.Fatalf("name parser expected error, got nil")
	}

	if errors.Is(err, nameparse.ErrUnknownFormat) {
		t.Errorf("name parser expected strategy error, got %v", nameparse.ErrUnknownFormat)
	}
}

func TestNotOkStrategy(t *testing.T) {
	_, meter := telemetrytest.SetupMeter(t)

	parser, err := nameparse.NewParser(meter)
	if err != nil {
		t.Fatalf("failed to create name parser: %v", err)
	}
	parser.Register(newNotOKStrategy())

	fileBytes := loadTestFile(t, testDataDir, "seattle_tacoma_page_20260916.html")
	_, err = parser.Execute(t.Context(), fileBytes)
	if !errors.Is(err, nameparse.ErrUnknownFormat) {
		t.Errorf("name parser unexpected error: got %v, want %v", err, nameparse.ErrUnknownFormat)
	}
}
