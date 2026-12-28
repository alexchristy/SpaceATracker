package client

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/go-cmp/cmp"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genai"
	gaos_interactions "google.golang.org/genai/interactions/models/interactions"

	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

func newTestGeminiClient(t *testing.T, baseURL string, httpClient *http.Client, tracer trace.Tracer) *geminiClient {
	t.Helper()

	svc, err := genai.NewClient(t.Context(), &genai.ClientConfig{
		APIKey:     "test-api-key",
		HTTPClient: httpClient,
		HTTPOptions: genai.HTTPOptions{
			BaseURL: baseURL,
		},
	})
	if err != nil {
		t.Fatalf("create test genai client: %v", err)
	}

	return &geminiClient{
		svc:    svc,
		tracer: tracer,
	}
}

func intPtr(n int) *int       { return &n }
func strPtr(s string) *string { return &s }

func TestNewGemini_EmptyAPIKey(t *testing.T) {
	t.Parallel()

	_, tracer := telemetrytest.SetupTracer(t)

	got, err := NewGemini(t.Context(), "", tracer)
	if !errors.Is(err, ErrEmptyGeminiAPIKey) {
		t.Errorf("NewGemini() error = %v, want %v", err, ErrEmptyGeminiAPIKey)
	}
	if got != nil {
		t.Errorf("NewGemini() = %v, want nil", got)
	}
}

func TestGeminiClient_ExtractFlights_Success(t *testing.T) {
	t.Parallel()

	rawModelJSON := `{
		"flights": [
			{
				"date": "SATURDAY, 26 DECEMBER 2026",
				"roll_call": "0530",
				"destinations": ["JB ELMENDORF-RICHARDSON, AK", "YOKOTA AB, JAPAN"],
				"seats": "53T",
				"remarks": ["PASSPORT REQUIRED"]
			},
			{
				"date": "SUNDAY, 27 DECEMBER 2026",
				"roll_call": null,
				"destinations": ["DOVER AFB, DE"],
				"seats": null
			}
		]
	}`

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := gaos_interactions.Interaction{
			ID:     strPtr("int_test_123"),
			Status: gaos_interactions.InteractionStatusCompleted,
			Steps: []gaos_interactions.Step{
				gaos_interactions.NewStep(gaos_interactions.ModelOutputStep{
					Content: []gaos_interactions.Content{
						gaos_interactions.NewContent(gaos_interactions.TextContent{
							Text: rawModelJSON,
						}),
					},
				}),
			},
			Usage: &gaos_interactions.Usage{
				TotalInputTokens:   intPtr(1200),
				TotalOutputTokens:  intPtr(340),
				TotalThoughtTokens: intPtr(15),
			},
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	recorder, tracer := telemetrytest.SetupTracer(t)
	c := newTestGeminiClient(t, ts.URL, ts.Client(), tracer)

	got, err := c.ExtractFlights(t.Context(), []byte("%PDF-1.7\n%sample"))
	if err != nil {
		t.Fatalf("ExtractFlights() unexpected error: %v", err)
	}

	want := terminal.ExtractionResult{
		Flights: []terminal.RawFlight{
			{
				Date:         strPtr("SATURDAY, 26 DECEMBER 2026"),
				RollCall:     strPtr("0530"),
				Destinations: []string{"JB ELMENDORF-RICHARDSON, AK", "YOKOTA AB, JAPAN"},
				Seats:        strPtr("53T"),
				Remarks:      []string{"PASSPORT REQUIRED"},
			},
			{
				Date:         strPtr("SUNDAY, 27 DECEMBER 2026"),
				RollCall:     nil,
				Destinations: []string{"DOVER AFB, DE"},
				Seats:        nil,
			},
		},
		Model:           string(flightExtractModel),
		MediaResolution: string(flightExtractMediaResolution),
		ResponseBytes:   len(rawModelJSON),
		Usage: terminal.TokenUsage{
			PromptTokens:   1200,
			ResponseTokens: 340,
			ThoughtTokens:  15,
		},
	}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("ExtractFlights() mismatch (-want +got):\n%s", diff)
	}

	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Unset {
		t.Errorf("expected 1 unset span, got %d spans", len(spans))
	}
}

func TestGeminiClient_ExtractFlights_EmptyPDF(t *testing.T) {
	t.Parallel()

	recorder, tracer := telemetrytest.SetupTracer(t)
	c := &geminiClient{tracer: tracer}

	_, err := c.ExtractFlights(t.Context(), nil)
	if !errors.Is(err, ErrEmptyPDF) {
		t.Errorf("ExtractFlights(nil) error = %v, want %v", err, ErrEmptyPDF)
	}

	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Error {
		t.Errorf("expected 1 errored span, got %d spans", len(spans))
	}
}

func TestGeminiClient_ExtractFlights_EmptyResponse(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		resp := gaos_interactions.Interaction{
			ID:     strPtr("int_empty"),
			Status: gaos_interactions.InteractionStatusCompleted,
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer ts.Close()

	recorder, tracer := telemetrytest.SetupTracer(t)
	c := newTestGeminiClient(t, ts.URL, ts.Client(), tracer)

	_, err := c.ExtractFlights(t.Context(), []byte("%PDF-1.7"))
	if !errors.Is(err, ErrEmptyGeminiOutput) {
		t.Errorf("ExtractFlights() error = %v, want %v", err, ErrEmptyGeminiOutput)
	}

	spans := recorder.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Error {
		t.Errorf("expected 1 errored span, got %d spans", len(spans))
	}
}
