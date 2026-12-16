package client

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"

	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
)

func fastZyteHTTPClient() *http.Client {
	cfg := DefaultResilientClientConfig()
	cfg.MaxRetries = 1
	cfg.RetryWaitMin = 1 * time.Millisecond
	cfg.RetryWaitMax = 5 * time.Millisecond
	return NewResilientClient(cfg, nil)
}

func TestNewZyte_HTTPClientDefault(t *testing.T) {
	t.Parallel()

	t.Run("nil http client falls back to default with timeout", func(t *testing.T) {
		t.Parallel()

		_, tracer := telemetrytest.SetupTracer(t)
		client := NewZyte(ZyteAPIURL, "fakeApiToken", nil, tracer)

		if client.httpClient == nil {
			t.Fatal("NewZyte() httpClient = nil, want non-nil default client")
		}
		if client.httpClient.Timeout != 15*time.Second {
			t.Errorf("NewZyte() default httpClient.Timeout = %v, want %v", client.httpClient.Timeout, 15*time.Second)
		}
	})

	t.Run("custom http client is preserved", func(t *testing.T) {
		t.Parallel()

		_, tracer := telemetrytest.SetupTracer(t)
		customClient := &http.Client{Timeout: 30 * time.Second}
		client := NewZyte(ZyteAPIURL, "fakeApiToken", customClient, tracer)

		if client.httpClient != customClient {
			t.Errorf("NewZyte() httpClient = %p, want custom client %p", client.httpClient, customClient)
		}
	})
}

func TestZyte_Get_Success(t *testing.T) {
	t.Parallel()

	fakeAPIToken := "fakeApiToken"
	wantResponseBody := []byte("This is not real HTML")

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		payload := map[string]any{
			"url":              "https://fake.url",
			"statusCode":       http.StatusOK,
			"httpResponseBody": base64.StdEncoding.EncodeToString(wantResponseBody),
		}

		// Zyte API requires the trailing colon
		want := fmt.Sprintf("Basic %s:", fakeAPIToken)

		authHeader := r.Header.Get("Authorization")
		splitHeader := strings.Split(authHeader, " ")
		if len(splitHeader) != 2 {
			t.Errorf("Authorization header = %q, want 'Basic <token>'", authHeader)
		} else {
			token, err := base64.StdEncoding.DecodeString(splitHeader[1])
			if err != nil {
				t.Errorf("decode zyte client authorization header: %v", err)
			}

			got := fmt.Sprintf("Basic %s", token)
			if got != want {
				t.Errorf("Authorization header = %q, want %q", got, want)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(payload)
	}))
	defer ts.Close()

	recorder, tracer := telemetrytest.SetupTracer(t)
	client := NewZyte(ts.URL, fakeAPIToken, fastZyteHTTPClient(), tracer)

	got, err := client.Get(t.Context(), "https://fake.url")
	if err != nil {
		t.Fatalf("Get() unexpected error: %v", err)
	}

	if !bytes.Equal(got, wantResponseBody) {
		t.Errorf("Get() = %q, want %q", string(got), string(wantResponseBody))
	}

	// Verify telemetry span was recorded
	spans := recorder.Ended()
	if got, want := len(spans), 1; got != want {
		t.Fatalf("Get() recorded %d spans, want %d", got, want)
	}

	span := spans[0]

	// Assert span name
	if got, want := span.Name(), ZyteClientName+".Get"; got != want {
		t.Errorf("Get() span name %q, want %q", got, want)
	}

	// Assert span status
	if got, want := span.Status().Code, codes.Unset; got != want {
		t.Errorf("Get() span status code %v, want %v", got, want)
	}

	// Assert span attributes
	var foundAttr attribute.KeyValue
	for _, attr := range span.Attributes() {
		if attr.Key == "response_body_length" {
			foundAttr = attr
			break
		}
	}

	// Assert the attribute recorded the correct value
	wantAttr := attribute.Int("response_body_length", len(wantResponseBody))
	if got, want := foundAttr, wantAttr; got != want {
		t.Errorf("Get() set span attribute %v, want %v", got, want)
	}
}

func TestZyte_Get_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		mockServer func(w http.ResponseWriter, r *http.Request)
		ctxTimeout time.Duration
	}{
		{
			name: "non-retryable 400 status code from zyte",
			mockServer: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusBadRequest)
			},
			ctxTimeout: 1 * time.Second,
		},
		{
			name: "500 status code from zyte exhausts retries",
			mockServer: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
			},
			ctxTimeout: 1 * time.Second,
		},
		{
			name: "non 200 status code from target URL",
			mockServer: func(w http.ResponseWriter, _ *http.Request) {
				payload := map[string]any{
					"url":              "https://fake.url",
					"statusCode":       http.StatusInternalServerError,
					"httpResponseBody": base64.StdEncoding.EncodeToString([]byte("body")),
				}

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(payload)
			},
			ctxTimeout: 1 * time.Second,
		},
		{
			name: "invalid zyte response",
			mockServer: func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"broken_payload": `))
			},
			ctxTimeout: 1 * time.Second,
		},
		{
			name: "invalid base64 encoded http response body",
			mockServer: func(w http.ResponseWriter, _ *http.Request) {
				payload := map[string]any{
					"url":              "https://fake.url",
					"statusCode":       http.StatusOK,
					"httpResponseBody": "invalid base64 %^%&$",
				}

				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(payload)
			},
			ctxTimeout: 1 * time.Second,
		},
		{
			name: "transport timeout",
			mockServer: func(w http.ResponseWriter, _ *http.Request) {
				time.Sleep(50 * time.Millisecond)
				w.WriteHeader(http.StatusOK)
			},
			ctxTimeout: 5 * time.Millisecond,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			ts := httptest.NewServer(http.HandlerFunc(tt.mockServer))
			defer ts.Close()

			recorder, tracer := telemetrytest.SetupTracer(t)
			client := NewZyte(ts.URL, "fakeApiToken", fastZyteHTTPClient(), tracer)

			ctx, cancel := context.WithTimeout(t.Context(), tt.ctxTimeout)
			defer cancel()

			_, err := client.Get(ctx, "https://fake.url")
			if err == nil {
				t.Fatal("Get() error = nil, wantErr true")
			}

			// Verify a span is recorded
			spans := recorder.Ended()
			if got, want := len(spans), 1; got != want {
				t.Fatalf("Get() recorded %d spans, want %d", got, want)
			}

			span := spans[0]

			// Assert span name
			if got, want := span.Name(), ZyteClientName+".Get"; got != want {
				t.Errorf("Get() span name %q, want %q", got, want)
			}

			// Assert the span status is Error
			if got, want := span.Status().Code, codes.Error; got != want {
				t.Errorf("Get() span status code %v, want %v", got, want)
			}
		})
	}
}
