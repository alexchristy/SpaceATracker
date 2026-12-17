// Package telemetrytest provides utilities to streamline OpenTelemetry testing.
package telemetrytest

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// SetupTracer creates a mock OpenTelemetry span recorder and tracer.
func SetupTracer(t *testing.T) (*tracetest.SpanRecorder, trace.Tracer) {
	t.Helper()

	recorder := tracetest.NewSpanRecorder()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(recorder))

	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()

		if err := provider.Shutdown(shutdownCtx); err != nil {
			t.Logf("failed to shutdown test tracer provider: %v", err)
		}
	})

	tracer := provider.Tracer("test-tracer")

	return recorder, tracer
}

// SetupMeter creates a manual OpenTelemetry metric reader and meter.
func SetupMeter(t *testing.T) (*sdkmetric.ManualReader, metric.Meter) {
	t.Helper()

	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))

	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()

		if err := provider.Shutdown(ctx); err != nil {
			t.Errorf("failed to shutdown test meter provider: %v", err)
		}
	})

	return reader, provider.Meter("test-meter")
}
