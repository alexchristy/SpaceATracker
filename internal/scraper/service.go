// Package scraper scrapes schedules and documents from Space-A terminal pages.
package scraper

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"

	"github.com/alexchristy/SpaceATracker/internal/scraper/docparse"
	"github.com/alexchristy/SpaceATracker/internal/scraper/nameparse"
	"github.com/alexchristy/SpaceATracker/internal/store"
	"github.com/alexchristy/SpaceATracker/internal/store/dbgen"
	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

// ServiceName is the canonical name of the scraper service in logging and telemetry spans.
const (
	ServiceName            = "scraper"
	scrapeMargin           = 10 * time.Second
	S3SafeTimeMillisFormat = "2006-01-02T15-04-05.000Z"
)

// Store defines the persistence contract for scraped terminals.
type Store interface {
	GetTerminalURLs(ctx context.Context) ([]string, error)
	UpsertTerminal(ctx context.Context, name, url string) (result terminal.Terminal, IsNew bool, err error)
	UpsertTerminalReview(ctx context.Context, cfg terminal.ReviewCfg) error
	InsertDocumentIfNew(ctx context.Context, terminalId int, docType terminal.DocumentType, docFormat terminal.DocumentFormat, docURL, hash string) (docId int, discoveredAt time.Time, err error)
	SetDocumentReady(ctx context.Context, docId int, archiveURL string) error
}

// Scraper defines the network fetching contract for retrieving raw web payloads.
type Scraper interface {
	Get(ctx context.Context, URL string) ([]byte, error)
}

type S3Client interface {
	UploadFile(ctx context.Context, bucketName string, key string, file io.Reader) error
	PublicObjectLocation(bucket, key string) (string, error)
}

type Parsers struct {
	Name        *nameparse.Parser
	Schedule72h *docparse.Parser
}

type ScraperTimingCfg struct {
	// In seconds
	MaxStartJitter     time.Duration
	BaselineInterval   time.Duration
	BurstInterval      time.Duration
	BurstBackoffFactor float64
}

// Service orchestrates terminal scraping and schedule/document discovery.
type Service struct {
	store      Store
	scraper    Scraper
	s3         S3Client
	bucketName string
	timing     ScraperTimingCfg
	tracer     trace.Tracer
	meter      metric.Meter
	logger     *slog.Logger
	parsers    Parsers
}

type ScraperSvcCfg struct {
	Store      Store
	Scraper    Scraper
	S3Client   S3Client
	BucketName string
	TimingCfg  ScraperTimingCfg
	Tracer     trace.Tracer
	Meter      metric.Meter
	Logger     *slog.Logger
	Parsers    *Parsers
}

// NewService constructs a scraper service with required dependencies.
func NewService(cfg *ScraperSvcCfg) (*Service, error) {
	var parsers Parsers
	if cfg.Parsers != nil {
		parsers = *cfg.Parsers
	}

	if parsers.Name == nil {
		nameParser, err := NewDefaultNameParser(cfg.Meter)
		if err != nil {
			return nil, err
		}
		parsers.Name = nameParser
	}

	if parsers.Schedule72h == nil {
		schedule72hParser, err := NewDefaultSchedule72hParser(cfg.Meter)
		if err != nil {
			return nil, err
		}
		parsers.Schedule72h = schedule72hParser
	}

	return &Service{
		store:      cfg.Store,
		scraper:    cfg.Scraper,
		s3:         cfg.S3Client,
		bucketName: cfg.BucketName,
		timing:     cfg.TimingCfg,
		tracer:     cfg.Tracer,
		meter:      cfg.Meter,
		logger:     cfg.Logger,
		parsers:    parsers,
	}, nil
}

type NameParser interface {
	Execute(ctx context.Context, data []byte) (string, error)
}

type DocumentParser interface {
	Execute(ctx context.Context, data []byte) ([]*url.URL, error)
}

func NewDefaultNameParser(meter metric.Meter) (*nameparse.Parser, error) {
	p, err := nameparse.NewParser(meter)
	if err != nil {
		return nil, fmt.Errorf("create terminal name parser: %w", err)
	}

	p.Register(nameparse.NewPhotoDashboard())
	p.Register(nameparse.NewHeadTitle())
	p.Register(nameparse.NewSiteTitle())
	return p, nil
}

func NewDefaultSchedule72hParser(meter metric.Meter) (*docparse.Parser, error) {
	p, err := docparse.NewParser(meter)
	if err != nil {
		return nil, fmt.Errorf("create 72h schedule parser: %w", err)
	}

	p.Register(docparse.NewLittleBlue())
	p.Register(docparse.NewPng72h())
	p.Register(docparse.NewLittleBlueEncoded())
	p.Register(docparse.NewLittleBlueShortAlt())
	p.Register(docparse.NewMiATagTitle())
	return p, nil
}

func (s *Service) Execute(ctx context.Context) (err error) {
	// Fetch discovered terminal URLs
	urls, err := s.store.GetTerminalURLs(ctx)
	if err != nil {
		return fmt.Errorf("retrieve discovered terminal URLs: %w", err)
	}

	if len(urls) < 1 {
		s.logger.WarnContext(ctx, "no terminal URLs found")
		return nil
	}

	var wg sync.WaitGroup
	for _, terminalURL := range urls {
		wg.Add(1)

		cycleId := fmt.Sprintf("%016x", rand.Uint64())
		taskLogger := s.logger.With(
			slog.String("terminal_url", terminalURL),
			slog.String("cycle_id", cycleId),
		)

		go func(targetURL string, logger *slog.Logger) {
			defer wg.Done()
			if err := s.runBurstableScraper(ctx, targetURL, logger); err != nil {
				logger.ErrorContext(ctx, "terminal scrape worker failed", slog.Any("error", err))
			}
		}(terminalURL, taskLogger)
	}

	wg.Wait()
	s.logger.InfoContext(ctx, "terminal scraping finished")

	return nil
}

func (s *Service) runBurstableScraper(ctx context.Context, terminalURL string, logger *slog.Logger) error {
	if err := waitJitter(ctx, s.timing.MaxStartJitter, logger); err != nil {
		return err
	}

	// Scrape terminal initially
	foundNew, err := s.scrapeTerminal(ctx, terminalURL, logger, "baseline")
	if err != nil {
		return fmt.Errorf("initial scrape terminal: %w", err)
	}
	if !foundNew {
		return nil
	}

	// New document found --> burst scraping
	currentInterval := s.timing.BurstInterval
	timer := time.NewTimer(currentInterval)
	defer timer.Stop()

	burstAttempt := 1
	for {
		// Rate ceiling check
		if currentInterval >= s.timing.BaselineInterval {
			logger.InfoContext(ctx, "burst backoff decayed to baseline rate; ending burst mode")
			return nil
		}

		// Time window budget check
		if deadline, hasDeadline := ctx.Deadline(); hasDeadline {
			if remaining := time.Until(deadline); remaining < (currentInterval + scrapeMargin) {
				logger.InfoContext(
					ctx, "burst window budget exhausted; yielding to next baseline interval",
					slog.Duration("remaining_budget", remaining),
					slog.Duration("next_interval", currentInterval),
				)
				return nil
			}
		}

		timer.Reset(currentInterval)
		logger.InfoContext(
			ctx, "scheduled burst scrape",
			slog.Int("burst_attempt", burstAttempt),
			slog.Duration("burst_interval", currentInterval),
		)

		select {
		case <-ctx.Done():
			return ctx.Err()

		case <-timer.C:
			burstPhase := fmt.Sprintf("burst_%d", burstAttempt)
			foundNew, err := s.scrapeTerminal(ctx, terminalURL, logger, burstPhase)
			if err != nil {
				return fmt.Errorf("burst scrape terminal (%s): %w", burstPhase, err)
			}

			currentInterval = s.timing.nextBurstInterval(currentInterval, foundNew)
			burstAttempt++
		}
	}
}

func (t ScraperTimingCfg) nextBurstInterval(current time.Duration, foundNew bool) time.Duration {
	if foundNew {
		return t.BurstInterval
	}

	return time.Duration(float64(current) * t.BurstBackoffFactor)
}

func waitJitter(ctx context.Context, maxJitter time.Duration, logger *slog.Logger) error {
	if maxJitter <= 0 {
		return nil
	}

	jitter := rand.N(maxJitter)
	logger.DebugContext(ctx, "selected jitter wait", slog.Duration("jitter", jitter))

	timer := time.NewTimer(jitter)
	defer timer.Stop()

	select {
	case <-timer.C:
		logger.DebugContext(ctx, "jitter wait complete")
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Service) scrapeTerminal(ctx context.Context, terminalURL string, logger *slog.Logger, phase string) (foundNew bool, err error) {
	// Start telemetry trace
	ctx, span := s.tracer.Start(ctx, ServiceName+".scrapeTerminal")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			logger.ErrorContext(ctx, "terminal scraping failed", slog.Any("error", err))
		}
		span.End()
	}()

	logger = logger.With(slog.String("scraper_phase", phase))
	span.SetAttributes(
		attribute.String("terminal_url", terminalURL),
		attribute.String("scraper_phase", phase),
	)

	// Parse URL and fail early. Used later for URL normalization.
	parsedTerminalURL, err := url.Parse(terminalURL)
	if err != nil {
		return false, fmt.Errorf("parse terminal URL: %w", err)
	}

	htmlBytes, err := s.scraper.Get(ctx, terminalURL)
	if err != nil {
		return false, fmt.Errorf("fetch terminal page: %w", err)
	}

	currentTerminal, err := s.syncTerminalMetadata(ctx, terminalURL, htmlBytes, logger)

	logger = logger.With(
		slog.Int("terminal_id", currentTerminal.Id),
		slog.String("terminal_name", currentTerminal.Name),
	)
	span.SetAttributes(
		attribute.Int("terminal_id", currentTerminal.Id),
		attribute.String("terminal_name", currentTerminal.Name),
	)

	// Parse 72h schedule URLs
	schedule72hURLs, err := s.parsers.Schedule72h.Execute(ctx, htmlBytes)
	if err != nil {
		return false, fmt.Errorf("parse 72h schedule URLs: %w", err)
	}
	schedule72hTasks := resolveDocumentTasks(parsedTerminalURL, terminal.DocumentTypeSchedule72h, schedule72hURLs)

	// Combine document tasks
	documentTasks := schedule72hTasks

	// Process documents
	var wg sync.WaitGroup
	var hasNew atomic.Bool

	for _, docTask := range documentTasks {
		wg.Add(1)

		go func() {
			defer wg.Done()

			taskLogger := logger.With(
				slog.String("document_type", string(docTask.DocType)),
				slog.String("document_url", docTask.SourceURL),
			)

			isNew, err := s.processDocument(ctx, currentTerminal, docTask, taskLogger)
			if err != nil {
				return
			}

			if isNew {
				hasNew.Store(true)
			}
		}()
	}

	wg.Wait()

	foundNew = hasNew.Load()
	if !foundNew {
		logger.InfoContext(ctx, "no new documents found")
	}

	return foundNew, nil
}

func (s *Service) processDocuments(ctx context.Context, sourceTerminal terminal.Terminal, tasks []ProcessDocumentCfg, logger *slog.Logger) bool {
	var wg sync.WaitGroup
	var hasNew atomic.Bool

	for _, docTask := range tasks {
		wg.Add(1)

		go func(task ProcessDocumentCfg) {
			defer wg.Done()

			taskLogger := logger.With(
				slog.String("document_type", string(task.DocType)),
				slog.String("document_url", task.SourceURL),
			)

			isNew, err := s.processDocument(ctx, sourceTerminal, task, taskLogger)
			if err != nil {
				taskLogger.ErrorContext(ctx, "failed to process document", slog.Any("error", err))
				return
			}

			if isNew {
				hasNew.Store(true)
			}
		}(docTask)
	}

	wg.Wait()
	return hasNew.Load()
}

func (s *Service) syncTerminalMetadata(ctx context.Context, terminalURL string, htmlBytes []byte, logger *slog.Logger) (terminal.Terminal, error) {
	rawName, err := s.parsers.Name.Execute(ctx, htmlBytes)
	if err != nil {
		return terminal.Terminal{}, fmt.Errorf("parse terminal name: %w", err)
	}

	terminalName, err := NormalizeTerminalName(rawName)
	if err != nil {
		return terminal.Terminal{}, fmt.Errorf("normalize terminal name: %w", err)
	}

	currentTerminal, isNew, err := s.store.UpsertTerminal(ctx, terminalName, terminalURL)
	if err != nil {
		return terminal.Terminal{}, fmt.Errorf("upsert terminal to database: %w", err)
	}

	// Not mission critical, so failures are logged and not propagated
	if reviewCfg, shouldSubmit := evalTerminalReview(currentTerminal, isNew, terminalName); shouldSubmit {
		logger.InfoContext(
			ctx, "submitting terminal review",
			slog.Int("terminal_id", currentTerminal.Id),
			slog.String("review_reason", string(reviewCfg.Reason)),
		)

		if err := s.store.UpsertTerminalReview(ctx, reviewCfg); err != nil {
			logger.WarnContext(
				ctx, "failed to submit terminal review",
				slog.Any("error", err),
				slog.Any("terminal_review_reason", reviewCfg.Reason),
				slog.Any("terminal_review_payload", reviewCfg.Payload),
			)
		}
	}

	return currentTerminal, nil
}

func evalTerminalReview(curr terminal.Terminal, isNew bool, scrapedName string) (review terminal.ReviewCfg, submitReview bool) {
	if isNew {
		return terminal.ReviewCfg{
			TerminalId: curr.Id,
			Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
			Payload: terminal.ReviewPayload{
				ProposedName: &scrapedName,
			},
		}, true
	}

	if scrapedName != curr.Name {
		currentName := curr.Name
		return terminal.ReviewCfg{
			TerminalId: curr.Id,
			Reason:     dbgen.TerminalReviewReasonNAMECHANGE,
			Payload: terminal.ReviewPayload{
				ProposedName: &scrapedName,
				CurrentName:  &currentName,
			},
		}, true
	}

	return terminal.ReviewCfg{}, false
}

type ProcessDocumentCfg struct {
	SourceURL string
	DocType   terminal.DocumentType
}

func resolveDocumentTasks(baseURL *url.URL, docType terminal.DocumentType, rawURLs []*url.URL) []ProcessDocumentCfg {
	tasks := make([]ProcessDocumentCfg, 0, len(rawURLs))
	for _, rawURL := range rawURLs {
		tasks = append(tasks, ProcessDocumentCfg{
			SourceURL: baseURL.ResolveReference(rawURL).String(),
			DocType:   docType,
		})
	}
	return tasks
}

func (s *Service) processDocument(ctx context.Context, sourceTerminal terminal.Terminal, docCfg ProcessDocumentCfg, logger *slog.Logger) (isNew bool, err error) {
	// Start telemetry trace
	ctx, span := s.tracer.Start(ctx, ServiceName+".processDocument")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			logger.ErrorContext(ctx, "failed to process document", slog.Any("error", err))
		}
		span.End()
	}()

	docBytes, err := s.scraper.Get(ctx, docCfg.SourceURL)
	if err != nil {
		return false, fmt.Errorf("fetch document: %w", err)
	}

	// Hash
	digestArray := sha256.Sum256(docBytes)
	hash := hex.EncodeToString(digestArray[:])

	// Format
	format, err := terminal.MatchDocFormat(bytes.NewReader(docBytes))
	if err != nil {
		return false, fmt.Errorf("detect document format: %w", err)
	}

	docId, discoveredAt, err := s.store.InsertDocumentIfNew(
		ctx,
		sourceTerminal.Id,
		docCfg.DocType,
		format,
		docCfg.SourceURL,
		hash,
	)
	if err != nil {
		if errors.Is(err, store.ErrDocumentExists) {
			return false, nil
		}

		return false, fmt.Errorf("add document to database: %w", err)
	}

	// NEW DOCUMENT BEYOND THIS POINT

	name := NameDocument(docCfg.DocType, sourceTerminal.Name, hash, discoveredAt, format)

	if err := s.s3.UploadFile(ctx, s.bucketName, name, bytes.NewReader(docBytes)); err != nil {
		return true, fmt.Errorf("upload document %d to s3 bucket: %w", docId, err)
	}

	archiveURL, err := s.s3.PublicObjectLocation(s.bucketName, name)
	if err != nil {
		return true, fmt.Errorf("generate s3 URL for document %d: %w", docId, err)
	}

	if err := s.store.SetDocumentReady(ctx, docId, archiveURL); err != nil {
		return true, fmt.Errorf("mark document %d ready: %w", docId, err)
	}

	logger.InfoContext(
		ctx, "new document found",
		slog.Int("document_id", docId),
		slog.String("document_hash", hash),
		slog.String("archive_url", archiveURL),
		slog.String("format", string(format)),
	)

	return true, nil
}

func FormatSortableTime(t time.Time) string {
	return t.UTC().Format(S3SafeTimeMillisFormat)
}

func NameDocument(docType terminal.DocumentType, terminalName, hash string, discoveredAt time.Time, format terminal.DocumentFormat) string {
	return fmt.Sprintf(
		"%s-%s-%s-%s.%s",
		docType,
		terminalName,
		hash,
		FormatSortableTime(discoveredAt),
		string(format),
	)
}
