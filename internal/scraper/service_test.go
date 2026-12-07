package scraper_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"log/slog"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/metric/noop"

	"github.com/alexchristy/SpaceATracker/internal/scraper"
	"github.com/alexchristy/SpaceATracker/internal/store"
	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

type failingMeter struct {
	noop.Meter

	failOnCall int32
	calls      atomic.Int32
	err        error
}

var _ metric.Meter = (*failingMeter)(nil)

func (m *failingMeter) Int64Counter(name string, options ...metric.Int64CounterOption) (metric.Int64Counter, error) {
	call := m.calls.Add(1)
	if m.failOnCall == 0 || call == m.failOnCall {
		return nil, m.err
	}

	return m.Meter.Int64Counter(name, options...)
}

type uploadRecord struct {
	Bucket string
	Key    string
	Body   []byte
}

type setReadyRecord struct {
	DocID      int32
	ArchiveURL string
}

type stubStore struct {
	mu sync.Mutex

	getTerminalURLsFn      func(ctx context.Context) ([]string, error)
	upsertTerminalFn       func(ctx context.Context, name, pageURL string) (terminal.Terminal, bool, error)
	upsertTerminalReviewFn func(ctx context.Context, cfg terminal.ReviewCfg) error
	insertDocumentIfNewFn  func(ctx context.Context, terminalID int32, docType terminal.DocumentType, docFormat terminal.DocumentFormat, docURL, hash string) (int32, time.Time, error)
	setDocumentReadyFn     func(ctx context.Context, docID int32, archiveURL string) error

	setReadyCalls []setReadyRecord
}

var _ scraper.Store = (*stubStore)(nil)

func (s *stubStore) GetTerminalURLs(ctx context.Context) ([]string, error) {
	if s.getTerminalURLsFn != nil {
		return s.getTerminalURLsFn(ctx)
	}

	return nil, nil
}

func (s *stubStore) UpsertTerminal(ctx context.Context, name, pageURL string) (terminal.Terminal, bool, error) {
	if s.upsertTerminalFn != nil {
		return s.upsertTerminalFn(ctx, name, pageURL)
	}

	return terminal.Terminal{ID: 1, Name: name, PageURL: pageURL}, false, nil
}

func (s *stubStore) UpsertTerminalReview(ctx context.Context, cfg terminal.ReviewCfg) error {
	if s.upsertTerminalReviewFn != nil {
		return s.upsertTerminalReviewFn(ctx, cfg)
	}

	return nil
}

func (s *stubStore) InsertDocumentIfNew(
	ctx context.Context,
	terminalID int32,
	docType terminal.DocumentType,
	docFormat terminal.DocumentFormat,
	docURL, hash string,
) (int32, time.Time, error) {
	if s.insertDocumentIfNewFn != nil {
		return s.insertDocumentIfNewFn(ctx, terminalID, docType, docFormat, docURL, hash)
	}

	return 1, time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC), nil
}

func (s *stubStore) SetDocumentReady(ctx context.Context, docID int32, archiveURL string) error {
	s.mu.Lock()
	s.setReadyCalls = append(s.setReadyCalls, setReadyRecord{
		DocID:      docID,
		ArchiveURL: archiveURL,
	})
	s.mu.Unlock()

	if s.setDocumentReadyFn != nil {
		return s.setDocumentReadyFn(ctx, docID, archiveURL)
	}

	return nil
}

type stubScraper struct {
	mu sync.Mutex

	getFn      func(ctx context.Context, targetURL string) ([]byte, error)
	callCounts map[string]int
}

var _ scraper.Scraper = (*stubScraper)(nil)

func (s *stubScraper) Get(ctx context.Context, targetURL string) ([]byte, error) {
	s.mu.Lock()
	if s.callCounts == nil {
		s.callCounts = make(map[string]int)
	}
	s.callCounts[targetURL]++
	s.mu.Unlock()

	if s.getFn != nil {
		return s.getFn(ctx, targetURL)
	}

	return nil, nil
}

func (s *stubScraper) callsFor(targetURL string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.callCounts[targetURL]
}

func (s *stubScraper) totalCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	total := 0
	for _, c := range s.callCounts {
		total += c
	}

	return total
}

type stubS3Client struct {
	mu sync.Mutex

	uploadFileFn           func(ctx context.Context, bucketName, key string, file io.Reader) error
	publicObjectLocationFn func(bucket, key string) (string, error)
	uploads                []uploadRecord
}

var _ scraper.S3Client = (*stubS3Client)(nil)

func (s *stubS3Client) UploadFile(ctx context.Context, bucketName, key string, file io.Reader) error {
	body, err := io.ReadAll(file)
	if err != nil {
		return err
	}

	s.mu.Lock()
	s.uploads = append(s.uploads, uploadRecord{
		Bucket: bucketName,
		Key:    key,
		Body:   body,
	})
	s.mu.Unlock()

	if s.uploadFileFn != nil {
		return s.uploadFileFn(ctx, bucketName, key, bytes.NewReader(body))
	}

	return nil
}

func (s *stubS3Client) PublicObjectLocation(bucket, key string) (string, error) {
	if s.publicObjectLocationFn != nil {
		return s.publicObjectLocationFn(bucket, key)
	}

	return "https://" + bucket + ".s3.example.com/" + key, nil
}

type stubNameParser struct {
	executeFn func(ctx context.Context, data []byte) (string, error)
	calls     atomic.Int32
}

var _ scraper.NameParser = (*stubNameParser)(nil)

func (p *stubNameParser) Execute(ctx context.Context, data []byte) (string, error) {
	p.calls.Add(1)
	if p.executeFn != nil {
		return p.executeFn(ctx, data)
	}

	return "Altus AFB Passenger Terminal", nil
}

type stubDocumentParser struct {
	executeFn func(ctx context.Context, data []byte) ([]*url.URL, error)
	calls     atomic.Int32
}

var _ scraper.DocumentParser = (*stubDocumentParser)(nil)

func (p *stubDocumentParser) Execute(ctx context.Context, data []byte) ([]*url.URL, error) {
	p.calls.Add(1)
	if p.executeFn != nil {
		return p.executeFn(ctx, data)
	}

	return nil, nil
}

func TestFormatSortableTime(t *testing.T) {
	t.Parallel()

	plusThree := time.FixedZone("UTC+3", 3*60*60)
	minusFive := time.FixedZone("UTC-5", -5*60*60)

	tests := []struct {
		name  string
		input time.Time
		want  string
	}{
		{
			name:  "utc timestamp with milliseconds",
			input: time.Date(2026, 9, 16, 14, 30, 45, 123_000_000, time.UTC),
			want:  "2026-09-16T14-30-45.123Z",
		},
		{
			name:  "zero-padded milliseconds",
			input: time.Date(2026, 1, 2, 3, 4, 5, 5_000_000, time.UTC),
			want:  "2026-01-02T03-04-05.005Z",
		},
		{
			name:  "zero milliseconds preserved",
			input: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
			want:  "2026-12-07T00-00-00.000Z",
		},
		{
			name:  "positive offset converted to utc",
			input: time.Date(2026, 9, 16, 17, 30, 45, 789_000_000, plusThree),
			want:  "2026-09-16T14-30-45.789Z",
		},
		{
			name:  "negative offset crossing midnight converted to utc",
			input: time.Date(2026, 9, 16, 22, 15, 0, 50_000_000, minusFive),
			want:  "2026-09-17T03-15-00.050Z",
		},
		{
			name:  "sub-millisecond nanoseconds truncated",
			input: time.Date(2026, 9, 16, 14, 30, 45, 123_999_999, time.UTC),
			want:  "2026-09-16T14-30-45.123Z",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := scraper.FormatSortableTime(tt.input); got != tt.want {
				t.Errorf("FormatSortableTime(%v) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestNameDocument(t *testing.T) {
	t.Parallel()

	plusThree := time.FixedZone("UTC+3", 3*60*60)

	tests := []struct {
		name         string
		docType      terminal.DocumentType
		terminalName string
		hash         string
		discoveredAt time.Time
		format       terminal.DocumentFormat
		want         string
	}{
		{
			name:         "pdf schedule in utc",
			docType:      terminal.DocumentTypeSchedule72h,
			terminalName: "Altus AFB Passenger Terminal",
			hash:         "deadbeef",
			discoveredAt: time.Date(2026, 9, 16, 14, 30, 45, 123_000_000, time.UTC),
			format:       terminal.DocumentFormatPdf,
			want:         "schedule_72h-Altus AFB Passenger Terminal-deadbeef-2026-09-16T14-30-45.123Z.pdf",
		},
		{
			name:         "pptx schedule with non-utc timezone",
			docType:      terminal.DocumentTypeSchedule72h,
			terminalName: "JB Lewis-McChord",
			hash:         "0123456789abcdef",
			discoveredAt: time.Date(2026, 9, 16, 17, 5, 9, 7_000_000, plusThree),
			format:       terminal.DocumentFormatPptx,
			want:         "schedule_72h-JB Lewis-McChord-0123456789abcdef-2026-09-16T14-05-09.007Z.pptx",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := scraper.NameDocument(tt.docType, tt.terminalName, tt.hash, tt.discoveredAt, tt.format)
			if got != tt.want {
				t.Errorf("NameDocument() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestNewDefaultNameParser(t *testing.T) {
	t.Parallel()

	t.Run("success", func(t *testing.T) {
		t.Parallel()

		_, meter := telemetrytest.SetupMeter(t)
		parser, err := scraper.NewDefaultNameParser(meter)
		if err != nil {
			t.Fatalf("NewDefaultNameParser() unexpected error: %v", err)
		}

		htmlPage := []byte(`<html><head id="Head"><title>Altus AFB Passenger Terminal</title></head></html>`)
		got, err := parser.Execute(t.Context(), htmlPage)
		if err != nil {
			t.Fatalf("parser.Execute() unexpected error: %v", err)
		}

		if want := "Altus AFB Passenger Terminal"; got != want {
			t.Errorf("parser.Execute() = %q, want %q", got, want)
		}
	})

	t.Run("meter error", func(t *testing.T) {
		t.Parallel()

		errMeter := errors.New("meter init failed")
		meter := &failingMeter{failOnCall: 1, err: errMeter}

		parser, err := scraper.NewDefaultNameParser(meter)
		if !errors.Is(err, errMeter) {
			t.Errorf("NewDefaultNameParser() error = %v, want %v", err, errMeter)
		}

		if parser != nil {
			t.Errorf("NewDefaultNameParser() = %v, want nil on error", parser)
		}
	})
}

func TestNewDefaultSchedule72hParser(t *testing.T) {
	t.Parallel()

	t.Run("success", func(t *testing.T) {
		t.Parallel()

		_, meter := telemetrytest.SetupMeter(t)
		parser, err := scraper.NewDefaultSchedule72hParser(meter)
		if err != nil {
			t.Fatalf("NewDefaultSchedule72hParser() unexpected error: %v", err)
		}

		htmlPage := []byte(`<html><body><a title="72-Hour Schedule" href="/docs/72h.pdf">72h</a></body></html>`)
		urls, err := parser.Execute(t.Context(), htmlPage)
		if err != nil {
			t.Fatalf("parser.Execute() unexpected error: %v", err)
		}

		if got, want := len(urls), 1; got != want {
			t.Fatalf("parser.Execute() returned %d URLs, want %d", got, want)
		}

		if got, want := urls[0].String(), "/docs/72h.pdf"; got != want {
			t.Errorf("parser.Execute()[0] = %q, want %q", got, want)
		}
	})

	t.Run("meter error", func(t *testing.T) {
		t.Parallel()

		errMeter := errors.New("meter init failed")
		meter := &failingMeter{failOnCall: 1, err: errMeter}

		parser, err := scraper.NewDefaultSchedule72hParser(meter)
		if !errors.Is(err, errMeter) {
			t.Errorf("NewDefaultSchedule72hParser() error = %v, want %v", err, errMeter)
		}

		if parser != nil {
			t.Errorf("NewDefaultSchedule72hParser() = %v, want nil on error", parser)
		}
	})
}

func TestNewService(t *testing.T) {
	t.Parallel()

	errMeter := errors.New("counter creation failed")

	tests := []struct {
		name             string
		meter            func(t *testing.T) metric.Meter
		parsers          *scraper.Parsers
		wantErr          error
		wantNameCalls    int32
		wantSched72Calls int32
	}{
		{
			name: "nil parsers wires default parsers",
			meter: func(t *testing.T) metric.Meter {
				t.Helper()
				_, meter := telemetrytest.SetupMeter(t)
				return meter
			},
			parsers: nil,
		},
		{
			name: "partial parsers wires missing schedule parser",
			meter: func(t *testing.T) metric.Meter {
				t.Helper()
				_, meter := telemetrytest.SetupMeter(t)
				return meter
			},
			parsers: &scraper.Parsers{
				Name: &stubNameParser{},
			},
			wantNameCalls: 1,
		},
		{
			name: "partial parsers wires missing name parser",
			meter: func(t *testing.T) metric.Meter {
				t.Helper()
				_, meter := telemetrytest.SetupMeter(t)
				return meter
			},
			parsers: &scraper.Parsers{
				Schedule72h: &stubDocumentParser{},
			},
			wantSched72Calls: 1,
		},
		{
			name: "injected parsers bypass default construction",
			meter: func(t *testing.T) metric.Meter {
				t.Helper()
				return &failingMeter{failOnCall: 0, err: errMeter}
			},
			parsers: &scraper.Parsers{
				Name:        &stubNameParser{},
				Schedule72h: &stubDocumentParser{},
			},
			wantNameCalls:    1,
			wantSched72Calls: 1,
		},
		{
			name: "default name parser meter failure",
			meter: func(t *testing.T) metric.Meter {
				t.Helper()
				return &failingMeter{failOnCall: 1, err: errMeter}
			},
			parsers: nil,
			wantErr: errMeter,
		},
		{
			name: "default schedule parser meter failure",
			meter: func(t *testing.T) metric.Meter {
				t.Helper()
				return &failingMeter{failOnCall: 2, err: errMeter}
			},
			parsers: nil,
			wantErr: errMeter,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, tracer := telemetrytest.SetupTracer(t)
			pageHTML := []byte(`<html><head id="Head"><title>Altus AFB Passenger Terminal</title></head><body><a title="72-Hour Schedule" href="/72h.pdf">72h</a></body></html>`)

			st := &stubStore{
				getTerminalURLsFn: func(context.Context) ([]string, error) {
					return []string{"https://amc.example.com/terminal"}, nil
				},
				insertDocumentIfNewFn: func(context.Context, int32, terminal.DocumentType, terminal.DocumentFormat, string, string) (int32, time.Time, error) {
					return 0, time.Time{}, store.ErrDocumentExists
				},
			}
			sc := &stubScraper{
				getFn: func(_ context.Context, targetURL string) ([]byte, error) {
					if targetURL == "https://amc.example.com/terminal" {
						return pageHTML, nil
					}
					return []byte("%PDF-1.7\n%doc"), nil
				},
			}

			var nameStub *stubNameParser
			var docStub *stubDocumentParser
			var parsersCopy *scraper.Parsers
			if tt.parsers != nil {
				copied := *tt.parsers
				if copied.Name != nil {
					nameStub = &stubNameParser{}
					copied.Name = nameStub
				}
				if copied.Schedule72h != nil {
					docStub = &stubDocumentParser{}
					copied.Schedule72h = docStub
				}
				parsersCopy = &copied
			}

			svc, err := scraper.NewService(&scraper.ScraperSvcCfg{
				Store:      st,
				Scraper:    sc,
				S3Client:   &stubS3Client{},
				BucketName: "test-bucket",
				Tracer:     tracer,
				Meter:      tt.meter(t),
				Logger:     slog.New(slog.DiscardHandler),
				Parsers:    parsersCopy,
			})

			if tt.wantErr != nil {
				if !errors.Is(err, tt.wantErr) {
					t.Errorf("NewService() error = %v, want %v", err, tt.wantErr)
				}
				if svc != nil {
					t.Errorf("NewService() = %v, want nil on error", svc)
				}
				return
			}

			if err != nil {
				t.Fatalf("NewService() unexpected error: %v", err)
			}

			if err := svc.Execute(t.Context()); err != nil {
				t.Fatalf("Execute() unexpected error: %v", err)
			}

			if nameStub != nil && nameStub.calls.Load() != tt.wantNameCalls {
				t.Errorf("injected NameParser calls = %d, want %d", nameStub.calls.Load(), tt.wantNameCalls)
			}

			if docStub != nil && docStub.calls.Load() != tt.wantSched72Calls {
				t.Errorf("injected Schedule72h parser calls = %d, want %d", docStub.calls.Load(), tt.wantSched72Calls)
			}
		})
	}
}

func TestService_Execute_GetTerminalURLsError(t *testing.T) {
	t.Parallel()

	errDB := errors.New("database unreachable")
	_, tracer := telemetrytest.SetupTracer(t)
	_, meter := telemetrytest.SetupMeter(t)

	sc := &stubScraper{}
	svc, err := scraper.NewService(&scraper.ScraperSvcCfg{
		Store: &stubStore{
			getTerminalURLsFn: func(context.Context) ([]string, error) {
				return nil, errDB
			},
		},
		Scraper:    sc,
		S3Client:   &stubS3Client{},
		BucketName: "test-bucket",
		Tracer:     tracer,
		Meter:      meter,
		Logger:     slog.New(slog.DiscardHandler),
		Parsers: &scraper.Parsers{
			Name:        &stubNameParser{},
			Schedule72h: &stubDocumentParser{},
		},
	})
	if err != nil {
		t.Fatalf("NewService() unexpected error: %v", err)
	}

	err = svc.Execute(t.Context())
	if !errors.Is(err, errDB) {
		t.Errorf("Execute() error = %v, want %v", err, errDB)
	}

	if got := sc.totalCalls(); got != 0 {
		t.Errorf("scraper total calls = %d, want 0", got)
	}
}

func TestService_Execute_NoTerminals(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		urls []string
	}{
		{name: "nil slice", urls: nil},
		{name: "empty slice", urls: []string{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			_, tracer := telemetrytest.SetupTracer(t)
			_, meter := telemetrytest.SetupMeter(t)
			sc := &stubScraper{}

			svc, err := scraper.NewService(&scraper.ScraperSvcCfg{
				Store: &stubStore{
					getTerminalURLsFn: func(context.Context) ([]string, error) {
						return tt.urls, nil
					},
				},
				Scraper:    sc,
				S3Client:   &stubS3Client{},
				BucketName: "test-bucket",
				Tracer:     tracer,
				Meter:      meter,
				Logger:     slog.New(slog.DiscardHandler),
				Parsers: &scraper.Parsers{
					Name:        &stubNameParser{},
					Schedule72h: &stubDocumentParser{},
				},
			})
			if err != nil {
				t.Fatalf("NewService() unexpected error: %v", err)
			}

			if err := svc.Execute(t.Context()); err != nil {
				t.Errorf("Execute() unexpected error: %v", err)
			}

			if got := sc.totalCalls(); got != 0 {
				t.Errorf("scraper total calls = %d, want 0", got)
			}
		})
	}
}

func TestService_Execute_ConcurrentTerminals(t *testing.T) {
	t.Parallel()

	_, tracer := telemetrytest.SetupTracer(t)
	_, meter := telemetrytest.SetupMeter(t)

	const (
		terminalAURL = "https://amc.example.com/terminal-a"
		terminalBURL = "https://amc.example.com/terminal-b"
		terminalCURL = "https://amc.example.com/terminal-c"
		docAURL      = "https://amc.example.com/docs/a-72h.pdf"
		docBURL      = "https://amc.example.com/docs/b-72h.pdf"
		bucketName   = "spacea-docs"
	)

	pdfA := []byte("%PDF-1.7\n%terminal-a-schedule")
	pdfB := []byte("%PDF-1.7\n%terminal-b-duplicate")
	discoveredAt := time.Date(2026, 9, 16, 12, 30, 0, 500_000_000, time.UTC)

	digest := sha256.Sum256(pdfA)
	hashA := hex.EncodeToString(digest[:])

	synctest.Test(t, func(t *testing.T) {
		var seenDocA atomic.Bool

		st := &stubStore{
			getTerminalURLsFn: func(context.Context) ([]string, error) {
				return []string{terminalAURL, terminalBURL, terminalCURL}, nil
			},
			upsertTerminalFn: func(_ context.Context, name, pageURL string) (terminal.Terminal, bool, error) {
				if pageURL == terminalAURL {
					return terminal.Terminal{ID: 10, Name: name, PageURL: pageURL}, false, nil
				}
				return terminal.Terminal{ID: 20, Name: name, PageURL: pageURL}, false, nil
			},
			insertDocumentIfNewFn: func(_ context.Context, terminalID int32, _ terminal.DocumentType, _ terminal.DocumentFormat, docURL, _ string) (int32, time.Time, error) {
				if terminalID == 10 && docURL == docAURL {
					if seenDocA.CompareAndSwap(false, true) {
						return 101, discoveredAt, nil
					}
					return 0, time.Time{}, store.ErrDocumentExists
				}
				return 0, time.Time{}, store.ErrDocumentExists
			},
		}

		sc := &stubScraper{
			getFn: func(_ context.Context, targetURL string) ([]byte, error) {
				switch targetURL {
				case terminalAURL:
					return []byte("page-a"), nil
				case terminalBURL:
					return []byte("page-b"), nil
				case terminalCURL:
					return nil, errors.New("upstream 502")
				case docAURL:
					return pdfA, nil
				case docBURL:
					return pdfB, nil
				default:
					return nil, errors.New("unexpected URL")
				}
			},
		}

		s3Client := &stubS3Client{}

		svc, err := scraper.NewService(&scraper.ScraperSvcCfg{
			Store:      st,
			Scraper:    sc,
			S3Client:   s3Client,
			BucketName: bucketName,
			TimingCfg: scraper.ScraperTimingCfg{
				MaxStartJitter:     0,
				BaselineInterval:   15 * time.Minute,
				BurstInterval:      10 * time.Minute,
				BurstBackoffFactor: 1.5,
			},
			Tracer: tracer,
			Meter:  meter,
			Logger: slog.New(slog.DiscardHandler),
			Parsers: &scraper.Parsers{
				Name: &stubNameParser{
					executeFn: func(_ context.Context, data []byte) (string, error) {
						if string(data) == "page-a" {
							return "altus afb passenger terminal", nil
						}
						return "dover afb passenger terminal", nil
					},
				},
				Schedule72h: &stubDocumentParser{
					executeFn: func(_ context.Context, data []byte) ([]*url.URL, error) {
						if string(data) == "page-a" {
							return []*url.URL{{Path: "/docs/a-72h.pdf"}}, nil
						}
						return []*url.URL{{Path: "/docs/b-72h.pdf"}}, nil
					},
				},
			},
		})
		if err != nil {
			t.Fatalf("NewService() unexpected error: %v", err)
		}

		if err := svc.Execute(t.Context()); err != nil {
			t.Fatalf("Execute() unexpected error: %v", err)
		}

		// Terminal A: 1 baseline scrape (new doc) + 1 burst_1 scrape (duplicate -> next 15m >= 15m baseline -> stop).
		if got, want := sc.callsFor(terminalAURL), 2; got != want {
			t.Errorf("terminal A scrape count = %d, want %d", got, want)
		}

		// Terminal B: 1 baseline scrape (duplicate -> no burst).
		if got, want := sc.callsFor(terminalBURL), 1; got != want {
			t.Errorf("terminal B scrape count = %d, want %d", got, want)
		}

		// Terminal C: 1 failed baseline scrape (error isolated, does not fail Execute).
		if got, want := sc.callsFor(terminalCURL), 1; got != want {
			t.Errorf("terminal C scrape count = %d, want %d", got, want)
		}

		wantKey := scraper.NameDocument(
			terminal.DocumentTypeSchedule72h,
			"Altus AFB Passenger Terminal",
			hashA,
			discoveredAt,
			terminal.DocumentFormatPdf,
		)
		wantUploads := []uploadRecord{
			{Bucket: bucketName, Key: wantKey, Body: pdfA},
		}
		if diff := cmp.Diff(wantUploads, s3Client.uploads); diff != "" {
			t.Errorf("S3 uploads mismatch (-want +got):\n%s", diff)
		}

		wantReady := []setReadyRecord{
			{DocID: 101, ArchiveURL: "https://" + bucketName + ".s3.example.com/" + wantKey},
		}
		if diff := cmp.Diff(wantReady, st.setReadyCalls); diff != "" {
			t.Errorf("SetDocumentReady calls mismatch (-want +got):\n%s", diff)
		}
	})
}
