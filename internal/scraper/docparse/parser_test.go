package docparse_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/alexchristy/SpaceATracker/internal/match"
	"github.com/alexchristy/SpaceATracker/internal/scraper/docparse"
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

func readFileNames(sys fs.FS, dirPath string) ([]string, error) {
	entries, err := fs.ReadDir(sys, dirPath)
	if err != nil {
		return nil, fmt.Errorf("read directory %q: %w", dirPath, err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		names = append(names, entry.Name())
	}

	return names, nil
}

func readValidTestData(t *testing.T) []string {
	t.Helper()

	sys := os.DirFS(testDataDir)

	discoveredFiles, err := readFileNames(sys, ".")
	if err != nil {
		t.Fatalf("traversal failure: %v", err)
	}

	// Test files make up approximately half of the test files
	testFiles := make([]string, 0, (len(discoveredFiles)/2)+1)
	for _, filename := range discoveredFiles {
		// Do not include error testing test files
		if match.DelimitedToken(filename, "error", "_") {
			continue
		}

		testFiles = append(testFiles, filename)
	}

	if len(testFiles) < 1 {
		t.Fatalf("failed to find any test files")
	}

	return testFiles
}

func TestDocParser_Success(t *testing.T) {
	_, meter := telemetrytest.SetupMeter(t)

	testFiles := readValidTestData(t)

	parser, err := docparse.NewParser(meter)
	if err != nil {
		t.Fatalf("failed to create doc parser: %v", err)
	}

	// Register parser strategies following scarper service order
	parser.Register(docparse.NewLittleBlue())
	parser.Register(docparse.NewPng72h())
	parser.Register(docparse.NewLittleBlueEncoded())
	parser.Register(docparse.NewLittleBlueShortAlt())
	parser.Register(docparse.NewMiATagTitle())

	for _, filename := range testFiles {
		testName := fmt.Sprintf("document parse %q", filename)
		t.Run(testName, func(t *testing.T) {
			t.Parallel()

			fileBytes := loadTestFile(t, testDataDir, filename)

			urls, err := parser.Execute(t.Context(), fileBytes)
			if err != nil {
				t.Errorf("failed to parse %q: %v", filename, err)
			}

			if len(urls) < 1 {
				t.Errorf("failed to find documents in %q", filename)
			}
		})

	}
}

func TestDocParser_No_Strategies(t *testing.T) {
	_, meter := telemetrytest.SetupMeter(t)

	testFiles := readValidTestData(t)

	parser, err := docparse.NewParser(meter)
	if err != nil {
		t.Fatalf("failed to create doc parser: %v", err)
	}

	fileBytes := loadTestFile(t, testDataDir, testFiles[0])
	_, err = parser.Execute(t.Context(), fileBytes)
	if err == nil {
		t.Fatal("document parser expected error, got nil")
	}

	if !errors.Is(err, docparse.ErrUnknownFormat) {
		t.Errorf("document parser expected error %v, got %v", docparse.ErrUnknownFormat, err)
	}
}
