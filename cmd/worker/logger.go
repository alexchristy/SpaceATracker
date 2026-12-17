package main

import (
	"log/slog"
	"os"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	sdklog "go.opentelemetry.io/otel/sdk/log"

	"github.com/alexchristy/SpaceATracker/internal/telemetry"
)

const ServiceScope = "github.com/alexchristy/SpaceATracker"

func setupLogger(lp *sdklog.LoggerProvider) *slog.Logger {
	stdoutOpts := &slog.HandlerOptions{Level: slog.LevelInfo}

	stdoutHandler := telemetry.NewTraceHandler(slog.NewJSONHandler(os.Stdout, stdoutOpts))

	// Standalone logger if OTel logs are not enabled
	if lp == nil {
		return slog.New(stdoutHandler)
	}

	otelHandler := otelslog.NewHandler(
		ServiceScope,
		otelslog.WithLoggerProvider(lp),
	)

	return slog.New(telemetry.NewTeeHandler(stdoutHandler, otelHandler))
}
