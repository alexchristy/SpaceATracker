// Package telemetry configures OpenTelemetry tracing, metrics, and structured logging.
package telemetry

import (
	"context"
	"errors"
	"log/slog"
	"slices"

	"go.opentelemetry.io/otel/trace"
)

var (
	_ slog.Handler = (*TraceHandler)(nil)
	_ slog.Handler = (*TeeHandler)(nil)
)

// TraceHandler wraps a slog.Handler to inject OpenTelemetry trace and span IDs from context.
type TraceHandler struct {
	next slog.Handler
}

// NewTraceHandler returns a TraceHandler that forwards records to next.
func NewTraceHandler(next slog.Handler) *TraceHandler {
	return &TraceHandler{next: next}
}

// Enabled reports whether the underlying handler handles records at the given level.
func (h *TraceHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

// Handle adds trace_id and span_id attributes when ctx contains a valid span, then delegates to next.
//
//nolint:gocritic // slog.Handler requires passing slog.Record by value.
func (h *TraceHandler) Handle(ctx context.Context, r slog.Record) error {
	span := trace.SpanFromContext(ctx)
	if span.SpanContext().IsValid() {
		r = r.Clone()
		r.AddAttrs(
			slog.String("trace_id", span.SpanContext().TraceID().String()),
			slog.String("span_id", span.SpanContext().SpanID().String()),
		)
	}
	return h.next.Handle(ctx, r)
}

// WithAttrs returns a new TraceHandler whose underlying handler includes attrs.
func (h *TraceHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &TraceHandler{next: h.next.WithAttrs(attrs)}
}

// WithGroup returns a new TraceHandler whose underlying handler opens the named group.
func (h *TraceHandler) WithGroup(name string) slog.Handler {
	return &TraceHandler{next: h.next.WithGroup(name)}
}

// TeeHandler fans out log records to multiple downstream slog.Handler implementations.
type TeeHandler struct {
	handlers []slog.Handler
}

// NewTeeHandler returns a TeeHandler that writes to a defensive copy of handlers.
func NewTeeHandler(handlers ...slog.Handler) *TeeHandler {
	return &TeeHandler{handlers: slices.Clone(handlers)}
}

// Enabled reports whether any child handler handles records at the given level.
func (t *TeeHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range t.handlers {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

// Handle forwards a cloned record to every enabled child handler and joins any returned errors.
//
//nolint:gocritic // slog.Handler requires passing slog.Record by value.
func (t *TeeHandler) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range t.handlers {
		if h.Enabled(ctx, r.Level) {
			if err := h.Handle(ctx, r.Clone()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

// WithAttrs returns a new TeeHandler with attrs applied to every child handler.
func (t *TeeHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := make([]slog.Handler, len(t.handlers))
	for i, h := range t.handlers {
		next[i] = h.WithAttrs(attrs)
	}
	return &TeeHandler{handlers: next}
}

// WithGroup returns a new TeeHandler with the named group opened on every child handler.
func (t *TeeHandler) WithGroup(name string) slog.Handler {
	next := make([]slog.Handler, len(t.handlers))
	for i, h := range t.handlers {
		next[i] = h.WithGroup(name)
	}
	return &TeeHandler{handlers: next}
}
