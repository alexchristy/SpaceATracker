package telemetry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alexchristy/SpaceATracker/internal/telemetry"
	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
)

type stubHandler struct {
	minLevel  slog.Level
	handleErr error
	calls     atomic.Int32
}

var _ slog.Handler = (*stubHandler)(nil)

func (h *stubHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level >= h.minLevel
}

//nolint:gocritic // slog.Handler requires passing slog.Record by value.
func (h *stubHandler) Handle(_ context.Context, _ slog.Record) error {
	h.calls.Add(1)
	return h.handleErr
}

func (h *stubHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }
func (h *stubHandler) WithGroup(_ string) slog.Handler      { return h }

func decodeJSONLog(t *testing.T, data []byte) map[string]any {
	t.Helper()

	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("json.Unmarshal(%q) unexpected error: %v", string(data), err)
	}
	return m
}

func TestTraceHandler_InjectsTraceAndSpanIDs(t *testing.T) {
	t.Parallel()

	_, tracer := telemetrytest.SetupTracer(t)
	ctx, span := tracer.Start(t.Context(), "test-operation")
	defer span.End()

	var buf bytes.Buffer
	logger := slog.New(telemetry.NewTraceHandler(slog.NewJSONHandler(&buf, nil)))
	logger.InfoContext(ctx, "request handled", slog.String("request_key", "abc"))

	entry := decodeJSONLog(t, buf.Bytes())

	wantTraceID := span.SpanContext().TraceID().String()
	wantSpanID := span.SpanContext().SpanID().String()

	if got := entry["trace_id"]; got != wantTraceID {
		t.Errorf("log entry trace_id = %v, want %q", got, wantTraceID)
	}
	if got := entry["span_id"]; got != wantSpanID {
		t.Errorf("log entry span_id = %v, want %q", got, wantSpanID)
	}
	if got := entry["request_key"]; got != "abc" {
		t.Errorf("log entry request_key = %v, want %q", got, "abc")
	}
}

func TestTraceHandler_NoSpanInContext(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := slog.New(telemetry.NewTraceHandler(slog.NewJSONHandler(&buf, nil)))
	logger.InfoContext(t.Context(), "no span present", slog.String("request_key", "xyz"))

	entry := decodeJSONLog(t, buf.Bytes())

	if _, exists := entry["trace_id"]; exists {
		t.Errorf("log entry unexpectedly contains trace_id: %v", entry["trace_id"])
	}
	if _, exists := entry["span_id"]; exists {
		t.Errorf("log entry unexpectedly contains span_id: %v", entry["span_id"])
	}
}

func TestTraceHandler_Delegation(t *testing.T) {
	t.Parallel()

	t.Run("Enabled and error propagation", func(t *testing.T) {
		t.Parallel()

		wantErr := errors.New("sink write failed")
		h := telemetry.NewTraceHandler(&stubHandler{minLevel: slog.LevelWarn, handleErr: wantErr})

		if h.Enabled(t.Context(), slog.LevelInfo) {
			t.Error("Enabled(LevelInfo) = true, want false")
		}
		if !h.Enabled(t.Context(), slog.LevelWarn) {
			t.Error("Enabled(LevelWarn) = false, want true")
		}

		err := h.Handle(t.Context(), slog.NewRecord(time.Now(), slog.LevelWarn, "msg", 0))
		if !errors.Is(err, wantErr) {
			t.Errorf("Handle() error = %v, want %v", err, wantErr)
		}
	})

	t.Run("WithAttrs and WithGroup preserve trace injection", func(t *testing.T) {
		t.Parallel()

		_, tracer := telemetrytest.SetupTracer(t)
		ctx, span := tracer.Start(t.Context(), "derived-handler")
		defer span.End()

		wantTraceID := span.SpanContext().TraceID().String()
		wantSpanID := span.SpanContext().SpanID().String()

		var buf bytes.Buffer
		parent := telemetry.NewTraceHandler(slog.NewJSONHandler(&buf, nil))
		child := parent.
			WithAttrs([]slog.Attr{slog.String("service_name", "scraper")}).
			WithGroup("http_request")

		slog.New(child).InfoContext(ctx, "child log", slog.String("http_method", "GET"))
		entry := decodeJSONLog(t, buf.Bytes())

		if got := entry["service_name"]; got != "scraper" {
			t.Errorf("child service_name = %v, want %q", got, "scraper")
		}
		group, ok := entry["http_request"].(map[string]any)
		if !ok {
			t.Fatalf("child http_request group missing or wrong type: %T", entry["http_request"])
		}
		if got := group["http_method"]; got != "GET" {
			t.Errorf("child http_request.http_method = %v, want %q", got, "GET")
		}
		if got := group["trace_id"]; got != wantTraceID {
			t.Errorf("child http_request.trace_id = %v, want %q", got, wantTraceID)
		}
		if got := group["span_id"]; got != wantSpanID {
			t.Errorf("child http_request.span_id = %v, want %q", got, wantSpanID)
		}
	})
}

func TestTeeHandler_Enabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		handlers []slog.Handler
		level    slog.Level
		want     bool
	}{
		{
			name:     "zero handlers returns false",
			handlers: nil,
			level:    slog.LevelError,
			want:     false,
		},
		{
			name: "below all child minimums returns false",
			handlers: []slog.Handler{
				&stubHandler{minLevel: slog.LevelInfo},
				&stubHandler{minLevel: slog.LevelError},
			},
			level: slog.LevelDebug,
			want:  false,
		},
		{
			name: "enabled when any child accepts level",
			handlers: []slog.Handler{
				&stubHandler{minLevel: slog.LevelInfo},
				&stubHandler{minLevel: slog.LevelError},
			},
			level: slog.LevelInfo,
			want:  true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			tee := telemetry.NewTeeHandler(tt.handlers...)
			if got := tee.Enabled(t.Context(), tt.level); got != tt.want {
				t.Errorf("Enabled(%v) = %v, want %v", tt.level, got, tt.want)
			}
		})
	}
}

func TestTeeHandler_FanOutAndLevelFiltering(t *testing.T) {
	t.Parallel()

	debugChild := &stubHandler{minLevel: slog.LevelDebug}
	warnChild := &stubHandler{minLevel: slog.LevelWarn}

	logger := slog.New(telemetry.NewTeeHandler(debugChild, warnChild))
	logger.InfoContext(t.Context(), "info only")
	logger.ErrorContext(t.Context(), "error for both")

	if got, want := debugChild.calls.Load(), int32(2); got != want {
		t.Errorf("debugChild calls = %d, want %d", got, want)
	}
	if got, want := warnChild.calls.Load(), int32(1); got != want {
		t.Errorf("warnChild calls = %d, want %d", got, want)
	}
}

func TestTeeHandler_AggregatesErrors(t *testing.T) {
	t.Parallel()

	errFirst := errors.New("first sink failed")
	errThird := errors.New("third sink failed")

	first := &stubHandler{minLevel: slog.LevelDebug, handleErr: errFirst}
	second := &stubHandler{minLevel: slog.LevelDebug}
	third := &stubHandler{minLevel: slog.LevelDebug, handleErr: errThird}
	disabled := &stubHandler{minLevel: slog.LevelError, handleErr: errors.New("should not run")}

	tee := telemetry.NewTeeHandler(first, second, third, disabled)
	err := tee.Handle(t.Context(), slog.NewRecord(time.Now(), slog.LevelInfo, "fan out", 0))

	if !errors.Is(err, errFirst) {
		t.Errorf("Handle() error = %v, want joined %v", err, errFirst)
	}
	if !errors.Is(err, errThird) {
		t.Errorf("Handle() error = %v, want joined %v", err, errThird)
	}
	if got := second.calls.Load(); got != 1 {
		t.Errorf("second handler calls = %d, want 1", got)
	}
	if got := disabled.calls.Load(); got != 0 {
		t.Errorf("disabled handler calls = %d, want 0", got)
	}
}

func TestTeeHandler_WithAttrsAndWithGroup(t *testing.T) {
	t.Parallel()

	var bufA, bufB bytes.Buffer
	parent := telemetry.NewTeeHandler(
		slog.NewJSONHandler(&bufA, nil),
		slog.NewJSONHandler(&bufB, nil),
	)

	derived := parent.
		WithAttrs([]slog.Attr{slog.String("worker_name", "scraper")}).
		WithGroup("cycle_details")

	slog.New(derived).InfoContext(t.Context(), "derived message", slog.Int("cycle_count", 3))

	for name, buf := range map[string]*bytes.Buffer{"sinkA": &bufA, "sinkB": &bufB} {
		entry := decodeJSONLog(t, buf.Bytes())
		if got := entry["worker_name"]; got != "scraper" {
			t.Errorf("%s worker_name = %v, want %q", name, got, "scraper")
		}
		group, ok := entry["cycle_details"].(map[string]any)
		if !ok {
			t.Fatalf("%s cycle_details missing or wrong type: %T", name, entry["cycle_details"])
		}
		if got := group["cycle_count"]; got != float64(3) {
			t.Errorf("%s cycle_details.cycle_count = %v, want 3", name, got)
		}
	}
}
