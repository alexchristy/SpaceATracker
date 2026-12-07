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
	"net/url"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alexchristy/SpaceATracker/internal/store"
	"github.com/alexchristy/SpaceATracker/internal/store/dbgen"
	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

var (
	validPDFBytes  = []byte("%PDF-1.7\n%test-schedule-document")
	validPPTXBytes = []byte{0x50, 0x4B, 0x03, 0x04, 0x14, 0x00, 0x06, 0x00, 0x08}
)

type upsertTerminalCall struct {
	Name    string
	PageURL string
}

type insertDocCall struct {
	TerminalID int32
	DocType    terminal.DocumentType
	DocFormat  terminal.DocumentFormat
	DocURL     string
	Hash       string
}

type setReadyCall struct {
	DocID      int32
	ArchiveURL string
}

type fakeStore struct {
	mu sync.Mutex

	getTerminalURLsFn      func(ctx context.Context) ([]string, error)
	upsertTerminalFn       func(ctx context.Context, name, pageURL string) (terminal.Terminal, bool, error)
	upsertTerminalReviewFn func(ctx context.Context, cfg terminal.ReviewCfg) error
	insertDocumentIfNewFn  func(ctx context.Context, terminalID int32, docType terminal.DocumentType, docFormat terminal.DocumentFormat, docURL, hash string) (int32, time.Time, error)
	setDocumentReadyFn     func(ctx context.Context, docID int32, archiveURL string) error

	upsertCalls   []upsertTerminalCall
	reviewCalls   []terminal.ReviewCfg
	insertCalls   []insertDocCall
	setReadyCalls []setReadyCall
}

var _ Store = (*fakeStore)(nil)

func (f *fakeStore) GetTerminalURLs(ctx context.Context) ([]string, error) {
	if f.getTerminalURLsFn != nil {
		return f.getTerminalURLsFn(ctx)
	}

	return nil, nil
}

func (f *fakeStore) UpsertTerminal(ctx context.Context, name, pageURL string) (terminal.Terminal, bool, error) {
	f.mu.Lock()
	f.upsertCalls = append(f.upsertCalls, upsertTerminalCall{Name: name, PageURL: pageURL})
	f.mu.Unlock()

	if f.upsertTerminalFn != nil {
		return f.upsertTerminalFn(ctx, name, pageURL)
	}

	return terminal.Terminal{ID: 42, Name: name, PageURL: pageURL}, false, nil
}

func (f *fakeStore) UpsertTerminalReview(ctx context.Context, cfg terminal.ReviewCfg) error {
	f.mu.Lock()
	f.reviewCalls = append(f.reviewCalls, cfg)
	f.mu.Unlock()

	if f.upsertTerminalReviewFn != nil {
		return f.upsertTerminalReviewFn(ctx, cfg)
	}

	return nil
}

func (f *fakeStore) InsertDocumentIfNew(
	ctx context.Context,
	terminalID int32,
	docType terminal.DocumentType,
	docFormat terminal.DocumentFormat,
	docURL, hash string,
) (int32, time.Time, error) {
	f.mu.Lock()
	f.insertCalls = append(f.insertCalls, insertDocCall{
		TerminalID: terminalID,
		DocType:    docType,
		DocFormat:  docFormat,
		DocURL:     docURL,
		Hash:       hash,
	})
	f.mu.Unlock()

	if f.insertDocumentIfNewFn != nil {
		return f.insertDocumentIfNewFn(ctx, terminalID, docType, docFormat, docURL, hash)
	}

	return 100, time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC), nil
}

func (f *fakeStore) SetDocumentReady(ctx context.Context, docID int32, archiveURL string) error {
	f.mu.Lock()
	f.setReadyCalls = append(f.setReadyCalls, setReadyCall{
		DocID:      docID,
		ArchiveURL: archiveURL,
	})
	f.mu.Unlock()

	if f.setDocumentReadyFn != nil {
		return f.setDocumentReadyFn(ctx, docID, archiveURL)
	}

	return nil
}

type fakeScraper struct {
	mu sync.Mutex

	getFn      func(ctx context.Context, targetURL string) ([]byte, error)
	calledURLs []string
}

var _ Scraper = (*fakeScraper)(nil)

func (f *fakeScraper) Get(ctx context.Context, targetURL string) ([]byte, error) {
	f.mu.Lock()
	f.calledURLs = append(f.calledURLs, targetURL)
	f.mu.Unlock()

	if f.getFn != nil {
		return f.getFn(ctx, targetURL)
	}

	return []byte("<html></html>"), nil
}

func (f *fakeScraper) calls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()

	out := make([]string, len(f.calledURLs))
	copy(out, f.calledURLs)
	return out
}

type s3UploadCall struct {
	Bucket string
	Key    string
	Body   []byte
}

type s3LocationCall struct {
	Bucket string
	Key    string
}

type fakeS3Client struct {
	mu sync.Mutex

	uploadFileFn           func(ctx context.Context, bucketName, key string, file io.Reader) error
	publicObjectLocationFn func(bucket, key string) (string, error)

	uploadCalls   []s3UploadCall
	locationCalls []s3LocationCall
}

var _ S3Client = (*fakeS3Client)(nil)

func (f *fakeS3Client) UploadFile(ctx context.Context, bucketName, key string, file io.Reader) error {
	body, err := io.ReadAll(file)
	if err != nil {
		return err
	}

	f.mu.Lock()
	f.uploadCalls = append(f.uploadCalls, s3UploadCall{
		Bucket: bucketName,
		Key:    key,
		Body:   body,
	})
	f.mu.Unlock()

	if f.uploadFileFn != nil {
		return f.uploadFileFn(ctx, bucketName, key, bytes.NewReader(body))
	}

	return nil
}

func (f *fakeS3Client) PublicObjectLocation(bucket, key string) (string, error) {
	f.mu.Lock()
	f.locationCalls = append(f.locationCalls, s3LocationCall{
		Bucket: bucket,
		Key:    key,
	})
	f.mu.Unlock()

	if f.publicObjectLocationFn != nil {
		return f.publicObjectLocationFn(bucket, key)
	}

	return "https://" + bucket + ".s3.example.com/" + key, nil
}

type fakeNameParser struct {
	executeFn func(ctx context.Context, data []byte) (string, error)
}

var _ NameParser = (*fakeNameParser)(nil)

func (f *fakeNameParser) Execute(ctx context.Context, data []byte) (string, error) {
	if f.executeFn != nil {
		return f.executeFn(ctx, data)
	}

	return "altus afb passenger terminal", nil
}

type fakeDocumentParser struct {
	executeFn func(ctx context.Context, data []byte) ([]*url.URL, error)
}

var _ DocumentParser = (*fakeDocumentParser)(nil)

func (f *fakeDocumentParser) Execute(ctx context.Context, data []byte) ([]*url.URL, error) {
	if f.executeFn != nil {
		return f.executeFn(ctx, data)
	}

	return nil, nil
}

type testDeps struct {
	store       *fakeStore
	scraper     *fakeScraper
	s3          *fakeS3Client
	nameParser  *fakeNameParser
	schedParser *fakeDocumentParser
	recorder    *tracetest.SpanRecorder
	logger      *slog.Logger
	service     *Service
}

func newTestDeps(t *testing.T, timing ScraperTimingCfg) *testDeps {
	t.Helper()

	recorder, tracer := telemetrytest.SetupTracer(t)
	_, meter := telemetrytest.SetupMeter(t)

	deps := &testDeps{
		store:       &fakeStore{},
		scraper:     &fakeScraper{},
		s3:          &fakeS3Client{},
		nameParser:  &fakeNameParser{},
		schedParser: &fakeDocumentParser{},
		recorder:    recorder,
		logger:      slog.New(slog.DiscardHandler),
	}

	svc, err := NewService(&ScraperSvcCfg{
		Store:      deps.store,
		Scraper:    deps.scraper,
		S3Client:   deps.s3,
		BucketName: "test-bucket",
		TimingCfg:  timing,
		Tracer:     tracer,
		Meter:      meter,
		Logger:     deps.logger,
		Parsers: &Parsers{
			Name:        deps.nameParser,
			Schedule72h: deps.schedParser,
		},
	})
	if err != nil {
		t.Fatalf("NewService() unexpected error: %v", err)
	}

	deps.service = svc
	return deps
}

func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func strPtr(s string) *string {
	return &s
}

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()

	parsed, err := url.Parse(raw)
	if err != nil {
		t.Fatalf("url.Parse(%q) unexpected error: %v", raw, err)
	}

	return parsed
}

func findSpansByName(recorder *tracetest.SpanRecorder, name string) []sdktrace.ReadOnlySpan {
	var matched []sdktrace.ReadOnlySpan
	for _, span := range recorder.Ended() {
		if span.Name() == name {
			matched = append(matched, span)
		}
	}

	return matched
}

func assertSpanAttr(t *testing.T, span sdktrace.ReadOnlySpan, want attribute.KeyValue) {
	t.Helper()

	for _, attr := range span.Attributes() {
		if attr.Key == want.Key {
			if attr.Value != want.Value {
				t.Errorf("span %q attribute %q = %v, want %v", span.Name(), want.Key, attr.Value.AsInterface(), want.Value.AsInterface())
			}
			return
		}
	}

	t.Errorf("span %q missing attribute %q (want %v)", span.Name(), want.Key, want.Value.AsInterface())
}

func TestScraperTimingCfg_nextBurstInterval(t *testing.T) {
	t.Parallel()

	cfg := ScraperTimingCfg{
		BaselineInterval:   30 * time.Minute,
		BurstInterval:      10 * time.Minute,
		BurstBackoffFactor: 1.5,
	}

	tests := []struct {
		name     string
		current  time.Duration
		foundNew bool
		want     time.Duration
	}{
		{
			name:     "new document resets backed-off interval to burst interval",
			current:  22*time.Minute + 30*time.Second,
			foundNew: true,
			want:     10 * time.Minute,
		},
		{
			name:     "new document at base burst interval stays at burst interval",
			current:  10 * time.Minute,
			foundNew: true,
			want:     10 * time.Minute,
		},
		{
			name:     "no new document applies backoff factor once",
			current:  10 * time.Minute,
			foundNew: false,
			want:     15 * time.Minute,
		},
		{
			name:     "no new document applies backoff factor repeatedly",
			current:  15 * time.Minute,
			foundNew: false,
			want:     22*time.Minute + 30*time.Second,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := cfg.nextBurstInterval(tt.current, tt.foundNew); got != tt.want {
				t.Errorf("nextBurstInterval(%v, %t) = %v, want %v", tt.current, tt.foundNew, got, tt.want)
			}
		})
	}
}

func TestWaitJitter(t *testing.T) {
	t.Parallel()

	t.Run("zero max jitter returns immediately", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			if err := waitJitter(t.Context(), 0, slog.New(slog.DiscardHandler)); err != nil {
				t.Fatalf("waitJitter(0) unexpected error: %v", err)
			}
			if elapsed := time.Since(start); elapsed != 0 {
				t.Errorf("waitJitter(0) elapsed = %v, want 0", elapsed)
			}
		})
	})

	t.Run("negative max jitter returns immediately", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			if err := waitJitter(t.Context(), -5*time.Second, slog.New(slog.DiscardHandler)); err != nil {
				t.Fatalf("waitJitter(-5s) unexpected error: %v", err)
			}
			if elapsed := time.Since(start); elapsed != 0 {
				t.Errorf("waitJitter(-5s) elapsed = %v, want 0", elapsed)
			}
		})
	})

	t.Run("positive max jitter waits within bounds", func(t *testing.T) {
		t.Parallel()

		const maxJitter = 10 * time.Second
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			if err := waitJitter(t.Context(), maxJitter, slog.New(slog.DiscardHandler)); err != nil {
				t.Fatalf("waitJitter(%v) unexpected error: %v", maxJitter, err)
			}
			if elapsed := time.Since(start); elapsed < 0 || elapsed >= maxJitter {
				t.Errorf("waitJitter(%v) elapsed = %v, want in [0, %v)", maxJitter, elapsed, maxJitter)
			}
		})
	})

	t.Run("pre-canceled context returns context.Canceled", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			err := waitJitter(ctx, 24*time.Hour, slog.New(slog.DiscardHandler))
			if !errors.Is(err, context.Canceled) {
				t.Errorf("waitJitter() error = %v, want %v", err, context.Canceled)
			}
		})
	})

	t.Run("canceled mid-wait returns context.Canceled", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			errCh := make(chan error, 1)
			go func() {
				errCh <- waitJitter(ctx, 24*time.Hour, slog.New(slog.DiscardHandler))
			}()

			synctest.Wait()
			cancel()

			err := <-errCh
			if !errors.Is(err, context.Canceled) {
				t.Errorf("waitJitter() error = %v, want %v", err, context.Canceled)
			}
		})
	})
}

func TestEvalTerminalReview(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		curr        terminal.Terminal
		isNew       bool
		scrapedName string
		wantReview  terminal.ReviewCfg
		wantSubmit  bool
	}{
		{
			name: "new terminal submits NEWTERMINAL review",
			curr: terminal.Terminal{
				ID:      7,
				Name:    "Altus AFB Passenger Terminal",
				PageURL: "https://amc.example.com/altus",
			},
			isNew:       true,
			scrapedName: "Altus AFB Passenger Terminal",
			wantReview: terminal.ReviewCfg{
				TerminalID: 7,
				Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
				Payload: terminal.ReviewPayload{
					ProposedName: strPtr("Altus AFB Passenger Terminal"),
				},
			},
			wantSubmit: true,
		},
		{
			name: "new terminal takes precedence over name difference",
			curr: terminal.Terminal{
				ID:      8,
				Name:    "Stored Name",
				PageURL: "https://amc.example.com/new",
			},
			isNew:       true,
			scrapedName: "Scraped Name",
			wantReview: terminal.ReviewCfg{
				TerminalID: 8,
				Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
				Payload: terminal.ReviewPayload{
					ProposedName: strPtr("Scraped Name"),
				},
			},
			wantSubmit: true,
		},
		{
			name: "existing terminal with changed name submits NAMECHANGE review",
			curr: terminal.Terminal{
				ID:      9,
				Name:    "Old Terminal Name",
				PageURL: "https://amc.example.com/renamed",
			},
			isNew:       false,
			scrapedName: "New Terminal Name",
			wantReview: terminal.ReviewCfg{
				TerminalID: 9,
				Reason:     dbgen.TerminalReviewReasonNAMECHANGE,
				Payload: terminal.ReviewPayload{
					ProposedName: strPtr("New Terminal Name"),
					CurrentName:  strPtr("Old Terminal Name"),
				},
			},
			wantSubmit: true,
		},
		{
			name: "existing terminal with unchanged name skips review",
			curr: terminal.Terminal{
				ID:      10,
				Name:    "Altus AFB Passenger Terminal",
				PageURL: "https://amc.example.com/altus",
			},
			isNew:       false,
			scrapedName: "Altus AFB Passenger Terminal",
			wantReview:  terminal.ReviewCfg{},
			wantSubmit:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			gotReview, gotSubmit := evalTerminalReview(tt.curr, tt.isNew, tt.scrapedName)
			if gotSubmit != tt.wantSubmit {
				t.Errorf("evalTerminalReview() submit = %t, want %t", gotSubmit, tt.wantSubmit)
			}

			if diff := cmp.Diff(tt.wantReview, gotReview); diff != "" {
				t.Errorf("evalTerminalReview() review mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestResolveDocumentTasks(t *testing.T) {
	t.Parallel()

	baseURL := mustParseURL(t, "https://www.amc.af.mil/Space-A/Terminals/Altus/")

	tests := []struct {
		name    string
		rawURLs []string
		docType terminal.DocumentType
		want    []ProcessDocumentCfg
	}{
		{
			name:    "empty URL list returns empty slice",
			rawURLs: nil,
			docType: terminal.DocumentTypeSchedule72h,
			want:    []ProcessDocumentCfg{},
		},
		{
			name: "resolves relative and absolute URLs",
			rawURLs: []string{
				"/Portals/12/72h.pdf",
				"docs/schedule.pptx",
				"../Shared/latest.pdf?ver=2",
				"https://cdn.example.com/schedules/altus%2072h.pdf",
			},
			docType: terminal.DocumentTypeSchedule72h,
			want: []ProcessDocumentCfg{
				{
					SourceURL: "https://www.amc.af.mil/Portals/12/72h.pdf",
					DocType:   terminal.DocumentTypeSchedule72h,
				},
				{
					SourceURL: "https://www.amc.af.mil/Space-A/Terminals/Altus/docs/schedule.pptx",
					DocType:   terminal.DocumentTypeSchedule72h,
				},
				{
					SourceURL: "https://www.amc.af.mil/Space-A/Terminals/Shared/latest.pdf?ver=2",
					DocType:   terminal.DocumentTypeSchedule72h,
				},
				{
					SourceURL: "https://cdn.example.com/schedules/altus%2072h.pdf",
					DocType:   terminal.DocumentTypeSchedule72h,
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			parsed := make([]*url.URL, 0, len(tt.rawURLs))
			for _, raw := range tt.rawURLs {
				parsed = append(parsed, mustParseURL(t, raw))
			}

			got := resolveDocumentTasks(baseURL, tt.docType, parsed)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("resolveDocumentTasks() mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestService_syncTerminalMetadata_Success(t *testing.T) {
	t.Parallel()

	const targetURL = "https://amc.example.com/altus"

	tests := []struct {
		name            string
		rawName         string
		upsertTerminal  terminal.Terminal
		upsertIsNew     bool
		reviewErr       error
		wantUpsertName  string
		wantReviewCalls []terminal.ReviewCfg
	}{
		{
			name:    "existing unchanged terminal skips review",
			rawName: "altus afb passenger terminal",
			upsertTerminal: terminal.Terminal{
				ID:      1,
				Name:    "Altus AFB Passenger Terminal",
				PageURL: targetURL,
			},
			upsertIsNew:     false,
			wantUpsertName:  "Altus AFB Passenger Terminal",
			wantReviewCalls: nil,
		},
		{
			name:    "new terminal submits NEWTERMINAL review",
			rawName: "jb lewis-mcchord",
			upsertTerminal: terminal.Terminal{
				ID:      2,
				Name:    "JB Lewis-McChord",
				PageURL: targetURL,
			},
			upsertIsNew:    true,
			wantUpsertName: "JB Lewis-McChord",
			wantReviewCalls: []terminal.ReviewCfg{
				{
					TerminalID: 2,
					Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
					Payload: terminal.ReviewPayload{
						ProposedName: strPtr("JB Lewis-McChord"),
					},
				},
			},
		},
		{
			name:    "renamed terminal submits NAMECHANGE review",
			rawName: "dover afb passenger terminal",
			upsertTerminal: terminal.Terminal{
				ID:      3,
				Name:    "Dover Air Terminal",
				PageURL: targetURL,
			},
			upsertIsNew:    false,
			wantUpsertName: "Dover AFB Passenger Terminal",
			wantReviewCalls: []terminal.ReviewCfg{
				{
					TerminalID: 3,
					Reason:     dbgen.TerminalReviewReasonNAMECHANGE,
					Payload: terminal.ReviewPayload{
						ProposedName: strPtr("Dover AFB Passenger Terminal"),
						CurrentName:  strPtr("Dover Air Terminal"),
					},
				},
			},
		},
		{
			name:    "review submission failure is logged and not propagated",
			rawName: "altus afb passenger terminal",
			upsertTerminal: terminal.Terminal{
				ID:      4,
				Name:    "Altus AFB Passenger Terminal",
				PageURL: targetURL,
			},
			upsertIsNew:    true,
			reviewErr:      errors.New("review table locked"),
			wantUpsertName: "Altus AFB Passenger Terminal",
			wantReviewCalls: []terminal.ReviewCfg{
				{
					TerminalID: 4,
					Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
					Payload: terminal.ReviewPayload{
						ProposedName: strPtr("Altus AFB Passenger Terminal"),
					},
				},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			deps.nameParser.executeFn = func(context.Context, []byte) (string, error) {
				return tt.rawName, nil
			}
			deps.store.upsertTerminalFn = func(context.Context, string, string) (terminal.Terminal, bool, error) {
				return tt.upsertTerminal, tt.upsertIsNew, nil
			}
			deps.store.upsertTerminalReviewFn = func(context.Context, terminal.ReviewCfg) error {
				return tt.reviewErr
			}

			got, err := deps.service.syncTerminalMetadata(t.Context(), targetURL, []byte("<html/>"), deps.logger)
			if err != nil {
				t.Fatalf("syncTerminalMetadata() unexpected error: %v", err)
			}

			if diff := cmp.Diff(tt.upsertTerminal, got); diff != "" {
				t.Errorf("syncTerminalMetadata() terminal mismatch (-want +got):\n%s", diff)
			}

			wantUpserts := []upsertTerminalCall{{Name: tt.wantUpsertName, PageURL: targetURL}}
			if diff := cmp.Diff(wantUpserts, deps.store.upsertCalls); diff != "" {
				t.Errorf("UpsertTerminal calls mismatch (-want +got):\n%s", diff)
			}

			if diff := cmp.Diff(tt.wantReviewCalls, deps.store.reviewCalls); diff != "" {
				t.Errorf("UpsertTerminalReview calls mismatch (-want +got):\n%s", diff)
			}
		})
	}
}

func TestService_syncTerminalMetadata_Error(t *testing.T) {
	t.Parallel()

	errParse := errors.New("name parse failed")
	errUpsert := errors.New("upsert failed")

	tests := []struct {
		name            string
		setup           func(d *testDeps)
		wantErr         error
		wantUpsertCalls int
	}{
		{
			name: "name parser error",
			setup: func(d *testDeps) {
				d.nameParser.executeFn = func(context.Context, []byte) (string, error) {
					return "", errParse
				}
			},
			wantErr:         errParse,
			wantUpsertCalls: 0,
		},
		{
			name: "normalize name error on whitespace input",
			setup: func(d *testDeps) {
				d.nameParser.executeFn = func(context.Context, []byte) (string, error) {
					return "   \t\n  ", nil
				}
			},
			wantErr:         nil,
			wantUpsertCalls: 0,
		},
		{
			name: "store upsert error",
			setup: func(d *testDeps) {
				d.store.upsertTerminalFn = func(context.Context, string, string) (terminal.Terminal, bool, error) {
					return terminal.Terminal{}, false, errUpsert
				}
			},
			wantErr:         errUpsert,
			wantUpsertCalls: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			tt.setup(deps)

			got, err := deps.service.syncTerminalMetadata(t.Context(), "https://amc.example.com/t", []byte("<html/>"), deps.logger)
			if err == nil {
				t.Fatal("syncTerminalMetadata() expected error, got nil")
			}

			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("syncTerminalMetadata() error = %v, want %v", err, tt.wantErr)
			}

			if diff := cmp.Diff(terminal.Terminal{}, got); diff != "" {
				t.Errorf("syncTerminalMetadata() returned non-zero terminal on error (-want +got):\n%s", diff)
			}

			if gotCalls := len(deps.store.upsertCalls); gotCalls != tt.wantUpsertCalls {
				t.Errorf("UpsertTerminal call count = %d, want %d", gotCalls, tt.wantUpsertCalls)
			}
		})
	}
}

func TestService_processDocument_Success(t *testing.T) {
	t.Parallel()

	sourceTerm := terminal.Terminal{
		ID:      12,
		Name:    "Altus AFB Passenger Terminal",
		PageURL: "https://amc.example.com/altus",
	}
	discoveredAt := time.Date(2026, 9, 16, 15, 4, 5, 250_000_000, time.UTC)

	tests := []struct {
		name       string
		docURL     string
		payload    []byte
		wantFormat terminal.DocumentFormat
	}{
		{
			name:       "new pdf document",
			docURL:     "https://amc.example.com/docs/72h.pdf",
			payload:    validPDFBytes,
			wantFormat: terminal.DocumentFormatPdf,
		},
		{
			name:       "new pptx document",
			docURL:     "https://amc.example.com/docs/72h.pptx",
			payload:    validPPTXBytes,
			wantFormat: terminal.DocumentFormatPptx,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			deps.scraper.getFn = func(context.Context, string) ([]byte, error) {
				return tt.payload, nil
			}
			deps.store.insertDocumentIfNewFn = func(context.Context, int32, terminal.DocumentType, terminal.DocumentFormat, string, string) (int32, time.Time, error) {
				return 55, discoveredAt, nil
			}

			docCfg := ProcessDocumentCfg{
				SourceURL: tt.docURL,
				DocType:   terminal.DocumentTypeSchedule72h,
			}

			isNew, err := deps.service.processDocument(t.Context(), sourceTerm, docCfg, deps.logger)
			if err != nil {
				t.Fatalf("processDocument() unexpected error: %v", err)
			}
			if !isNew {
				t.Error("processDocument() isNew = false, want true")
			}

			wantHash := sha256Hex(tt.payload)
			wantInsert := []insertDocCall{{
				TerminalID: sourceTerm.ID,
				DocType:    docCfg.DocType,
				DocFormat:  tt.wantFormat,
				DocURL:     tt.docURL,
				Hash:       wantHash,
			}}
			if diff := cmp.Diff(wantInsert, deps.store.insertCalls); diff != "" {
				t.Errorf("InsertDocumentIfNew calls mismatch (-want +got):\n%s", diff)
			}

			wantKey := NameDocument(docCfg.DocType, sourceTerm.Name, wantHash, discoveredAt, tt.wantFormat)
			wantUpload := []s3UploadCall{{
				Bucket: "test-bucket",
				Key:    wantKey,
				Body:   tt.payload,
			}}
			if diff := cmp.Diff(wantUpload, deps.s3.uploadCalls); diff != "" {
				t.Errorf("UploadFile calls mismatch (-want +got):\n%s", diff)
			}

			wantLocations := []s3LocationCall{{Bucket: "test-bucket", Key: wantKey}}
			if diff := cmp.Diff(wantLocations, deps.s3.locationCalls); diff != "" {
				t.Errorf("PublicObjectLocation calls mismatch (-want +got):\n%s", diff)
			}

			wantReady := []setReadyCall{{
				DocID:      55,
				ArchiveURL: "https://test-bucket.s3.example.com/" + wantKey,
			}}
			if diff := cmp.Diff(wantReady, deps.store.setReadyCalls); diff != "" {
				t.Errorf("SetDocumentReady calls mismatch (-want +got):\n%s", diff)
			}

			spans := findSpansByName(deps.recorder, ServiceName+".processDocument")
			if got, want := len(spans), 1; got != want {
				t.Fatalf("recorded %d processDocument spans, want %d", got, want)
			}
			if got, want := spans[0].Status().Code, codes.Unset; got != want {
				t.Errorf("processDocument span status = %v, want %v", got, want)
			}
		})
	}
}

func TestService_processDocument_Duplicate(t *testing.T) {
	t.Parallel()

	sourceTerm := terminal.Terminal{ID: 12, Name: "Altus AFB Passenger Terminal"}

	tests := []struct {
		name      string
		insertErr error
	}{
		{
			name:      "direct ErrDocumentExists",
			insertErr: store.ErrDocumentExists,
		},
		{
			name:      "wrapped ErrDocumentExists",
			insertErr: fmt.Errorf("hash conflict: %w", store.ErrDocumentExists),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			deps.scraper.getFn = func(context.Context, string) ([]byte, error) {
				return validPDFBytes, nil
			}
			deps.store.insertDocumentIfNewFn = func(context.Context, int32, terminal.DocumentType, terminal.DocumentFormat, string, string) (int32, time.Time, error) {
				return 0, time.Time{}, tt.insertErr
			}

			isNew, err := deps.service.processDocument(t.Context(), sourceTerm, ProcessDocumentCfg{
				SourceURL: "https://amc.example.com/docs/72h.pdf",
				DocType:   terminal.DocumentTypeSchedule72h,
			}, deps.logger)
			if err != nil {
				t.Fatalf("processDocument() unexpected error: %v", err)
			}
			if isNew {
				t.Error("processDocument() isNew = true, want false")
			}

			if got := len(deps.s3.uploadCalls); got != 0 {
				t.Errorf("UploadFile called %d times on duplicate, want 0", got)
			}
			if got := len(deps.s3.locationCalls); got != 0 {
				t.Errorf("PublicObjectLocation called %d times on duplicate, want 0", got)
			}
			if got := len(deps.store.setReadyCalls); got != 0 {
				t.Errorf("SetDocumentReady called %d times on duplicate, want 0", got)
			}

			spans := findSpansByName(deps.recorder, ServiceName+".processDocument")
			if got, want := len(spans), 1; got != want {
				t.Fatalf("recorded %d processDocument spans, want %d", got, want)
			}
			if got, want := spans[0].Status().Code, codes.Unset; got != want {
				t.Errorf("duplicate processDocument span status = %v, want %v", got, want)
			}
		})
	}
}

func TestService_processDocument_Error(t *testing.T) {
	t.Parallel()

	errFetch := errors.New("fetch failed")
	errDB := errors.New("db insert failed")
	errUpload := errors.New("s3 upload failed")
	errLocation := errors.New("invalid s3 url")
	errSetReady := errors.New("set ready failed")

	sourceTerm := terminal.Terminal{ID: 12, Name: "Altus AFB Passenger Terminal"}

	tests := []struct {
		name      string
		setup     func(d *testDeps)
		wantIsNew bool
		wantErr   error
	}{
		{
			name: "scraper fetch error",
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return nil, errFetch
				}
			},
			wantIsNew: false,
			wantErr:   errFetch,
		},
		{
			name: "unknown document format",
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return []byte("<html>not a pdf</html>"), nil
				}
			},
			wantIsNew: false,
			wantErr:   terminal.ErrUnknownFormat,
		},
		{
			name: "empty document payload",
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return nil, nil
				}
			},
			wantIsNew: false,
			wantErr:   terminal.ErrUnknownFormat,
		},
		{
			name: "database insert error",
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return validPDFBytes, nil
				}
				d.store.insertDocumentIfNewFn = func(context.Context, int32, terminal.DocumentType, terminal.DocumentFormat, string, string) (int32, time.Time, error) {
					return 0, time.Time{}, errDB
				}
			},
			wantIsNew: false,
			wantErr:   errDB,
		},
		{
			name: "s3 upload error returns isNew true",
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return validPDFBytes, nil
				}
				d.s3.uploadFileFn = func(context.Context, string, string, io.Reader) error {
					return errUpload
				}
			},
			wantIsNew: true,
			wantErr:   errUpload,
		},
		{
			name: "s3 public location error returns isNew true",
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return validPDFBytes, nil
				}
				d.s3.publicObjectLocationFn = func(string, string) (string, error) {
					return "", errLocation
				}
			},
			wantIsNew: true,
			wantErr:   errLocation,
		},
		{
			name: "set document ready error returns isNew true",
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return validPDFBytes, nil
				}
				d.store.setDocumentReadyFn = func(context.Context, int32, string) error {
					return errSetReady
				}
			},
			wantIsNew: true,
			wantErr:   errSetReady,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			tt.setup(deps)

			isNew, err := deps.service.processDocument(t.Context(), sourceTerm, ProcessDocumentCfg{
				SourceURL: "https://amc.example.com/docs/72h.pdf",
				DocType:   terminal.DocumentTypeSchedule72h,
			}, deps.logger)

			if !errors.Is(err, tt.wantErr) {
				t.Errorf("processDocument() error = %v, want %v", err, tt.wantErr)
			}
			if isNew != tt.wantIsNew {
				t.Errorf("processDocument() isNew = %t, want %t", isNew, tt.wantIsNew)
			}

			spans := findSpansByName(deps.recorder, ServiceName+".processDocument")
			if got, want := len(spans), 1; got != want {
				t.Fatalf("recorded %d processDocument spans, want %d", got, want)
			}
			if got, want := spans[0].Status().Code, codes.Error; got != want {
				t.Errorf("processDocument span status = %v, want %v", got, want)
			}
			if got := len(spans[0].Events()); got < 1 {
				t.Errorf("processDocument span recorded %d events, want >= 1 error event", got)
			}
		})
	}
}

func TestService_processDocuments(t *testing.T) {
	t.Parallel()

	sourceTerm := terminal.Terminal{ID: 15, Name: "Altus AFB Passenger Terminal"}

	tests := []struct {
		name    string
		tasks   []ProcessDocumentCfg
		setup   func(d *testDeps)
		wantNew bool
	}{
		{
			name:    "empty task list returns false",
			tasks:   nil,
			setup:   func(*testDeps) {},
			wantNew: false,
		},
		{
			name: "all duplicate documents returns false",
			tasks: []ProcessDocumentCfg{
				{SourceURL: "https://amc.example.com/1.pdf", DocType: terminal.DocumentTypeSchedule72h},
				{SourceURL: "https://amc.example.com/2.pdf", DocType: terminal.DocumentTypeSchedule72h},
			},
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return validPDFBytes, nil
				}
				d.store.insertDocumentIfNewFn = func(context.Context, int32, terminal.DocumentType, terminal.DocumentFormat, string, string) (int32, time.Time, error) {
					return 0, time.Time{}, store.ErrDocumentExists
				}
			},
			wantNew: false,
		},
		{
			name: "post-insert s3 error does not mark batch as having new documents",
			tasks: []ProcessDocumentCfg{
				{SourceURL: "https://amc.example.com/1.pdf", DocType: terminal.DocumentTypeSchedule72h},
			},
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return validPDFBytes, nil
				}
				d.s3.uploadFileFn = func(context.Context, string, string, io.Reader) error {
					return errors.New("s3 unavailable")
				}
			},
			wantNew: false,
		},
		{
			name: "mixed error duplicate and new returns true",
			tasks: []ProcessDocumentCfg{
				{SourceURL: "https://amc.example.com/err.pdf", DocType: terminal.DocumentTypeSchedule72h},
				{SourceURL: "https://amc.example.com/dup.pdf", DocType: terminal.DocumentTypeSchedule72h},
				{SourceURL: "https://amc.example.com/new.pdf", DocType: terminal.DocumentTypeSchedule72h},
			},
			setup: func(d *testDeps) {
				d.scraper.getFn = func(_ context.Context, targetURL string) ([]byte, error) {
					if targetURL == "https://amc.example.com/err.pdf" {
						return nil, errors.New("fetch error")
					}
					return validPDFBytes, nil
				}
				d.store.insertDocumentIfNewFn = func(_ context.Context, _ int32, _ terminal.DocumentType, _ terminal.DocumentFormat, docURL, _ string) (int32, time.Time, error) {
					if docURL == "https://amc.example.com/dup.pdf" {
						return 0, time.Time{}, store.ErrDocumentExists
					}
					return 99, time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC), nil
				}
			},
			wantNew: true,
		},
		{
			name: "multiple concurrent new documents returns true",
			tasks: []ProcessDocumentCfg{
				{SourceURL: "https://amc.example.com/a.pdf", DocType: terminal.DocumentTypeSchedule72h},
				{SourceURL: "https://amc.example.com/b.pptx", DocType: terminal.DocumentTypeSchedule72h},
				{SourceURL: "https://amc.example.com/c.pdf", DocType: terminal.DocumentTypeSchedule72h},
			},
			setup: func(d *testDeps) {
				d.scraper.getFn = func(_ context.Context, targetURL string) ([]byte, error) {
					if targetURL == "https://amc.example.com/b.pptx" {
						return validPPTXBytes, nil
					}
					return validPDFBytes, nil
				}
			},
			wantNew: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			tt.setup(deps)

			if got := deps.service.processDocuments(t.Context(), sourceTerm, tt.tasks, deps.logger); got != tt.wantNew {
				t.Errorf("processDocuments() = %t, want %t", got, tt.wantNew)
			}

			if got, want := len(deps.scraper.calls()), len(tt.tasks); got != want {
				t.Errorf("scraper call count = %d, want %d", got, want)
			}
		})
	}
}

func TestService_scrapeTerminal_Success(t *testing.T) {
	t.Parallel()

	const (
		terminalURL = "https://amc.example.com/Space-A/Altus/"
		resolvedDoc = "https://amc.example.com/Portals/12/72h.pdf"
	)

	tests := []struct {
		name          string
		phase         string
		insertErr     error
		wantFoundNew  bool
		wantS3Uploads int
	}{
		{
			name:          "finds new document",
			phase:         "baseline",
			insertErr:     nil,
			wantFoundNew:  true,
			wantS3Uploads: 1,
		},
		{
			name:          "no new documents found",
			phase:         "burst_1",
			insertErr:     store.ErrDocumentExists,
			wantFoundNew:  false,
			wantS3Uploads: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			deps.scraper.getFn = func(_ context.Context, targetURL string) ([]byte, error) {
				if targetURL == terminalURL {
					return []byte("<html>terminal page</html>"), nil
				}
				return validPDFBytes, nil
			}
			deps.schedParser.executeFn = func(context.Context, []byte) ([]*url.URL, error) {
				return []*url.URL{mustParseURL(t, "/Portals/12/72h.pdf")}, nil
			}
			deps.store.insertDocumentIfNewFn = func(context.Context, int32, terminal.DocumentType, terminal.DocumentFormat, string, string) (int32, time.Time, error) {
				if tt.insertErr != nil {
					return 0, time.Time{}, tt.insertErr
				}
				return 77, time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC), nil
			}

			foundNew, err := deps.service.scrapeTerminal(t.Context(), terminalURL, deps.logger, tt.phase)
			if err != nil {
				t.Fatalf("scrapeTerminal() unexpected error: %v", err)
			}
			if foundNew != tt.wantFoundNew {
				t.Errorf("scrapeTerminal() foundNew = %t, want %t", foundNew, tt.wantFoundNew)
			}

			wantScraperCalls := []string{terminalURL, resolvedDoc}
			if diff := cmp.Diff(wantScraperCalls, deps.scraper.calls()); diff != "" {
				t.Errorf("scraper calls mismatch (-want +got):\n%s", diff)
			}

			if got := len(deps.s3.uploadCalls); got != tt.wantS3Uploads {
				t.Errorf("S3 upload count = %d, want %d", got, tt.wantS3Uploads)
			}

			spans := findSpansByName(deps.recorder, ServiceName+".scrapeTerminal")
			if got, want := len(spans), 1; got != want {
				t.Fatalf("recorded %d scrapeTerminal spans, want %d", got, want)
			}
			span := spans[0]
			if got, want := span.Status().Code, codes.Unset; got != want {
				t.Errorf("scrapeTerminal span status = %v, want %v", got, want)
			}
			assertSpanAttr(t, span, attribute.String("terminal_url", terminalURL))
			assertSpanAttr(t, span, attribute.String("scraper_phase", tt.phase))
			assertSpanAttr(t, span, attribute.Int64("terminal_id", 42))
			assertSpanAttr(t, span, attribute.String("terminal_name", "Altus AFB Passenger Terminal"))
		})
	}
}

func TestService_scrapeTerminal_Error(t *testing.T) {
	t.Parallel()

	errFetch := errors.New("network timeout")
	errName := errors.New("name missing")
	errDocParse := errors.New("schedule link missing")

	tests := []struct {
		name               string
		terminalURL        string
		setup              func(d *testDeps)
		wantErr            error
		wantScraperCalls   int
		wantPostSyncFields bool
	}{
		{
			name:               "invalid terminal URL fails before fetching",
			terminalURL:        "://bad-url",
			setup:              func(*testDeps) {},
			wantErr:            nil,
			wantScraperCalls:   0,
			wantPostSyncFields: false,
		},
		{
			name:        "scraper fetch error",
			terminalURL: "https://amc.example.com/altus",
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return nil, errFetch
				}
			},
			wantErr:            errFetch,
			wantScraperCalls:   1,
			wantPostSyncFields: false,
		},
		{
			name:        "sync metadata error",
			terminalURL: "https://amc.example.com/altus",
			setup: func(d *testDeps) {
				d.nameParser.executeFn = func(context.Context, []byte) (string, error) {
					return "", errName
				}
			},
			wantErr:            errName,
			wantScraperCalls:   1,
			wantPostSyncFields: false,
		},
		{
			name:        "schedule 72h parser error",
			terminalURL: "https://amc.example.com/altus",
			setup: func(d *testDeps) {
				d.schedParser.executeFn = func(context.Context, []byte) ([]*url.URL, error) {
					return nil, errDocParse
				}
			},
			wantErr:            errDocParse,
			wantScraperCalls:   1,
			wantPostSyncFields: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			tt.setup(deps)

			foundNew, err := deps.service.scrapeTerminal(t.Context(), tt.terminalURL, deps.logger, "baseline")
			if err == nil {
				t.Fatal("scrapeTerminal() expected error, got nil")
			}
			if foundNew {
				t.Error("scrapeTerminal() foundNew = true on error, want false")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("scrapeTerminal() error = %v, want %v", err, tt.wantErr)
			}
			if got := len(deps.scraper.calls()); got != tt.wantScraperCalls {
				t.Errorf("scraper call count = %d, want %d", got, tt.wantScraperCalls)
			}

			spans := findSpansByName(deps.recorder, ServiceName+".scrapeTerminal")
			if got, want := len(spans), 1; got != want {
				t.Fatalf("recorded %d scrapeTerminal spans, want %d", got, want)
			}
			span := spans[0]
			if got, want := span.Status().Code, codes.Error; got != want {
				t.Errorf("scrapeTerminal span status = %v, want %v", got, want)
			}
			assertSpanAttr(t, span, attribute.String("terminal_url", tt.terminalURL))
			assertSpanAttr(t, span, attribute.String("scraper_phase", "baseline"))
			if tt.wantPostSyncFields {
				assertSpanAttr(t, span, attribute.Int64("terminal_id", 42))
				assertSpanAttr(t, span, attribute.String("terminal_name", "Altus AFB Passenger Terminal"))
			}
		})
	}
}

func TestService_runBurstableScraper(t *testing.T) {
	t.Parallel()

	const (
		terminalURL = "https://amc.example.com/altus"
		docURL      = "https://amc.example.com/72h.pdf"
	)

	// scrapeOutcome defines what a given scrape attempt (0-indexed) produces.
	type scrapeOutcome struct {
		foundNew bool
		err      error
	}

	// configureBurstDeps wires deps to follow a deterministic sequence of scrape outcomes
	// and records the virtual elapsed time of each terminal page scrape.
	configureBurstDeps := func(t *testing.T, deps *testDeps, outcomes []scrapeOutcome) (*sync.Mutex, *[]time.Duration) {
		t.Helper()

		var (
			mu         sync.Mutex
			attempt    int
			nextDocID  int32
			timestamps []time.Duration
			start      time.Time
		)

		deps.scraper.getFn = func(_ context.Context, targetURL string) ([]byte, error) {
			if targetURL == docURL {
				return validPDFBytes, nil
			}

			mu.Lock()
			if start.IsZero() {
				start = time.Now()
			}
			idx := attempt
			attempt++
			timestamps = append(timestamps, time.Since(start))
			mu.Unlock()

			if idx < len(outcomes) && outcomes[idx].err != nil {
				return nil, outcomes[idx].err
			}
			return []byte("<html>ok</html>"), nil
		}

		deps.schedParser.executeFn = func(context.Context, []byte) ([]*url.URL, error) {
			return []*url.URL{mustParseURL(t, "/72h.pdf")}, nil
		}

		deps.store.insertDocumentIfNewFn = func(context.Context, int32, terminal.DocumentType, terminal.DocumentFormat, string, string) (int32, time.Time, error) {
			mu.Lock()
			idx := attempt - 1
			nextDocID++
			docID := nextDocID
			mu.Unlock()

			if idx >= 0 && idx < len(outcomes) && outcomes[idx].foundNew {
				return docID, time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC), nil
			}
			return 0, time.Time{}, store.ErrDocumentExists
		}

		return &mu, &timestamps
	}

	recordedPhases := func(recorder *tracetest.SpanRecorder) []string {
		spans := findSpansByName(recorder, ServiceName+".scrapeTerminal")
		phases := make([]string, 0, len(spans))
		for _, span := range spans {
			for _, attr := range span.Attributes() {
				if attr.Key == "scraper_phase" {
					phases = append(phases, attr.Value.AsString())
				}
			}
		}
		return phases
	}

	t.Run("canceled during jitter", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			MaxStartJitter:     24 * time.Hour,
			BaselineInterval:   30 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()

			err := deps.service.runBurstableScraper(ctx, terminalURL, deps.logger)
			if !errors.Is(err, context.Canceled) {
				t.Errorf("runBurstableScraper() error = %v, want %v", err, context.Canceled)
			}
			if got := len(deps.scraper.calls()); got != 0 {
				t.Errorf("scraper call count = %d, want 0", got)
			}
		})
	})

	t.Run("baseline scrape error", func(t *testing.T) {
		t.Parallel()

		errBoom := errors.New("baseline fetch failed")
		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   30 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		configureBurstDeps(t, deps, []scrapeOutcome{{err: errBoom}})

		synctest.Test(t, func(t *testing.T) {
			err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger)
			if !errors.Is(err, errBoom) {
				t.Errorf("runBurstableScraper() error = %v, want %v", err, errBoom)
			}
		})

		if diff := cmp.Diff([]string{"baseline"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("baseline finds no new documents", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   30 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		configureBurstDeps(t, deps, []scrapeOutcome{{foundNew: false}})

		synctest.Test(t, func(t *testing.T) {
			if err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		if diff := cmp.Diff([]string{"baseline"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("burst interval at or above baseline exits immediately", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   10 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		configureBurstDeps(t, deps, []scrapeOutcome{{foundNew: true}})

		synctest.Test(t, func(t *testing.T) {
			if err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		if diff := cmp.Diff([]string{"baseline"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("backoff decays to baseline ceiling", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   20 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		mu, timestamps := configureBurstDeps(t, deps, []scrapeOutcome{
			{foundNew: true},  // baseline at t=0 -> next 10m
			{foundNew: false}, // burst_1 at t=10m -> next 15m
			{foundNew: false}, // burst_2 at t=25m -> next 22.5m >= 20m -> stop
		})

		synctest.Test(t, func(t *testing.T) {
			if err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		if diff := cmp.Diff([]string{"baseline", "burst_1", "burst_2"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}

		mu.Lock()
		gotTimes := append([]time.Duration(nil), (*timestamps)...)
		mu.Unlock()

		wantTimes := []time.Duration{0, 10 * time.Minute, 25 * time.Minute}
		if diff := cmp.Diff(wantTimes, gotTimes); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("burst resets backoff interval when new document discovered", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   20 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		mu, timestamps := configureBurstDeps(t, deps, []scrapeOutcome{
			{foundNew: true},  // baseline at t=0 -> next 10m
			{foundNew: true},  // burst_1 at t=10m -> resets to 10m
			{foundNew: false}, // burst_2 at t=20m -> next 15m
			{foundNew: false}, // burst_3 at t=35m -> next 22.5m >= 20m -> stop
		})

		synctest.Test(t, func(t *testing.T) {
			if err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		if diff := cmp.Diff([]string{"baseline", "burst_1", "burst_2", "burst_3"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}

		mu.Lock()
		gotTimes := append([]time.Duration(nil), (*timestamps)...)
		mu.Unlock()

		wantTimes := []time.Duration{0, 10 * time.Minute, 20 * time.Minute, 35 * time.Minute}
		if diff := cmp.Diff(wantTimes, gotTimes); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("deadline budget exhausted before first burst", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   30 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		configureBurstDeps(t, deps, []scrapeOutcome{{foundNew: true}})

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute+scrapeMargin-time.Nanosecond)
			defer cancel()

			if err := deps.service.runBurstableScraper(ctx, terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		if diff := cmp.Diff([]string{"baseline"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("deadline budget exact boundary allows one burst then yields", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   30 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		mu, timestamps := configureBurstDeps(t, deps, []scrapeOutcome{
			{foundNew: true},  // baseline at t=0; remaining == 10m + scrapeMargin -> burst_1 allowed
			{foundNew: false}, // burst_1 at t=10m; remaining == scrapeMargin < 15m + scrapeMargin -> yields
		})

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute+scrapeMargin)
			defer cancel()

			if err := deps.service.runBurstableScraper(ctx, terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		if diff := cmp.Diff([]string{"baseline", "burst_1"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}

		mu.Lock()
		gotTimes := append([]time.Duration(nil), (*timestamps)...)
		mu.Unlock()

		wantTimes := []time.Duration{0, 10 * time.Minute}
		if diff := cmp.Diff(wantTimes, gotTimes); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("canceled while waiting for burst timer", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   30 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		configureBurstDeps(t, deps, []scrapeOutcome{{foundNew: true}})

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			errCh := make(chan error, 1)
			go func() {
				errCh <- deps.service.runBurstableScraper(ctx, terminalURL, deps.logger)
			}()

			// Wait until the worker completes baseline and blocks in the burst timer select.
			synctest.Wait()
			cancel()

			err := <-errCh
			if !errors.Is(err, context.Canceled) {
				t.Errorf("runBurstableScraper() error = %v, want %v", err, context.Canceled)
			}
		})

		if diff := cmp.Diff([]string{"baseline"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("burst scrape error stops burst and wraps error", func(t *testing.T) {
		t.Parallel()

		errBurst := errors.New("burst fetch failed")
		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   30 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		configureBurstDeps(t, deps, []scrapeOutcome{
			{foundNew: true},
			{err: errBurst},
		})

		synctest.Test(t, func(t *testing.T) {
			err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger)
			if !errors.Is(err, errBurst) {
				t.Errorf("runBurstableScraper() error = %v, want %v", err, errBurst)
			}
		})

		if diff := cmp.Diff([]string{"baseline", "burst_1"}, recordedPhases(deps.recorder)); diff != "" {
			t.Errorf("phases mismatch (-want +got):\n%s", diff)
		}
	})
}
