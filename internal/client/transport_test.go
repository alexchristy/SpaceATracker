package client_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexchristy/SpaceATracker/internal/client"
)

func fastResilientConfig() client.ResilientClientConfig {
	cfg := client.DefaultResilientClientConfig()
	cfg.PerAttemptTimeout = 2 * time.Second
	cfg.MaxRetries = 3
	cfg.RetryWaitMin = 1 * time.Millisecond
	cfg.RetryWaitMax = 5 * time.Millisecond
	return cfg
}

func mustNewGetRequest(t *testing.T, ctx context.Context, rawURL string) *http.Request {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, http.NoBody)
	if err != nil {
		t.Fatalf("http.NewRequestWithContext(%q) unexpected error: %v", rawURL, err)
	}
	return req
}

func TestNewResilientClient_RetriesTransientStatusCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		statusCode int
	}{
		{name: "421 misdirected request", statusCode: http.StatusMisdirectedRequest},
		{name: "429 too many requests", statusCode: http.StatusTooManyRequests},
		{name: "520 cloudflare unknown error", statusCode: 520},
		{name: "500 internal server error", statusCode: http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var attempts atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if attempts.Add(1) < 3 {
					w.WriteHeader(tt.statusCode)
					return
				}
				w.WriteHeader(http.StatusOK)
			}))
			defer ts.Close()

			httpClient := client.NewResilientClient(fastResilientConfig(), nil)
			req := mustNewGetRequest(t, t.Context(), ts.URL)

			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatalf("Do() unexpected error after retries for status %d: %v", tt.statusCode, err)
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != http.StatusOK {
				t.Errorf("Do() status = %d, want %d", resp.StatusCode, http.StatusOK)
			}
			if got, want := attempts.Load(), int32(3); got != want {
				t.Errorf("Do() attempts = %d, want %d", got, want)
			}
		})
	}
}

func TestNewResilientClient_ExhaustsRetries(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		w.WriteHeader(520)
	}))
	defer ts.Close()

	cfg := fastResilientConfig()
	cfg.MaxRetries = 2

	httpClient := client.NewResilientClient(cfg, nil)
	req := mustNewGetRequest(t, t.Context(), ts.URL)

	resp, err := httpClient.Do(req)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if err == nil {
		t.Fatal("Do() error = nil, want retry exhaustion error")
	}
	if got, want := int(attempts.Load()), cfg.MaxRetries+1; got != want {
		t.Errorf("Do() attempts = %d, want %d", got, want)
	}
}

func TestNewResilientClient_DoesNotRetryNonRetryableStatusCodes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		statusCode int
	}{
		{name: "400 bad request", statusCode: http.StatusBadRequest},
		{name: "404 not found", statusCode: http.StatusNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var attempts atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.WriteHeader(tt.statusCode)
			}))
			defer ts.Close()

			httpClient := client.NewResilientClient(fastResilientConfig(), nil)
			req := mustNewGetRequest(t, t.Context(), ts.URL)

			resp, err := httpClient.Do(req)
			if err != nil {
				t.Fatalf("Do() unexpected error for status %d: %v", tt.statusCode, err)
			}
			defer func() { _ = resp.Body.Close() }()

			if resp.StatusCode != tt.statusCode {
				t.Errorf("Do() status = %d, want %d", resp.StatusCode, tt.statusCode)
			}
			if got, want := attempts.Load(), int32(1); got != want {
				t.Errorf("Do() attempts = %d, want %d (no retries)", got, want)
			}
		})
	}
}

func TestNewResilientClient_StopsRetryingOnCanceledContext(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		attempts.Add(1)
		cancel()
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer ts.Close()

	httpClient := client.NewResilientClient(fastResilientConfig(), nil)
	req := mustNewGetRequest(t, ctx, ts.URL)

	resp, err := httpClient.Do(req)
	if resp != nil {
		defer func() { _ = resp.Body.Close() }()
	}
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Do() error = %v, want %v", err, context.Canceled)
	}
	if got, want := attempts.Load(), int32(1); got != want {
		t.Errorf("Do() attempts = %d, want %d", got, want)
	}
}

func TestNewResilientClient_WithLogger(t *testing.T) {
	t.Parallel()

	var attempts atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if attempts.Add(1) == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	var logBuf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	}))

	httpClient := client.NewResilientClient(fastResilientConfig(), logger)
	req := mustNewGetRequest(t, t.Context(), ts.URL)

	resp, err := httpClient.Do(req)
	if err != nil {
		t.Fatalf("Do() unexpected error: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("Do() status = %d, want %d", resp.StatusCode, http.StatusOK)
	}
	if logBuf.Len() == 0 {
		t.Error("expected retryablehttp to emit log output via provided *slog.Logger, got empty buffer")
	}
}
