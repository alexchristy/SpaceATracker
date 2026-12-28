package extract_test

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"

	"github.com/alexchristy/SpaceATracker/internal/extract"
	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

type fakeStore struct {
	getReadyFn func(ctx context.Context) ([]terminal.DocumentWithTerminal, error)
	saveFn     func(ctx context.Context, docID int32, rawFlights []terminal.RawFlight) error

	mu    sync.Mutex
	saved map[int32][]terminal.RawFlight
}

func newFakeStore(docs []terminal.DocumentWithTerminal) *fakeStore {
	s := &fakeStore{
		saved: make(map[int32][]terminal.RawFlight),
	}
	s.getReadyFn = func(_ context.Context) ([]terminal.DocumentWithTerminal, error) {
		return docs, nil
	}
	s.saveFn = func(_ context.Context, docID int32, rawFlights []terminal.RawFlight) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.saved[docID] = slices.Clone(rawFlights)
		return nil
	}
	return s
}

func (f *fakeStore) GetReadyDocuments(ctx context.Context) ([]terminal.DocumentWithTerminal, error) {
	return f.getReadyFn(ctx)
}

func (f *fakeStore) SaveRawFlights(ctx context.Context, docID int32, rawFlights []terminal.RawFlight) error {
	return f.saveFn(ctx, docID, rawFlights)
}

type fakeObjectStore struct {
	downloadFn func(ctx context.Context, bucketName, key string) ([]byte, error)
}

func newFakeObjectStore(payloads map[string][]byte) *fakeObjectStore {
	return &fakeObjectStore{
		downloadFn: func(_ context.Context, _, key string) ([]byte, error) {
			data, ok := payloads[key]
			if !ok {
				return nil, errors.New("object not found")
			}
			return data, nil
		},
	}
}

func (f *fakeObjectStore) DownloadFile(ctx context.Context, bucketName, key string) ([]byte, error) {
	return f.downloadFn(ctx, bucketName, key)
}

func (f *fakeObjectStore) ObjectKeyFromURL(archiveURL string) (string, error) {
	return archiveURL, nil
}

type fakeExtractor struct {
	extractFn func(ctx context.Context, pdf []byte) (terminal.ExtractionResult, error)
}

func (f *fakeExtractor) ExtractFlights(ctx context.Context, pdf []byte) (terminal.ExtractionResult, error) {
	return f.extractFn(ctx, pdf)
}

func newTestService(
	t *testing.T,
	st extract.Store,
	obj extract.ObjectStore,
	ext extract.Extractor,
	maxConcurrency int,
) (*extract.Service, *tracetest.SpanRecorder, *metric.ManualReader) {
	t.Helper()

	spanRecorder, tracer := telemetrytest.SetupTracer(t)
	metricReader, meter := telemetrytest.SetupMeter(t)

	svc, err := extract.NewService(&extract.ServiceConfig{
		Store:          st,
		ObjectStore:    obj,
		Extractor:      ext,
		BucketName:     "test-bucket",
		MaxConcurrency: maxConcurrency,
		Tracer:         tracer,
		Meter:          meter,
		Logger:         slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatalf("NewService() unexpected error: %v", err)
	}

	return svc, spanRecorder, metricReader
}

func sampleDoc(id, terminalID int32, terminalName, archiveURL string) terminal.DocumentWithTerminal {
	return terminal.DocumentWithTerminal{
		Document: terminal.Document{
			ID:           id,
			TerminalID:   terminalID,
			Type:         terminal.DocumentTypeSchedule72h,
			Format:       terminal.DocumentFormatPdf,
			SourceURL:    "https://www.amc.af.mil/doc.pdf",
			Hash:         "deadbeef",
			ArchiveURL:   archiveURL,
			DiscoveredAt: time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC),
			Status:       terminal.DocumentStatusReady,
		},
		Terminal: terminal.Terminal{
			ID:      terminalID,
			Name:    terminalName,
			PageURL: "https://www.amc.af.mil/terminal",
		},
	}
}

func collectMetricValue(t *testing.T, reader *metric.ManualReader, name string, wantAttrs ...attribute.KeyValue) (int64, bool) {
	t.Helper()

	var rm metricdata.ResourceMetrics
	if err := reader.Collect(t.Context(), &rm); err != nil {
		t.Fatalf("collect metrics: %v", err)
	}

	wantSet := attribute.NewSet(wantAttrs...)
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			if m.Name != name {
				continue
			}
			sum, ok := m.Data.(metricdata.Sum[int64])
			if !ok {
				t.Fatalf("metric %q data type = %T, want metricdata.Sum[int64]", name, m.Data)
			}
			for _, dp := range sum.DataPoints {
				if dp.Attributes.Equals(&wantSet) {
					return dp.Value, true
				}
			}
		}
	}
	return 0, false
}

func TestService_Execute_SuccessAndTelemetry(t *testing.T) {
	t.Parallel()

	doc1 := sampleDoc(101, 1, "Dover AFB", "https://bucket.example.com/dover-1.pdf")
	doc2 := sampleDoc(102, 1, "Dover AFB", "https://bucket.example.com/dover-2.pdf")
	doc3 := sampleDoc(103, 2, "Ramstein AB", "https://bucket.example.com/ramstein-empty.pdf")

	st := newFakeStore([]terminal.DocumentWithTerminal{doc1, doc2, doc3})
	obj := newFakeObjectStore(map[string][]byte{
		doc1.Document.ArchiveURL: []byte("pdf-1"),
		doc2.Document.ArchiveURL: []byte("pdf-2"),
		doc3.Document.ArchiveURL: []byte("pdf-3"),
	})
	ext := &fakeExtractor{
		extractFn: func(_ context.Context, pdf []byte) (terminal.ExtractionResult, error) {
			switch string(pdf) {
			case "pdf-1":
				return terminal.ExtractionResult{
					Flights: []terminal.RawFlight{
						{Destinations: []string{"RAMSTEIN AB"}},
						{Destinations: []string{"ROTA NS"}},
					},
					Model:           "models/gemini-3.5-flash-lite",
					MediaResolution: "medium",
					ResponseBytes:   256,
					Usage:           terminal.TokenUsage{PromptTokens: 1000, ResponseTokens: 200, ThoughtTokens: 50},
				}, nil
			case "pdf-2":
				return terminal.ExtractionResult{
					Flights:         []terminal.RawFlight{{Destinations: []string{"MILDENHALL RAF"}}},
					Model:           "models/gemini-3.5-flash-lite",
					MediaResolution: "medium",
					ResponseBytes:   128,
					Usage:           terminal.TokenUsage{PromptTokens: 800, ResponseTokens: 100, ThoughtTokens: 25},
				}, nil
			default:
				return terminal.ExtractionResult{
					Flights:         []terminal.RawFlight{},
					Model:           "models/gemini-3.5-flash-lite",
					MediaResolution: "medium",
					ResponseBytes:   16,
					Usage:           terminal.TokenUsage{PromptTokens: 500, ResponseTokens: 10},
				}, nil
			}
		},
	}

	svc, spanRecorder, metricReader := newTestService(t, st, obj, ext, 2)
	if err := svc.Execute(t.Context()); err != nil {
		t.Fatalf("Execute() unexpected error: %v", err)
	}

	if got := len(st.saved[101]); got != 2 {
		t.Errorf("saved flights for doc 101 = %d, want 2", got)
	}
	if got := len(st.saved[102]); got != 1 {
		t.Errorf("saved flights for doc 102 = %d, want 1", got)
	}
	if flights, ok := st.saved[103]; !ok || len(flights) != 0 {
		t.Errorf("saved flights for doc 103 = (%v, exists=%v), want empty slice saved", flights, ok)
	}

	for _, sp := range spanRecorder.Ended() {
		if sp.Status().Code != codes.Unset {
			t.Errorf("span %q status = %v, want %v", sp.Name(), sp.Status().Code, codes.Unset)
		}
	}

	for _, tc := range []struct {
		tokenType string
		want      int64
	}{
		{tokenType: "prompt", want: 2300},
		{tokenType: "response", want: 310},
		{tokenType: "thought", want: 75},
	} {
		got, found := collectMetricValue(
			t, metricReader, "extract_genai_tokens_total",
			attribute.String("media.resolution", "medium"),
			attribute.String("model", "models/gemini-3.5-flash-lite"),
			attribute.String("token.type", tc.tokenType),
		)
		if !found || got != tc.want {
			t.Errorf("extract_genai_tokens_total{token.type=%s} = (%d, found=%v), want %d", tc.tokenType, got, found, tc.want)
		}
	}

	gotDocs, found := collectMetricValue(
		t, metricReader, "extract_documents_processed_total",
		attribute.String("status", "success"),
		attribute.String("document.type", string(terminal.DocumentTypeSchedule72h)),
		attribute.String("document.format", string(terminal.DocumentFormatPdf)),
	)
	if !found || gotDocs != 3 {
		t.Errorf("extract_documents_processed_total{status=success} = (%d, found=%v), want 3", gotDocs, found)
	}

	gotDoverFlights, found := collectMetricValue(
		t, metricReader, "extract_raw_flights_total",
		attribute.Int64("terminal.id", 1),
		attribute.String("terminal.name", "Dover AFB"),
		attribute.String("document.type", string(terminal.DocumentTypeSchedule72h)),
	)
	if !found || gotDoverFlights != 3 {
		t.Errorf("extract_raw_flights_total{Dover AFB} = (%d, found=%v), want 3", gotDoverFlights, found)
	}
}

func TestService_Execute_PerDocumentFailureIsolation(t *testing.T) {
	t.Parallel()

	docBadDownload := sampleDoc(1, 10, "Bad S3 Terminal", "https://bucket.example.com/missing.pdf")
	docBadSave := sampleDoc(2, 11, "Bad DB Terminal", "https://bucket.example.com/db-fail.pdf")
	docGood := sampleDoc(3, 12, "Good Terminal", "https://bucket.example.com/good.pdf")

	st := newFakeStore([]terminal.DocumentWithTerminal{docBadDownload, docBadSave, docGood})
	origSave := st.saveFn
	st.saveFn = func(ctx context.Context, docID int32, rawFlights []terminal.RawFlight) error {
		if docID == docBadSave.Document.ID {
			return errors.New("db write failed")
		}
		return origSave(ctx, docID, rawFlights)
	}

	obj := newFakeObjectStore(map[string][]byte{
		docBadSave.Document.ArchiveURL: []byte("pdf-db-fail"),
		docGood.Document.ArchiveURL:    []byte("pdf-good"),
	})

	ext := &fakeExtractor{
		extractFn: func(_ context.Context, _ []byte) (terminal.ExtractionResult, error) {
			return terminal.ExtractionResult{
				Flights:         []terminal.RawFlight{{Destinations: []string{"DEST"}}},
				Model:           "models/gemini-3.5-flash-lite",
				MediaResolution: "medium",
				Usage:           terminal.TokenUsage{PromptTokens: 400, ResponseTokens: 80},
			}, nil
		},
	}

	svc, _, metricReader := newTestService(t, st, obj, ext, 2)
	if err := svc.Execute(t.Context()); err != nil {
		t.Fatalf("Execute() error = %v, want nil (per-doc failures are isolated)", err)
	}

	wantSaved := map[int32][]terminal.RawFlight{
		docGood.Document.ID: {{Destinations: []string{"DEST"}}},
	}
	if diff := cmp.Diff(wantSaved, st.saved); diff != "" {
		t.Errorf("saved flights mismatch (-want +got):\n%s", diff)
	}

	gotErrDocs, _ := collectMetricValue(
		t, metricReader, "extract_documents_processed_total",
		attribute.String("status", "error"),
		attribute.String("document.type", string(terminal.DocumentTypeSchedule72h)),
		attribute.String("document.format", string(terminal.DocumentFormatPdf)),
	)
	gotOkDocs, _ := collectMetricValue(
		t, metricReader, "extract_documents_processed_total",
		attribute.String("status", "success"),
		attribute.String("document.type", string(terminal.DocumentTypeSchedule72h)),
		attribute.String("document.format", string(terminal.DocumentFormatPdf)),
	)
	if gotErrDocs != 2 || gotOkDocs != 1 {
		t.Errorf("documents_processed = (error:%d, success:%d), want (2, 1)", gotErrDocs, gotOkDocs)
	}

	// Both docBadSave and docGood invoked GenAI, so token spend is metered even when DB save fails.
	gotPrompt, _ := collectMetricValue(
		t, metricReader, "extract_genai_tokens_total",
		attribute.String("media.resolution", "medium"),
		attribute.String("model", "models/gemini-3.5-flash-lite"),
		attribute.String("token.type", "prompt"),
	)
	if gotPrompt != 800 {
		t.Errorf("prompt tokens = %d, want 800", gotPrompt)
	}
}

func TestService_Execute_GetReadyDocumentsError(t *testing.T) {
	t.Parallel()

	wantErr := errors.New("database unreachable")
	st := &fakeStore{
		getReadyFn: func(_ context.Context) ([]terminal.DocumentWithTerminal, error) {
			return nil, wantErr
		},
	}

	svc, spanRecorder, _ := newTestService(t, st, newFakeObjectStore(nil), &fakeExtractor{}, 2)

	err := svc.Execute(t.Context())
	if !errors.Is(err, wantErr) {
		t.Fatalf("Execute() error = %v, want %v", err, wantErr)
	}

	spans := spanRecorder.Ended()
	if len(spans) != 1 || spans[0].Status().Code != codes.Error {
		t.Errorf("expected 1 errored root span, got %d spans", len(spans))
	}
}

func TestService_Execute_StopsDispatchOnContextCancel(t *testing.T) {
	t.Parallel()

	docs := []terminal.DocumentWithTerminal{
		sampleDoc(1, 1, "Terminal A", "https://bucket.example.com/1.pdf"),
		sampleDoc(2, 1, "Terminal A", "https://bucket.example.com/2.pdf"),
		sampleDoc(3, 1, "Terminal A", "https://bucket.example.com/3.pdf"),
	}
	st := newFakeStore(docs)
	obj := newFakeObjectStore(map[string][]byte{
		docs[0].Document.ArchiveURL: []byte("1"),
		docs[1].Document.ArchiveURL: []byte("2"),
		docs[2].Document.ArchiveURL: []byte("3"),
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	var calls atomic.Int32
	ext := &fakeExtractor{
		extractFn: func(_ context.Context, _ []byte) (terminal.ExtractionResult, error) {
			calls.Add(1)
			cancel()
			return terminal.ExtractionResult{}, context.Canceled
		},
	}

	svc, _, _ := newTestService(t, st, obj, ext, 1)
	if err := svc.Execute(ctx); err != nil {
		t.Fatalf("Execute() error = %v, want nil on cancellation", err)
	}

	if gotCalls := int(calls.Load()); gotCalls != 1 {
		t.Errorf("extractor calls = %d, want 1 (remaining docs skipped after cancel)", gotCalls)
	}
}
