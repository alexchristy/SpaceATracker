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
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/go-cmp/cmp"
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

func (f *fakeScraper) callsFor(targetURL string) int {
	f.mu.Lock()
	defer f.mu.Unlock()

	count := 0
	for _, called := range f.calledURLs {
		if called == targetURL {
			count++
		}
	}

	return count
}

type s3UploadCall struct {
	Bucket string
	Key    string
	Body   []byte
}

type fakeS3Client struct {
	mu sync.Mutex

	uploadFileFn           func(ctx context.Context, bucketName, key string, file io.Reader) error
	publicObjectLocationFn func(bucket, key string) (string, error)

	uploadCalls []s3UploadCall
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

func TestNewService(t *testing.T) {
	t.Parallel()

	t.Run("nil parsers wires defaults", func(t *testing.T) {
		t.Parallel()

		_, tracer := telemetrytest.SetupTracer(t)
		_, meter := telemetrytest.SetupMeter(t)

		svc, err := NewService(&ScraperSvcCfg{
			Store:      &fakeStore{},
			Scraper:    &fakeScraper{},
			S3Client:   &fakeS3Client{},
			BucketName: "test-bucket",
			Tracer:     tracer,
			Meter:      meter,
			Logger:     slog.New(slog.DiscardHandler),
		})
		if err != nil {
			t.Fatalf("NewService() unexpected error: %v", err)
		}

		if svc.parsers.Name == nil {
			t.Error("NewService() left Name parser nil")
		}
		if svc.parsers.Schedule72h == nil {
			t.Error("NewService() left Schedule72h parser nil")
		}
	})

	t.Run("preserves injected parsers", func(t *testing.T) {
		t.Parallel()

		_, tracer := telemetrytest.SetupTracer(t)
		_, meter := telemetrytest.SetupMeter(t)
		nameFake := &fakeNameParser{}
		schedFake := &fakeDocumentParser{}

		svc, err := NewService(&ScraperSvcCfg{
			Store:      &fakeStore{},
			Scraper:    &fakeScraper{},
			S3Client:   &fakeS3Client{},
			BucketName: "test-bucket",
			Tracer:     tracer,
			Meter:      meter,
			Logger:     slog.New(slog.DiscardHandler),
			Parsers: &Parsers{
				Name:        nameFake,
				Schedule72h: schedFake,
			},
		})
		if err != nil {
			t.Fatalf("NewService() unexpected error: %v", err)
		}

		if svc.parsers.Name != nameFake {
			t.Errorf("svc.parsers.Name = %T, want injected *fakeNameParser", svc.parsers.Name)
		}
		if svc.parsers.Schedule72h != schedFake {
			t.Errorf("svc.parsers.Schedule72h = %T, want injected *fakeDocumentParser", svc.parsers.Schedule72h)
		}
	})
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
			name:     "resets to burst interval when new document found",
			current:  22*time.Minute + 30*time.Second,
			foundNew: true,
			want:     10 * time.Minute,
		},
		{
			name:     "applies backoff factor when no new document found",
			current:  10 * time.Minute,
			foundNew: false,
			want:     15 * time.Minute,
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

	t.Run("non-positive max jitter returns immediately", func(t *testing.T) {
		t.Parallel()

		for _, maxJitter := range []time.Duration{0, -5 * time.Second} {
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				if err := waitJitter(t.Context(), maxJitter, slog.New(slog.DiscardHandler)); err != nil {
					t.Fatalf("waitJitter(%v) unexpected error: %v", maxJitter, err)
				}
				if elapsed := time.Since(start); elapsed != 0 {
					t.Errorf("waitJitter(%v) elapsed = %v, want 0", maxJitter, elapsed)
				}
			})
		}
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

	t.Run("canceled context aborts wait", func(t *testing.T) {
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

			if err := <-errCh; !errors.Is(err, context.Canceled) {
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
			name:        "new terminal submits NEWTERMINAL review",
			curr:        terminal.Terminal{ID: 7, Name: "Altus AFB Passenger Terminal"},
			isNew:       true,
			scrapedName: "Altus AFB Passenger Terminal",
			wantReview: terminal.ReviewCfg{
				TerminalID: 7,
				Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
				Payload:    terminal.ReviewPayload{ProposedName: strPtr("Altus AFB Passenger Terminal")},
			},
			wantSubmit: true,
		},
		{
			name:        "renamed terminal submits NAMECHANGE review",
			curr:        terminal.Terminal{ID: 9, Name: "Old Terminal Name"},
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
			name:        "unchanged existing terminal skips review",
			curr:        terminal.Terminal{ID: 10, Name: "Altus AFB Passenger Terminal"},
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
	rawURLs := []*url.URL{
		mustParseURL(t, "/Portals/12/72h.pdf"),
		mustParseURL(t, "docs/schedule.pptx"),
		mustParseURL(t, "../Shared/latest.pdf?ver=2"),
		mustParseURL(t, "https://cdn.example.com/schedules/altus%2072h.pdf"),
	}

	want := []ProcessDocumentCfg{
		{SourceURL: "https://www.amc.af.mil/Portals/12/72h.pdf", DocType: terminal.DocumentTypeSchedule72h},
		{SourceURL: "https://www.amc.af.mil/Space-A/Terminals/Altus/docs/schedule.pptx", DocType: terminal.DocumentTypeSchedule72h},
		{SourceURL: "https://www.amc.af.mil/Space-A/Terminals/Shared/latest.pdf?ver=2", DocType: terminal.DocumentTypeSchedule72h},
		{SourceURL: "https://cdn.example.com/schedules/altus%2072h.pdf", DocType: terminal.DocumentTypeSchedule72h},
	}

	got := resolveDocumentTasks(baseURL, terminal.DocumentTypeSchedule72h, rawURLs)
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("resolveDocumentTasks() mismatch (-want +got):\n%s", diff)
	}
}

func TestService_syncTerminalMetadata(t *testing.T) {
	t.Parallel()

	const targetURL = "https://amc.example.com/altus"

	t.Run("normalizes name upserts and submits review for new terminal", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{})
		deps.nameParser.executeFn = func(context.Context, []byte) (string, error) {
			return "jb lewis-mcchord", nil
		}

		var gotUpsertName string
		wantTerm := terminal.Terminal{ID: 2, Name: "JB Lewis-McChord", PageURL: targetURL}
		deps.store.upsertTerminalFn = func(_ context.Context, name, _ string) (terminal.Terminal, bool, error) {
			gotUpsertName = name
			return wantTerm, true, nil
		}

		got, err := deps.service.syncTerminalMetadata(t.Context(), targetURL, []byte("<html/>"), deps.logger)
		if err != nil {
			t.Fatalf("syncTerminalMetadata() unexpected error: %v", err)
		}
		if gotUpsertName != "JB Lewis-McChord" {
			t.Errorf("UpsertTerminal name = %q, want %q", gotUpsertName, "JB Lewis-McChord")
		}
		if diff := cmp.Diff(wantTerm, got); diff != "" {
			t.Errorf("syncTerminalMetadata() mismatch (-want +got):\n%s", diff)
		}
		if len(deps.store.reviewCalls) != 1 || deps.store.reviewCalls[0].Reason != dbgen.TerminalReviewReasonNEWTERMINAL {
			t.Errorf("reviewCalls = %+v, want single NEWTERMINAL review", deps.store.reviewCalls)
		}
	})

	t.Run("review submission error is not propagated", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{})
		wantTerm := terminal.Terminal{ID: 4, Name: "Altus AFB Passenger Terminal", PageURL: targetURL}
		deps.store.upsertTerminalFn = func(context.Context, string, string) (terminal.Terminal, bool, error) {
			return wantTerm, true, nil
		}
		deps.store.upsertTerminalReviewFn = func(context.Context, terminal.ReviewCfg) error {
			return errors.New("review table locked")
		}

		got, err := deps.service.syncTerminalMetadata(t.Context(), targetURL, []byte("<html/>"), deps.logger)
		if err != nil {
			t.Fatalf("syncTerminalMetadata() unexpected error: %v", err)
		}
		if diff := cmp.Diff(wantTerm, got); diff != "" {
			t.Errorf("syncTerminalMetadata() mismatch (-want +got):\n%s", diff)
		}
	})

	errParse := errors.New("name parse failed")
	errUpsert := errors.New("upsert failed")

	errTests := []struct {
		name    string
		setup   func(d *testDeps)
		wantErr error
	}{
		{
			name: "name parser error",
			setup: func(d *testDeps) {
				d.nameParser.executeFn = func(context.Context, []byte) (string, error) {
					return "", errParse
				}
			},
			wantErr: errParse,
		},
		{
			name: "blank name fails normalization",
			setup: func(d *testDeps) {
				d.nameParser.executeFn = func(context.Context, []byte) (string, error) {
					return "   ", nil
				}
			},
		},
		{
			name: "store upsert error",
			setup: func(d *testDeps) {
				d.store.upsertTerminalFn = func(context.Context, string, string) (terminal.Terminal, bool, error) {
					return terminal.Terminal{}, false, errUpsert
				}
			},
			wantErr: errUpsert,
		},
	}

	for _, tt := range errTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			tt.setup(deps)

			_, err := deps.service.syncTerminalMetadata(t.Context(), targetURL, []byte("<html/>"), deps.logger)
			if err == nil {
				t.Fatal("syncTerminalMetadata() expected error, got nil")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("syncTerminalMetadata() error = %v, want %v", err, tt.wantErr)
			}
		})
	}
}

func TestService_processDocument_Success(t *testing.T) {
	t.Parallel()

	sourceTerm := terminal.Terminal{ID: 12, Name: "Altus AFB Passenger Terminal"}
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
			wantUpload := []s3UploadCall{{Bucket: "test-bucket", Key: wantKey, Body: tt.payload}}
			if diff := cmp.Diff(wantUpload, deps.s3.uploadCalls); diff != "" {
				t.Errorf("UploadFile calls mismatch (-want +got):\n%s", diff)
			}

			wantReady := []setReadyCall{{
				DocID:      55,
				ArchiveURL: "https://test-bucket.s3.example.com/" + wantKey,
			}}
			if diff := cmp.Diff(wantReady, deps.store.setReadyCalls); diff != "" {
				t.Errorf("SetDocumentReady calls mismatch (-want +got):\n%s", diff)
			}

			spans := findSpansByName(deps.recorder, ServiceName+".processDocument")
			if len(spans) != 1 || spans[0].Status().Code != codes.Unset {
				t.Errorf("processDocument spans = %d (want 1 with codes.Unset)", len(spans))
			}
		})
	}
}

func TestService_processDocument_Duplicate(t *testing.T) {
	t.Parallel()

	deps := newTestDeps(t, ScraperTimingCfg{})
	deps.scraper.getFn = func(context.Context, string) ([]byte, error) {
		return validPDFBytes, nil
	}
	deps.store.insertDocumentIfNewFn = func(context.Context, int32, terminal.DocumentType, terminal.DocumentFormat, string, string) (int32, time.Time, error) {
		return 0, time.Time{}, fmt.Errorf("hash conflict: %w", store.ErrDocumentExists)
	}

	isNew, err := deps.service.processDocument(t.Context(), terminal.Terminal{ID: 12, Name: "Altus AFB Passenger Terminal"}, ProcessDocumentCfg{
		SourceURL: "https://amc.example.com/docs/72h.pdf",
		DocType:   terminal.DocumentTypeSchedule72h,
	}, deps.logger)
	if err != nil {
		t.Fatalf("processDocument() unexpected error: %v", err)
	}
	if isNew {
		t.Error("processDocument() isNew = true, want false")
	}
	if len(deps.s3.uploadCalls) != 0 || len(deps.store.setReadyCalls) != 0 {
		t.Errorf("duplicate triggered upload (%d) or setReady (%d), want 0", len(deps.s3.uploadCalls), len(deps.store.setReadyCalls))
	}

	spans := findSpansByName(deps.recorder, ServiceName+".processDocument")
	if len(spans) != 1 || spans[0].Status().Code != codes.Unset {
		t.Errorf("duplicate processDocument spans = %d (want 1 with codes.Unset)", len(spans))
	}
}

func TestService_processDocument_Error(t *testing.T) {
	t.Parallel()

	errFetch := errors.New("fetch failed")
	errDB := errors.New("db insert failed")
	errUpload := errors.New("s3 upload failed")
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
			if len(spans) != 1 || spans[0].Status().Code != codes.Error {
				t.Errorf("processDocument error spans = %d (want 1 with codes.Error)", len(spans))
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
			name: "all duplicates returns false",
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
			name: "post-insert s3 error does not mark batch as new",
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

func TestService_scrapeTerminal(t *testing.T) {
	t.Parallel()

	const (
		terminalURL = "https://amc.example.com/Space-A/Altus/"
		resolvedDoc = "https://amc.example.com/Portals/12/72h.pdf"
	)

	t.Run("success resolves relative links and uploads new doc", func(t *testing.T) {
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

		foundNew, err := deps.service.scrapeTerminal(t.Context(), terminalURL, deps.logger, "baseline")
		if err != nil {
			t.Fatalf("scrapeTerminal() unexpected error: %v", err)
		}
		if !foundNew {
			t.Error("scrapeTerminal() foundNew = false, want true")
		}
		if diff := cmp.Diff([]string{terminalURL, resolvedDoc}, deps.scraper.calls()); diff != "" {
			t.Errorf("scraper calls mismatch (-want +got):\n%s", diff)
		}
		if got := len(deps.s3.uploadCalls); got != 1 {
			t.Errorf("S3 upload count = %d, want 1", got)
		}

		spans := findSpansByName(deps.recorder, ServiceName+".scrapeTerminal")
		if len(spans) != 1 || spans[0].Status().Code != codes.Unset {
			t.Errorf("scrapeTerminal spans = %d (want 1 with codes.Unset)", len(spans))
		}
	})

	errFetch := errors.New("network timeout")
	errName := errors.New("name missing")
	errDocParse := errors.New("schedule link missing")

	errTests := []struct {
		name             string
		targetURL        string
		setup            func(d *testDeps)
		wantErr          error
		wantScraperCalls int
	}{
		{
			name:             "invalid URL fails before fetching",
			targetURL:        "://bad-url",
			setup:            func(*testDeps) {},
			wantScraperCalls: 0,
		},
		{
			name:      "fetch error",
			targetURL: terminalURL,
			setup: func(d *testDeps) {
				d.scraper.getFn = func(context.Context, string) ([]byte, error) {
					return nil, errFetch
				}
			},
			wantErr:          errFetch,
			wantScraperCalls: 1,
		},
		{
			name:      "metadata sync error",
			targetURL: terminalURL,
			setup: func(d *testDeps) {
				d.nameParser.executeFn = func(context.Context, []byte) (string, error) {
					return "", errName
				}
			},
			wantErr:          errName,
			wantScraperCalls: 1,
		},
		{
			name:      "schedule parser error",
			targetURL: terminalURL,
			setup: func(d *testDeps) {
				d.schedParser.executeFn = func(context.Context, []byte) ([]*url.URL, error) {
					return nil, errDocParse
				}
			},
			wantErr:          errDocParse,
			wantScraperCalls: 1,
		},
	}

	for _, tt := range errTests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			deps := newTestDeps(t, ScraperTimingCfg{})
			tt.setup(deps)

			foundNew, err := deps.service.scrapeTerminal(t.Context(), tt.targetURL, deps.logger, "baseline")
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
			if len(spans) != 1 || spans[0].Status().Code != codes.Error {
				t.Errorf("scrapeTerminal error spans = %d (want 1 with codes.Error)", len(spans))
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

	defaultTiming := ScraperTimingCfg{
		BaselineInterval:   20 * time.Minute,
		BurstInterval:      10 * time.Minute,
		BurstBackoffFactor: 1.5,
	}

	type scrapeOutcome struct {
		foundNew bool
		err      error
	}

	// configureBurstDeps drives a deterministic sequence of scrape outcomes
	// and records the virtual elapsed time of each terminal page scrape.
	configureBurstDeps := func(t *testing.T, deps *testDeps, outcomes []scrapeOutcome) func() []time.Duration {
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

		return func() []time.Duration {
			mu.Lock()
			defer mu.Unlock()
			return append([]time.Duration(nil), timestamps...)
		}
	}

	t.Run("no new documents ends after baseline", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, defaultTiming)
		gotTimes := configureBurstDeps(t, deps, []scrapeOutcome{{foundNew: false}})

		synctest.Test(t, func(t *testing.T) {
			if err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		if diff := cmp.Diff([]time.Duration{0}, gotTimes()); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("baseline scrape error stops immediately", func(t *testing.T) {
		t.Parallel()

		errBoom := errors.New("baseline fetch failed")
		deps := newTestDeps(t, defaultTiming)
		gotTimes := configureBurstDeps(t, deps, []scrapeOutcome{{err: errBoom}})

		synctest.Test(t, func(t *testing.T) {
			err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger)
			if !errors.Is(err, errBoom) {
				t.Errorf("runBurstableScraper() error = %v, want %v", err, errBoom)
			}
		})

		if diff := cmp.Diff([]time.Duration{0}, gotTimes()); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("backoff decays to baseline ceiling", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, defaultTiming)
		gotTimes := configureBurstDeps(t, deps, []scrapeOutcome{
			{foundNew: true},  // baseline at t=0 -> next 10m
			{foundNew: false}, // burst_1 at t=10m -> next 15m
			{foundNew: false}, // burst_2 at t=25m -> next 22.5m >= 20m -> stop
		})

		synctest.Test(t, func(t *testing.T) {
			if err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		wantTimes := []time.Duration{0, 10 * time.Minute, 25 * time.Minute}
		if diff := cmp.Diff(wantTimes, gotTimes()); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("new document during burst resets backoff interval", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, defaultTiming)
		gotTimes := configureBurstDeps(t, deps, []scrapeOutcome{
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

		wantTimes := []time.Duration{0, 10 * time.Minute, 20 * time.Minute, 35 * time.Minute}
		if diff := cmp.Diff(wantTimes, gotTimes()); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("deadline budget yields before exceeding window", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   30 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})
		gotTimes := configureBurstDeps(t, deps, []scrapeOutcome{
			{foundNew: true},  // baseline at t=0; 20m remaining >= 10m+10s -> burst_1 allowed
			{foundNew: false}, // burst_1 at t=10m; 10m remaining < 15m+10s -> yields cleanly
		})

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Minute)
			defer cancel()

			if err := deps.service.runBurstableScraper(ctx, terminalURL, deps.logger); err != nil {
				t.Fatalf("runBurstableScraper() unexpected error: %v", err)
			}
		})

		wantTimes := []time.Duration{0, 10 * time.Minute}
		if diff := cmp.Diff(wantTimes, gotTimes()); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("canceled while waiting for burst timer", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, defaultTiming)
		gotTimes := configureBurstDeps(t, deps, []scrapeOutcome{{foundNew: true}})

		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()

			errCh := make(chan error, 1)
			go func() {
				errCh <- deps.service.runBurstableScraper(ctx, terminalURL, deps.logger)
			}()

			synctest.Wait()
			cancel()

			if err := <-errCh; !errors.Is(err, context.Canceled) {
				t.Errorf("runBurstableScraper() error = %v, want %v", err, context.Canceled)
			}
		})

		if diff := cmp.Diff([]time.Duration{0}, gotTimes()); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})

	t.Run("burst scrape error stops burst and wraps error", func(t *testing.T) {
		t.Parallel()

		errBurst := errors.New("burst fetch failed")
		deps := newTestDeps(t, defaultTiming)
		gotTimes := configureBurstDeps(t, deps, []scrapeOutcome{
			{foundNew: true},
			{err: errBurst},
		})

		synctest.Test(t, func(t *testing.T) {
			err := deps.service.runBurstableScraper(t.Context(), terminalURL, deps.logger)
			if !errors.Is(err, errBurst) {
				t.Errorf("runBurstableScraper() error = %v, want %v", err, errBurst)
			}
		})

		wantTimes := []time.Duration{0, 10 * time.Minute}
		if diff := cmp.Diff(wantTimes, gotTimes()); diff != "" {
			t.Errorf("scrape timestamps mismatch (-want +got):\n%s", diff)
		}
	})
}

func TestService_Execute(t *testing.T) {
	t.Parallel()

	t.Run("store error returns early without scraping", func(t *testing.T) {
		t.Parallel()

		errDB := errors.New("database unreachable")
		deps := newTestDeps(t, ScraperTimingCfg{})
		deps.store.getTerminalURLsFn = func(context.Context) ([]string, error) {
			return nil, errDB
		}

		if err := deps.service.Execute(t.Context()); !errors.Is(err, errDB) {
			t.Errorf("Execute() error = %v, want %v", err, errDB)
		}
		if got := len(deps.scraper.calls()); got != 0 {
			t.Errorf("scraper calls = %d, want 0", got)
		}
	})

	t.Run("empty terminal list is a no-op", func(t *testing.T) {
		t.Parallel()

		deps := newTestDeps(t, ScraperTimingCfg{})
		if err := deps.service.Execute(t.Context()); err != nil {
			t.Errorf("Execute() unexpected error: %v", err)
		}
		if got := len(deps.scraper.calls()); got != 0 {
			t.Errorf("scraper calls = %d, want 0", got)
		}
	})

	t.Run("concurrent terminals isolate errors and complete bursts", func(t *testing.T) {
		t.Parallel()

		const (
			terminalAURL = "https://amc.example.com/terminal-a"
			terminalBURL = "https://amc.example.com/terminal-b"
			terminalCURL = "https://amc.example.com/terminal-c"
			docAURL      = "https://amc.example.com/docs/a-72h.pdf"
			docBURL      = "https://amc.example.com/docs/b-72h.pdf"
		)

		pdfA := []byte("%PDF-1.7\n%terminal-a-schedule")
		pdfB := []byte("%PDF-1.7\n%terminal-b-duplicate")
		discoveredAt := time.Date(2026, 9, 16, 12, 30, 0, 500_000_000, time.UTC)

		deps := newTestDeps(t, ScraperTimingCfg{
			BaselineInterval:   15 * time.Minute,
			BurstInterval:      10 * time.Minute,
			BurstBackoffFactor: 1.5,
		})

		synctest.Test(t, func(t *testing.T) {
			var seenDocA atomic.Bool

			deps.store.getTerminalURLsFn = func(context.Context) ([]string, error) {
				return []string{terminalAURL, terminalBURL, terminalCURL}, nil
			}
			deps.store.upsertTerminalFn = func(_ context.Context, name, pageURL string) (terminal.Terminal, bool, error) {
				if pageURL == terminalAURL {
					return terminal.Terminal{ID: 10, Name: name, PageURL: pageURL}, false, nil
				}
				return terminal.Terminal{ID: 20, Name: name, PageURL: pageURL}, false, nil
			}
			deps.store.insertDocumentIfNewFn = func(_ context.Context, terminalID int32, _ terminal.DocumentType, _ terminal.DocumentFormat, docURL, _ string) (int32, time.Time, error) {
				if terminalID == 10 && docURL == docAURL && seenDocA.CompareAndSwap(false, true) {
					return 101, discoveredAt, nil
				}
				return 0, time.Time{}, store.ErrDocumentExists
			}

			deps.scraper.getFn = func(_ context.Context, targetURL string) ([]byte, error) {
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
			}
			deps.nameParser.executeFn = func(_ context.Context, data []byte) (string, error) {
				if string(data) == "page-a" {
					return "altus afb passenger terminal", nil
				}
				return "dover afb passenger terminal", nil
			}
			deps.schedParser.executeFn = func(_ context.Context, data []byte) ([]*url.URL, error) {
				if string(data) == "page-a" {
					return []*url.URL{{Path: "/docs/a-72h.pdf"}}, nil
				}
				return []*url.URL{{Path: "/docs/b-72h.pdf"}}, nil
			}

			if err := deps.service.Execute(t.Context()); err != nil {
				t.Fatalf("Execute() unexpected error: %v", err)
			}

			// Terminal A: baseline (new doc) + burst_1 (duplicate -> next 15m >= 15m -> stop).
			if got, want := deps.scraper.callsFor(terminalAURL), 2; got != want {
				t.Errorf("terminal A scrape count = %d, want %d", got, want)
			}
			// Terminal B: baseline only (duplicate -> no burst).
			if got, want := deps.scraper.callsFor(terminalBURL), 1; got != want {
				t.Errorf("terminal B scrape count = %d, want %d", got, want)
			}
			// Terminal C: baseline error isolated from siblings.
			if got, want := deps.scraper.callsFor(terminalCURL), 1; got != want {
				t.Errorf("terminal C scrape count = %d, want %d", got, want)
			}

			wantKey := NameDocument(
				terminal.DocumentTypeSchedule72h,
				"Altus AFB Passenger Terminal",
				sha256Hex(pdfA),
				discoveredAt,
				terminal.DocumentFormatPdf,
			)
			if diff := cmp.Diff([]s3UploadCall{{Bucket: "test-bucket", Key: wantKey, Body: pdfA}}, deps.s3.uploadCalls); diff != "" {
				t.Errorf("S3 uploads mismatch (-want +got):\n%s", diff)
			}
			if diff := cmp.Diff([]setReadyCall{{DocID: 101, ArchiveURL: "https://test-bucket.s3.example.com/" + wantKey}}, deps.store.setReadyCalls); diff != "" {
				t.Errorf("SetDocumentReady calls mismatch (-want +got):\n%s", diff)
			}
		})
	})
}
