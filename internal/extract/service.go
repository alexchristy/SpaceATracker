// Package extract extracts raw flight data from Space-A terminal documents.
package extract

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

// ServiceName is the canonical name of the extract service in logging and telemetry spans.
const ServiceName = "extract"

// Store defines the persistence contract for reading ready documents and saving extracted flights.
type Store interface {
	GetReadyDocuments(ctx context.Context) ([]terminal.DocumentWithTerminal, error)
	SaveRawFlights(ctx context.Context, docID int32, rawFlights []terminal.RawFlight) error
}

// ObjectStore defines the object storage contract for retrieving archived terminal documents.
type ObjectStore interface {
	DownloadFile(ctx context.Context, bucketName, key string) ([]byte, error)
	ObjectKeyFromURL(archiveURL string) (string, error)
}

// Extractor defines the GenAI contract for extracting scheduled flights from PDF payloads.
type Extractor interface {
	ExtractFlights(ctx context.Context, pdf []byte) (terminal.ExtractionResult, error)
}

type serviceMetrics struct {
	genaiTokens        metric.Int64Counter
	documentsProcessed metric.Int64Counter
	rawFlights         metric.Int64Counter
}

// Service orchestrates polling READY documents, downloading them from object storage,
// extracting raw flights via GenAI, and persisting results atomically to the database.
type Service struct {
	store          Store
	objectStore    ObjectStore
	extractor      Extractor
	bucketName     string
	maxConcurrency int
	tracer         trace.Tracer
	metrics        serviceMetrics
	logger         *slog.Logger
}

// ServiceConfig holds the dependencies and settings required to construct a Service.
type ServiceConfig struct {
	Store          Store
	ObjectStore    ObjectStore
	Extractor      Extractor
	BucketName     string
	MaxConcurrency int
	Tracer         trace.Tracer
	Meter          metric.Meter
	Logger         *slog.Logger
}

// NewService validates cfg, initializes OpenTelemetry metrics, and constructs an extraction Service.
func NewService(cfg *ServiceConfig) (*Service, error) {
	if err := validateConfig(cfg); err != nil {
		return nil, err
	}

	metrics, err := initMetrics(cfg.Meter)
	if err != nil {
		return nil, err
	}

	return &Service{
		store:          cfg.Store,
		objectStore:    cfg.ObjectStore,
		extractor:      cfg.Extractor,
		bucketName:     cfg.BucketName,
		maxConcurrency: cfg.MaxConcurrency,
		tracer:         cfg.Tracer,
		metrics:        metrics,
		logger:         cfg.Logger,
	}, nil
}

func validateConfig(cfg *ServiceConfig) error {
	if cfg == nil {
		return errors.New("extract service config cannot be nil")
	}
	if cfg.Store == nil {
		return errors.New("extract service store cannot be nil")
	}
	if cfg.ObjectStore == nil {
		return errors.New("extract service object store cannot be nil")
	}
	if cfg.Extractor == nil {
		return errors.New("extract service extractor cannot be nil")
	}
	if cfg.BucketName == "" {
		return errors.New("extract service bucket name cannot be empty")
	}
	if cfg.MaxConcurrency < 1 {
		return fmt.Errorf("extract service max concurrency must be at least 1, got %d", cfg.MaxConcurrency)
	}
	if cfg.Tracer == nil {
		return errors.New("extract service tracer cannot be nil")
	}
	if cfg.Meter == nil {
		return errors.New("extract service meter cannot be nil")
	}
	if cfg.Logger == nil {
		return errors.New("extract service logger cannot be nil")
	}
	return nil
}

func initMetrics(meter metric.Meter) (serviceMetrics, error) {
	genaiTokens, err := meter.Int64Counter(
		"extract_genai_tokens_total",
		metric.WithUnit("{token}"),
		metric.WithDescription("Total GenAI tokens consumed during raw flight extraction, split by token type and document media resolution."),
	)
	if err != nil {
		return serviceMetrics{}, fmt.Errorf("initialize extract genai tokens counter: %w", err)
	}

	documentsProcessed, err := meter.Int64Counter(
		"extract_documents_processed_total",
		metric.WithUnit("{document}"),
		metric.WithDescription("Total terminal documents processed by the extraction stage, grouped by outcome, type, and format."),
	)
	if err != nil {
		return serviceMetrics{}, fmt.Errorf("initialize extract documents processed counter: %w", err)
	}

	rawFlights, err := meter.Int64Counter(
		"extract_raw_flights_total",
		metric.WithUnit("{flight}"),
		metric.WithDescription("Total raw (un-deduplicated) flights extracted per terminal."),
	)
	if err != nil {
		return serviceMetrics{}, fmt.Errorf("initialize extract raw flights counter: %w", err)
	}

	return serviceMetrics{
		genaiTokens:        genaiTokens,
		documentsProcessed: documentsProcessed,
		rawFlights:         rawFlights,
	}, nil
}

// Execute fetches all READY PDF documents and processes them concurrently using a bounded worker pool.
// Per-document failures are isolated, logged, and metered so one bad document does not abort the cycle.
func (s *Service) Execute(ctx context.Context) (err error) {
	ctx, span := s.tracer.Start(ctx, ServiceName+".Execute")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	docs, err := s.store.GetReadyDocuments(ctx)
	if err != nil {
		return fmt.Errorf("retrieve ready documents: %w", err)
	}

	span.SetAttributes(attribute.Int("ready_documents", len(docs)))

	if len(docs) == 0 {
		s.logger.InfoContext(ctx, "no ready documents to extract")
		return nil
	}

	workerCount := min(s.maxConcurrency, len(docs))
	jobs := make(chan *terminal.DocumentWithTerminal)

	var (
		wg              sync.WaitGroup
		succeededCount  atomic.Int64
		failedCount     atomic.Int64
		rawFlightsTotal atomic.Int64
	)

	for range workerCount {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for doc := range jobs {
				if ctx.Err() != nil {
					return
				}

				docLogger := s.logger.With(
					slog.Int64("document_id", int64(doc.Document.ID)),
					slog.Int64("terminal_id", int64(doc.Terminal.ID)),
					slog.String("terminal_name", doc.Terminal.Name),
				)

				flightCount, procErr := s.processDocument(ctx, doc, docLogger)
				if procErr != nil {
					failedCount.Add(1)
					continue
				}

				succeededCount.Add(1)
				rawFlightsTotal.Add(int64(flightCount))
			}
		}()
	}

	dispatched := 0
dispatchLoop:
	for i := range docs {
		select {
		case <-ctx.Done():
			break dispatchLoop
		case jobs <- &docs[i]:
			dispatched++
		}
	}
	close(jobs)
	wg.Wait()

	succeeded := succeededCount.Load()
	failed := failedCount.Load()
	extractedFlights := rawFlightsTotal.Load()

	span.SetAttributes(
		attribute.Int("dispatched_documents", dispatched),
		attribute.Int64("succeeded_documents", succeeded),
		attribute.Int64("failed_documents", failed),
		attribute.Int64("raw_flights_extracted", extractedFlights),
	)

	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(ctxErr, context.DeadlineExceeded) {
			s.logger.WarnContext(
				ctx, "extraction cycle deadline reached; remaining documents deferred to next cycle",
				slog.Int("dispatched_documents", dispatched),
				slog.Int("ready_documents", len(docs)),
				slog.Int64("succeeded_documents", succeeded),
				slog.Int64("failed_documents", failed),
			)
		} else {
			s.logger.InfoContext(
				ctx, "extraction cycle canceled",
				slog.Any("error", ctxErr),
				slog.Int("dispatched_documents", dispatched),
				slog.Int("ready_documents", len(docs)),
			)
		}
		return nil
	}

	s.logger.InfoContext(
		ctx, "flight extraction cycle finished",
		slog.Int("ready_documents", len(docs)),
		slog.Int64("succeeded_documents", succeeded),
		slog.Int64("failed_documents", failed),
		slog.Int64("raw_flights_extracted", extractedFlights),
	)

	return nil
}

func (s *Service) processDocument(ctx context.Context, item *terminal.DocumentWithTerminal, logger *slog.Logger) (flightCount int, err error) {
	ctx, span := s.tracer.Start(ctx, ServiceName+".processDocument")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			s.recordDocumentMetric(ctx, &item.Document, "error")
			logger.ErrorContext(ctx, "failed to extract flights from document", slog.Any("error", err))
		}
		span.End()
	}()

	span.SetAttributes(
		attribute.Int64("document_id", int64(item.Document.ID)),
		attribute.Int64("terminal_id", int64(item.Terminal.ID)),
		attribute.String("terminal_name", item.Terminal.Name),
		attribute.String("document_type", string(item.Document.Type)),
		attribute.String("document_format", string(item.Document.Format)),
		attribute.String("archive_url", item.Document.ArchiveURL),
	)

	objectKey, err := s.objectStore.ObjectKeyFromURL(item.Document.ArchiveURL)
	if err != nil {
		return 0, fmt.Errorf("resolve object key from archive URL: %w", err)
	}

	pdfBytes, err := s.objectStore.DownloadFile(ctx, s.bucketName, objectKey)
	if err != nil {
		return 0, fmt.Errorf("download document from object store: %w", err)
	}

	result, err := s.extractor.ExtractFlights(ctx, pdfBytes)
	if err != nil {
		return 0, fmt.Errorf("extract flights via genai: %w", err)
	}

	// Meter token usage immediately so GenAI spend is captured even if DB persistence fails.
	s.recordTokenMetrics(ctx, &result)

	if err = s.store.SaveRawFlights(ctx, item.Document.ID, result.Flights); err != nil {
		return 0, fmt.Errorf("save extracted raw flights: %w", err)
	}

	flightCount = len(result.Flights)
	s.recordDocumentMetric(ctx, &item.Document, "success")
	if flightCount > 0 {
		s.recordRawFlightsMetric(ctx, item, int64(flightCount))
	}

	span.SetAttributes(
		attribute.Int("extracted_flights", flightCount),
		attribute.Int("response_bytes", result.ResponseBytes),
	)

	logger.InfoContext(
		ctx, "extracted flights from document",
		slog.Int("extracted_flights", flightCount),
		slog.Int("response_bytes", result.ResponseBytes),
		slog.Int64("prompt_tokens", result.Usage.PromptTokens),
		slog.Int64("response_tokens", result.Usage.ResponseTokens),
		slog.Int64("thought_tokens", result.Usage.ThoughtTokens),
	)

	return flightCount, nil
}

func (s *Service) recordTokenMetrics(ctx context.Context, result *terminal.ExtractionResult) {
	baseAttrs := []attribute.KeyValue{
		attribute.String("media.resolution", result.MediaResolution),
		attribute.String("model", result.Model),
	}

	if result.Usage.PromptTokens > 0 {
		s.metrics.genaiTokens.Add(ctx, result.Usage.PromptTokens, metric.WithAttributes(
			append(baseAttrs, attribute.String("token.type", "prompt"))...,
		))
	}
	if result.Usage.ResponseTokens > 0 {
		s.metrics.genaiTokens.Add(ctx, result.Usage.ResponseTokens, metric.WithAttributes(
			append(baseAttrs, attribute.String("token.type", "response"))...,
		))
	}
	if result.Usage.ThoughtTokens > 0 {
		s.metrics.genaiTokens.Add(ctx, result.Usage.ThoughtTokens, metric.WithAttributes(
			append(baseAttrs, attribute.String("token.type", "thought"))...,
		))
	}
}

func (s *Service) recordDocumentMetric(ctx context.Context, doc *terminal.Document, status string) {
	s.metrics.documentsProcessed.Add(ctx, 1, metric.WithAttributes(
		attribute.String("status", status),
		attribute.String("document.type", string(doc.Type)),
		attribute.String("document.format", string(doc.Format)),
	))
}

func (s *Service) recordRawFlightsMetric(ctx context.Context, item *terminal.DocumentWithTerminal, count int64) {
	s.metrics.rawFlights.Add(ctx, count, metric.WithAttributes(
		attribute.Int64("terminal.id", int64(item.Terminal.ID)),
		attribute.String("terminal.name", item.Terminal.Name),
		attribute.String("document.type", string(item.Document.Type)),
	))
}
