// The worker starts workers for the AMC scraping processing pipeline.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/alexchristy/SpaceATracker/internal/client"
	"github.com/alexchristy/SpaceATracker/internal/config"
	"github.com/alexchristy/SpaceATracker/internal/discovery"
	"github.com/alexchristy/SpaceATracker/internal/extract"
	"github.com/alexchristy/SpaceATracker/internal/scraper"
	"github.com/alexchristy/SpaceATracker/internal/store"
	"github.com/alexchristy/SpaceATracker/internal/telemetry"
	"github.com/alexchristy/SpaceATracker/internal/worker"
)

func main() {
	logger := setupLogger(nil)
	slog.SetDefault(logger)
	logger.Info("bootstrap logger initialized")

	if err := run(logger); err != nil {
		logger.Error("fatal worker execution error", slog.Any("error", err))
		os.Exit(1)
	}
}

func run(logger *slog.Logger) error {
	// Env
	cfg, err := loadEnv()
	if err != nil {
		return fmt.Errorf("configure environment: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Configure telemetry
	tel, err := telemetry.Setup(ctx, ServiceScope)
	if err != nil {
		return fmt.Errorf("setup telemetry: %w", err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if shutdownErr := tel.Shutdown(shutdownCtx); shutdownErr != nil {
			logger.ErrorContext(shutdownCtx, "failed to shutdown telemetry", slog.Any("error", shutdownErr))
		}
	}()

	// Reconfigure logger with OTel connection
	logger = setupLogger(tel.LoggerProvider)
	slog.SetDefault(logger)

	logger.InfoContext(
		ctx, "telemetry and logging configured",
		slog.String("terminal_index_url", cfg.TerminalIndexURL),
		slog.Duration("discovery_interval", cfg.DiscoveryInterval),
		slog.Duration("scraper_interval", cfg.ScraperInterval),
		slog.Duration("extract_interval", cfg.ExtractInterval),
		slog.Int("extract_max_concurrency", cfg.ExtractMaxConcurrency),
	)

	// Connect to database
	pool, err := store.NewPostgresPool(ctx, cfg.DatabaseURI)
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	db := store.NewPostgresAdapter(pool, tel.Tracer)

	// Create a retryable http transport for 3rd party clients
	httpCfg := client.DefaultResilientClientConfig()
	resilientHTTPClient := client.NewResilientClient(
		httpCfg,
		nil,
	)

	// Connect to scraper API
	scraperClient := client.NewZyte(
		client.ZyteAPIURL,
		cfg.ScraperAPIKey,
		resilientHTTPClient,
		tel.Tracer,
	)

	// Configure S3 client
	s3Client, err := client.NewS3(
		ctx,
		tel.Tracer,
		client.S3ClientConfig{
			BaseEndpoint: cfg.AWSEndpointURLS3,
			Region:       cfg.AWSRegion,
		},
	)
	if err != nil {
		return fmt.Errorf("initialize s3 client: %w", err)
	}

	// Configure Gemini client
	geminiClient, err := client.NewGemini(ctx, cfg.GeminiAPIKey, tel.Tracer)
	if err != nil {
		return fmt.Errorf("initialize gemini client: %w", err)
	}

	// Initialize wait group
	var wg sync.WaitGroup

	// Service: Terminal Discovery
	discoveryLogger := logger.With(slog.String("worker", discovery.ServiceName))
	discoverySvc := discovery.NewService(
		db,
		scraperClient,
		tel.Tracer,
		discoveryLogger,
	)
	discoveryWorkerCfg := worker.TimedWorkerConfig{
		Logger:   discoveryLogger,
		Interval: cfg.DiscoveryInterval,
		Task: func(workerCtx context.Context) error {
			return discoverySvc.Execute(workerCtx, cfg.TerminalIndexURL)
		},
	}

	discoveryWorker := worker.NewTimedWorker(discoveryWorkerCfg)
	wg.Add(1)
	go func() {
		defer wg.Done()
		discoveryWorker.Run(ctx)
	}()

	// Service: Terminal Scraping
	scraperLogger := logger.With(slog.String("worker", scraper.ServiceName))
	scraperTiming := scraper.TimingConfig{
		MaxStartJitter:     cfg.ScraperMaxJitter,
		BaselineInterval:   cfg.ScraperInterval,
		BurstInterval:      cfg.ScraperBurstInterval,
		BurstBackoffFactor: cfg.ScraperBurstBackoffFactor,
	}
	scraperSvc, err := scraper.NewService(
		&scraper.ServiceConfig{
			Store:      db,
			Scraper:    scraperClient,
			S3Client:   s3Client,
			BucketName: cfg.BucketName,
			Timing:     scraperTiming,
			Tracer:     tel.Tracer,
			Meter:      tel.Meter,
			Logger:     scraperLogger,
		},
	)
	if err != nil {
		return fmt.Errorf("initialize scraper service: %w", err)
	}

	scraperWorkerCfg := worker.TimedWorkerConfig{
		Logger:   scraperLogger,
		Interval: cfg.ScraperInterval,
		Task: func(workerCtx context.Context) error {
			return scraperSvc.Execute(workerCtx)
		},
	}

	scraperWorker := worker.NewTimedWorker(scraperWorkerCfg)
	wg.Add(1)
	go func() {
		defer wg.Done()
		scraperWorker.Run(ctx)
	}()

	// Service: Flight Extract
	extractLogger := logger.With(slog.String("worker", extract.ServiceName))
	extractCfg := &extract.ServiceConfig{
		Store:          db,
		ObjectStore:    s3Client,
		Extractor:      geminiClient,
		BucketName:     cfg.BucketName,
		MaxConcurrency: cfg.ExtractMaxConcurrency,
		Tracer:         tel.Tracer,
		Meter:          tel.Meter,
		Logger:         extractLogger,
	}
	extractSvc, err := extract.NewService(extractCfg)
	if err != nil {
		return fmt.Errorf("initialize extract service: %w", err)
	}

	extractWorkerCfg := worker.TimedWorkerConfig{
		Logger:   extractLogger,
		Interval: cfg.ExtractInterval,
		Task: func(workerCtx context.Context) error {
			return extractSvc.Execute(workerCtx)
		},
	}

	extractWorker := worker.NewTimedWorker(extractWorkerCfg)
	wg.Add(1)
	go func() {
		defer wg.Done()
		extractWorker.Run(ctx)
	}()

	// Block until canceled by OS
	<-ctx.Done()
	logger.Info("shutdown signal received, waiting for workers to finish...")

	// Shutdown timeout
	shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer shutdownCancel()

	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()

	select {
	case <-done:
		logger.InfoContext(shutdownCtx, "all workers shut down cleanly")
	case <-shutdownCtx.Done():
		logger.ErrorContext(shutdownCtx, "shutdown timeout exceeded, forcing exit")
		return nil
	}

	return nil
}

func loadEnv() (config.Config, error) {
	// Load config
	cfg, err := config.Load()
	if err != nil {
		return config.Config{}, fmt.Errorf("configuration failure: %w", err)
	}

	return cfg, nil
}
