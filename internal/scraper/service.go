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
const ServiceName = "scraper"

// S3SafeTimeMillisFormat is an RFC3339-like UTC timestamp layout with hyphens in place of colons
// so document object keys remain S3-safe and lexicographically sortable.
const S3SafeTimeMillisFormat = "2006-01-02T15-04-05.000Z"

const scrapeMargin = 10 * time.Second

// Store defines the persistence contract for scraped terminals.
type Store interface {
	GetTerminalURLs(ctx context.Context) ([]string, error)
	UpsertTerminal(ctx context.Context, name, url string) (result terminal.Terminal, isNew bool, err error)
	UpsertTerminalReview(ctx context.Context, cfg terminal.ReviewCfg) error
	InsertDocumentIfNew(ctx context.Context, terminalID int32, docType terminal.DocumentType, docFormat terminal.DocumentFormat, docURL, hash string) (docID int32, discoveredAt time.Time, err error)
	SetDocumentReady(ctx context.Context, docID int32, archiveURL string) error
}

// Scraper defines the network fetching contract for retrieving raw web payloads.
type Scraper interface {
	Get(ctx context.Context, URL string) ([]byte, error)
}

// S3Client defines the object storage contract for archiving scraped documents.
type S3Client interface {
	UploadFile(ctx context.Context, bucketName, key string, file io.Reader) error
	PublicObjectLocation(bucket, key string) (string, error)
}

// Parsers bundles the HTML parsers used to extract terminal metadata and schedule URLs.
type Parsers struct {
	Name        NameParser
	Schedule72h DocumentParser
}

// TimingConfig configures baseline cadence, jitter, and burst backoff for terminal scraping.
type TimingConfig struct {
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
	timing     TimingConfig
	tracer     trace.Tracer
	meter      metric.Meter
	logger     *slog.Logger
	parsers    Parsers
}

// ServiceConfig holds the dependencies and settings required to construct a Service.
type ServiceConfig struct {
	Store      Store
	Scraper    Scraper
	S3Client   S3Client
	BucketName string
	Timing     TimingConfig
	Tracer     trace.Tracer
	Meter      metric.Meter
	Logger     *slog.Logger
	Parsers    *Parsers
}

// NewService constructs a scraper service with required dependencies.
func NewService(cfg *ServiceConfig) (*Service, error) {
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
		timing:     cfg.Timing,
		tracer:     cfg.Tracer,
		meter:      cfg.Meter,
		logger:     cfg.Logger,
		parsers:    parsers,
	}, nil
}

// NameParser extracts a raw terminal name from a scraped terminal HTML page.
type NameParser interface {
	Execute(ctx context.Context, data []byte) (string, error)
}

// DocumentParser extracts schedule document URLs from a scraped terminal HTML page.
type DocumentParser interface {
	Execute(ctx context.Context, data []byte) ([]*url.URL, error)
}

// NewDefaultNameParser constructs a terminal name parser registered with the default strategies.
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

// NewDefaultSchedule72hParser constructs a 72-hour schedule parser registered with the default strategies.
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

// Execute loads discovered terminal URLs and runs a concurrent burstable scrape worker for each terminal.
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

		cycleID := fmt.Sprintf("%016x", rand.Uint64()) //nolint:gosec // Non-cryptographic correlation ID for structured logs.
		taskLogger := s.logger.With(
			slog.String("terminal_url", terminalURL),
			slog.String("cycle_id", cycleID),
		)

		go func(targetURL string, logger *slog.Logger) {
			defer wg.Done()
			// Scrape failures and context cancellations are logged where they occur.
			_ = s.runBurstableScraper(ctx, targetURL, logger)
		}(terminalURL, taskLogger)
	}

	wg.Wait()
	s.logger.InfoContext(ctx, "terminal scraping finished")

	return nil
}

func (s *Service) runBurstableScraper(ctx context.Context, terminalURL string, logger *slog.Logger) error {
	if err := waitJitter(ctx, s.timing.MaxStartJitter, logger); err != nil {
		if errors.Is(err, context.Canceled) {
			logger.InfoContext(ctx, "terminal scrape canceled during jitter wait", slog.Any("error", err))
		} else {
			logger.WarnContext(ctx, "terminal scrape aborted during jitter wait", slog.Any("error", err))
		}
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
			err := ctx.Err()
			if errors.Is(err, context.Canceled) {
				logger.InfoContext(ctx, "burst scrape canceled", slog.Any("error", err))
			} else {
				logger.WarnContext(ctx, "burst scrape aborted", slog.Any("error", err))
			}
			return err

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

func (t TimingConfig) nextBurstInterval(current time.Duration, foundNew bool) time.Duration {
	if foundNew {
		return t.BurstInterval
	}

	return time.Duration(float64(current) * t.BurstBackoffFactor)
}

func waitJitter(ctx context.Context, maxJitter time.Duration, logger *slog.Logger) error {
	if maxJitter <= 0 {
		return nil
	}

	jitter := rand.N(maxJitter) //nolint:gosec // Non-cryptographic jitter for scrape scheduling.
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
	if err != nil {
		return false, fmt.Errorf("sync terminal metadata: %w", err)
	}

	logger = logger.With(
		slog.Int64("terminal_id", int64(currentTerminal.ID)),
		slog.String("terminal_name", currentTerminal.Name),
	)
	span.SetAttributes(
		attribute.Int64("terminal_id", int64(currentTerminal.ID)),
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

	foundNew = s.processDocuments(ctx, currentTerminal, documentTasks, logger)
	if !foundNew {
		logger.InfoContext(ctx, "no new documents found")
	}

	return foundNew, nil
}

func (s *Service) processDocuments(ctx context.Context, sourceTerminal terminal.Terminal, tasks []documentTask, logger *slog.Logger) bool {
	var wg sync.WaitGroup
	var hasNew atomic.Bool

	for _, docTask := range tasks {
		wg.Add(1)

		go func(task documentTask) {
			defer wg.Done()

			taskLogger := logger.With(
				slog.String("document_type", string(task.DocType)),
				slog.String("document_url", task.SourceURL),
			)

			isNew, err := s.processDocument(ctx, sourceTerminal, task, taskLogger)
			if err != nil {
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
			slog.Int64("terminal_id", int64(currentTerminal.ID)),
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
			TerminalID: curr.ID,
			Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
			Payload: terminal.ReviewPayload{
				ProposedName: &scrapedName,
			},
		}, true
	}

	if scrapedName != curr.Name {
		currentName := curr.Name
		return terminal.ReviewCfg{
			TerminalID: curr.ID,
			Reason:     dbgen.TerminalReviewReasonNAMECHANGE,
			Payload: terminal.ReviewPayload{
				ProposedName: &scrapedName,
				CurrentName:  &currentName,
			},
		}, true
	}

	return terminal.ReviewCfg{}, false
}

type documentTask struct {
	SourceURL string
	DocType   terminal.DocumentType
}

func resolveDocumentTasks(baseURL *url.URL, docType terminal.DocumentType, rawURLs []*url.URL) []documentTask {
	tasks := make([]documentTask, 0, len(rawURLs))
	for _, rawURL := range rawURLs {
		tasks = append(tasks, documentTask{
			SourceURL: baseURL.ResolveReference(rawURL).String(),
			DocType:   docType,
		})
	}
	return tasks
}

func (s *Service) processDocument(ctx context.Context, sourceTerminal terminal.Terminal, docCfg documentTask, logger *slog.Logger) (isNew bool, err error) {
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

	docID, discoveredAt, err := s.store.InsertDocumentIfNew(
		ctx,
		sourceTerminal.ID,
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

	if err = s.s3.UploadFile(ctx, s.bucketName, name, bytes.NewReader(docBytes)); err != nil {
		return true, fmt.Errorf("upload document %d to s3 bucket: %w", docID, err)
	}

	archiveURL, err := s.s3.PublicObjectLocation(s.bucketName, name)
	if err != nil {
		return true, fmt.Errorf("generate s3 URL for document %d: %w", docID, err)
	}

	if err = s.store.SetDocumentReady(ctx, docID, archiveURL); err != nil {
		return true, fmt.Errorf("mark document %d ready: %w", docID, err)
	}

	logger.InfoContext(
		ctx, "new document found",
		slog.Int64("document_id", int64(docID)),
		slog.String("document_hash", hash),
		slog.String("archive_url", archiveURL),
		slog.String("format", string(format)),
	)

	return true, nil
}

// FormatSortableTime formats t in UTC using S3SafeTimeMillisFormat.
func FormatSortableTime(t time.Time) string {
	return t.UTC().Format(S3SafeTimeMillisFormat)
}

// NameDocument constructs the deterministic S3 object key for a scraped terminal document.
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
