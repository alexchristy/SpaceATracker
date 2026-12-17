package discovery_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"testing"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/alexchristy/SpaceATracker/internal/discovery"
	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
)

type AlwaysStores struct{}

func (AlwaysStores) SaveTerminalURLs(ctx context.Context, terminalURLs []string) error {
	return nil
}

type NeverStores struct {
	err error
}

func (n NeverStores) SaveTerminalURLs(ctx context.Context, terminalURLs []string) error {
	return n.err
}

type recordingStore struct {
	savedURLs []string
}

func (s *recordingStore) SaveTerminalURLs(_ context.Context, terminalURLs []string) error {
	s.savedURLs = append([]string(nil), terminalURLs...)
	return nil
}

type AlwaysScrapes struct {
	html []byte
}

func (a AlwaysScrapes) Get(ctx context.Context, url string) ([]byte, error) {
	return a.html, nil
}

type NeverScrapes struct {
	err error
}

func (n NeverScrapes) Get(ctx context.Context, url string) ([]byte, error) {
	return nil, n.err
}

func TestExecute_Success(t *testing.T) {
	t.Parallel()

	html := []byte(`<!DOCTYPE html>
<html>
<body>
	<a href="/AMC-Travel-Site/Terminals/Ramstein-AB-Passenger-Terminal/">Ramstein</a>
	<a href="https://www.amc.af.mil/AMC-Travel-Site/Terminals/Dover-AFB-Passenger-Terminal/">Dover</a>
</body>
</html>`)

	wantURLs := []string{
		"https://www.amc.af.mil/AMC-Travel-Site/Terminals/Ramstein-AB-Passenger-Terminal/",
		"https://www.amc.af.mil/AMC-Travel-Site/Terminals/Dover-AFB-Passenger-Terminal/",
	}

	store := &recordingStore{}
	discardLogger := slog.New(slog.DiscardHandler)
	recorder, tracer := telemetrytest.SetupTracer(t)
	worker := discovery.NewService(
		store,
		AlwaysScrapes{html: html},
		tracer,
		discardLogger,
	)

	err := worker.Execute(t.Context(), "https://www.amc.af.mil/AMC-Travel-Site/AMC-Space-Available-Travel-Page/")
	if err != nil {
		t.Fatalf("Execute() unexpected error: %v", err)
	}

	if !slices.Equal(store.savedURLs, wantURLs) {
		t.Errorf("SaveTerminalURLs() got %v, want %v", store.savedURLs, wantURLs)
	}

	// Verify span was recorded
	spans := recorder.Ended()
	if got, want := len(spans), 1; got != want {
		t.Fatalf("Execute() recorded %d spans, want %d", got, want)
	}

	span := spans[0]

	// Assert span name
	if got, want := span.Name(), discovery.ServiceName+".Execute"; got != want {
		t.Errorf("Execute() span name %q, want %q", got, want)
	}

	// Assert span status
	if got, want := span.Status().Code, codes.Unset; got != want {
		t.Errorf("Execute() span status code %v, want %v", got, want)
	}

	// Assert terminals_found span attribute
	var foundAttr attribute.KeyValue
	for _, attr := range span.Attributes() {
		if attr.Key == "terminals_found" {
			foundAttr = attr
			break
		}
	}
	wantAttr := attribute.Int("terminals_found", len(wantURLs))
	if foundAttr != wantAttr {
		t.Errorf("Execute() set span attribute %v, want %v", foundAttr, wantAttr)
	}
}

func TestExecute_Error(t *testing.T) {
	t.Parallel()

	storeError := errors.New("fake store error")
	scraperError := errors.New("fake scraper error")

	tests := []struct {
		name         string
		store        discovery.Store
		scraper      discovery.Scraper
		targetURL    string
		wantSentinel error
	}{
		{
			name:         "scraper error",
			store:        AlwaysStores{},
			scraper:      NeverScrapes{err: scraperError},
			targetURL:    "https://fake.terminal-index.url",
			wantSentinel: scraperError,
		},
		{
			name:         "store error",
			store:        NeverStores{err: storeError},
			scraper:      AlwaysScrapes{},
			targetURL:    "https://fake.terminal-index.url",
			wantSentinel: storeError,
		},
		{
			name:         "terminal URL parsing error",
			store:        AlwaysStores{},
			scraper:      AlwaysScrapes{},
			targetURL:    "ht@tps://broken.url",
			wantSentinel: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			discardLogger := slog.New(slog.DiscardHandler)
			recorder, tracer := telemetrytest.SetupTracer(t)
			worker := discovery.NewService(
				tt.store,
				tt.scraper,
				tracer,
				discardLogger,
			)

			err := worker.Execute(context.Background(), tt.targetURL)

			if err == nil {
				t.Fatalf("Execute(%q) expected error, got nil", tt.targetURL)
			}

			if tt.wantSentinel != nil && !errors.Is(err, tt.wantSentinel) {
				t.Errorf("Execute(%q) error = %v, want %v", tt.targetURL, err, tt.wantSentinel)
			}

			// Verify one span recorded
			spans := recorder.Ended()
			if got, want := len(spans), 1; got != want {
				t.Fatalf("Execture() recorded %d spans, want %d", got, want)
			}

			span := spans[0]

			// Assert span name
			if got, want := span.Name(), discovery.ServiceName+".Execute"; got != want {
				t.Errorf("Execute() span name %q, want %q", got, want)
			}

			// Assert the span status is Error
			if got, want := span.Status().Code, codes.Error; got != want {
				t.Errorf("Execute() span status code %v, want %v", got, want)
			}
		})
	}
}
