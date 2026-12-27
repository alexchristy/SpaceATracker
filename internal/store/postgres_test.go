//go:build integration

package store_test

import (
	stdcmp "cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/go-cmp/cmp/cmpopts"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/modules/postgres"
	"github.com/testcontainers/testcontainers-go/network"
	"github.com/testcontainers/testcontainers-go/wait"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace/noop"

	"github.com/alexchristy/SpaceATracker/internal/store"
	"github.com/alexchristy/SpaceATracker/internal/store/dbgen"
	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

var (
	testPool    *pgxpool.Pool
	testConnStr string
)

func run(ctx context.Context, m *testing.M) (int, error) {
	// Create docker test network
	testNet, err := network.New(ctx)
	if err != nil {
		return 0, fmt.Errorf("create test network: %w", err)
	}
	defer func() {
		_ = testNet.Remove(ctx)
	}()

	// Create Postgres container
	const dbAlias = "postgres-db"
	pgContainer, err := postgres.Run(ctx,
		"postgres:18-alpine",
		postgres.WithDatabase("testdb"),
		postgres.WithUsername("testuser"),
		postgres.WithPassword("testpass"),
		network.WithNetwork([]string{dbAlias}, testNet),
		testcontainers.WithWaitStrategy(
			wait.ForLog("database system is ready to accept connections").
				WithOccurrence(2).
				WithStartupTimeout(30*time.Second),
		),
	)
	if err != nil {
		return 0, fmt.Errorf("start postgres container: %w", err)
	}
	defer func() {
		_ = pgContainer.Terminate(ctx)
	}()

	// Locate migrations
	migrationPath, err := filepath.Abs("../../db/migrations")
	if err != nil {
		return 0, fmt.Errorf("resolve migration path: %w", err)
	}

	migrateReq := testcontainers.ContainerRequest{
		Image:    "migrate/migrate",
		Networks: []string{testNet.Name},
		Files: []testcontainers.ContainerFile{
			{
				HostFilePath:      migrationPath,
				ContainerFilePath: "/migrations",
				FileMode:          0o644,
			},
		},
		Cmd: []string{
			"-path=/migrations",
			"-database=postgres://testuser:testpass@" + dbAlias + ":5432/testdb?sslmode=disable",
			"up",
		},
		WaitingFor: wait.ForExit().WithExitTimeout(30 * time.Second),
	}

	migrateContainer, err := testcontainers.GenericContainer(ctx,
		testcontainers.GenericContainerRequest{
			ContainerRequest: migrateReq,
			Started:          true,
		},
	)
	if err != nil {
		return 0, fmt.Errorf("run migration container: %w", err)
	}
	defer func() {
		_ = migrateContainer.Terminate(ctx)
	}()

	state, err := migrateContainer.State(ctx)
	if err != nil {
		return 0, fmt.Errorf("inspect migration container state: %w", err)
	}
	if state.ExitCode != 0 {
		return 0, fmt.Errorf("migration container exited with code %d", state.ExitCode)
	}

	// Get connection string for dependencies
	testConnStr, err = pgContainer.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		return 0, fmt.Errorf("retrieve connection string: %w", err)
	}

	testPool, err = store.NewPostgresPool(ctx, testConnStr)
	if err != nil {
		return 0, fmt.Errorf("connect to database pool: %w", err)
	}
	defer testPool.Close()

	return m.Run(), nil
}

func TestMain(m *testing.M) {
	ctx := context.Background()
	exitCode, err := run(ctx, m)
	if err != nil {
		log.Printf("postgres test container setup failed: %v", err)
		os.Exit(1)
	}

	os.Exit(exitCode)
}

func setupTest(t *testing.T) *pgxpool.Pool {
	t.Helper()

	_, err := testPool.Exec(t.Context(), "TRUNCATE TABLE discovered_terminals, terminals RESTART IDENTITY CASCADE;")
	if err != nil {
		t.Fatalf("truncate test tables: %v", err)
	}

	return testPool
}

func newTestAdapter(t *testing.T) (*pgxpool.Pool, *tracetest.SpanRecorder, *store.PostgresAdapter) {
	t.Helper()

	pool := setupTest(t)
	recorder, tracer := telemetrytest.SetupTracer(t)
	return pool, recorder, store.NewPostgresAdapter(pool, tracer)
}

func newSeedAdapter(pool *pgxpool.Pool) *store.PostgresAdapter {
	return store.NewPostgresAdapter(pool, noop.NewTracerProvider().Tracer("seed"))
}

func seedTerminal(t *testing.T, pool *pgxpool.Pool, name, pageURL string) terminal.Terminal {
	t.Helper()

	term, _, err := newSeedAdapter(pool).UpsertTerminal(t.Context(), name, pageURL)
	if err != nil {
		t.Fatalf("seed terminal (%q, %q): %v", name, pageURL, err)
	}
	return term
}

func seedDocument(t *testing.T, pool *pgxpool.Pool, terminalID int32, docFormat terminal.DocumentFormat, docURL, hash string) int32 {
	t.Helper()

	docID, _, err := newSeedAdapter(pool).InsertDocumentIfNew(
		t.Context(),
		terminalID,
		terminal.DocumentTypeSchedule72h,
		docFormat,
		docURL,
		hash,
	)
	if err != nil {
		t.Fatalf("seed document (terminal=%d, hash=%q): %v", terminalID, hash, err)
	}
	return docID
}

func assertSpan(t *testing.T, recorder *tracetest.SpanRecorder, wantName string, wantCode codes.Code) {
	t.Helper()

	spans := recorder.Ended()
	if got, want := len(spans), 1; got != want {
		t.Fatalf("recorded %d spans, want %d", got, want)
	}

	span := spans[0]
	if got := span.Name(); got != wantName {
		t.Errorf("span name = %q, want %q", got, wantName)
	}
	if got := span.Status().Code; got != wantCode {
		t.Errorf("span status code = %v, want %v", got, wantCode)
	}
}

func testHash(ch string) string {
	return strings.Repeat(ch, 64)
}

func strPtr(s string) *string {
	return &s
}

func TestPostgres_NewPostgresPool_Error(t *testing.T) {
	t.Parallel()

	invalidURL := "invalid://url"
	if _, err := store.NewPostgresPool(t.Context(), invalidURL); err == nil {
		t.Fatalf("NewPostgresPool(%q) expected error, got nil", invalidURL)
	}
}

func TestPostgres_SaveTerminalURLs_Success(t *testing.T) {
	pool, recorder, adapter := newTestAdapter(t)

	inputs := []string{"https://fake1.url", "https://fake2.url"}
	if err := adapter.SaveTerminalURLs(t.Context(), inputs); err != nil {
		t.Fatalf("SaveTerminalURLs(%q) unexpected error: %v", inputs, err)
	}

	var count int
	if err := pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM discovered_terminals;").Scan(&count); err != nil {
		t.Fatalf("row count query failed: %v", err)
	}
	if got, want := count, len(inputs); got != want {
		t.Errorf("row count = %d, want %d", got, want)
	}

	assertSpan(t, recorder, store.PostgresAdapterName+".SaveTerminalURLs", codes.Unset)
}

func TestPostgres_SaveTerminalURLs_ContextCanceled(t *testing.T) {
	_, recorder, adapter := newTestAdapter(t)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	inputs := []string{"https://fake.url"}
	if err := adapter.SaveTerminalURLs(ctx, inputs); !errors.Is(err, context.Canceled) {
		t.Errorf("SaveTerminalURLs(%q) error = %v, want %v", inputs, err, context.Canceled)
	}

	assertSpan(t, recorder, store.PostgresAdapterName+".SaveTerminalURLs", codes.Error)
}

func TestPostgres_SaveTerminalURLs_ConnectionClosed(t *testing.T) {
	pool, err := store.NewPostgresPool(t.Context(), testConnStr)
	if err != nil {
		t.Fatalf("create postgres connection pool: %v", err)
	}

	recorder, tracer := telemetrytest.SetupTracer(t)
	adapter := store.NewPostgresAdapter(pool, tracer)
	pool.Close()

	inputs := []string{"https://fake.url"}
	if err = adapter.SaveTerminalURLs(t.Context(), inputs); err == nil {
		t.Fatalf("SaveTerminalURLs(%q) expected error, got nil", inputs)
	}

	assertSpan(t, recorder, store.PostgresAdapterName+".SaveTerminalURLs", codes.Error)
}

func TestPostgres_GetTerminalURLs(t *testing.T) {
	t.Run("empty table", func(t *testing.T) {
		_, recorder, adapter := newTestAdapter(t)

		got, err := adapter.GetTerminalURLs(t.Context())
		if err != nil {
			t.Fatalf("GetTerminalURLs() unexpected error: %v", err)
		}
		if len(got) != 0 {
			t.Errorf("GetTerminalURLs() = %q, want empty slice", got)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".GetTerminalURLs", codes.Unset)
	})

	t.Run("returns deduplicated saved URLs", func(t *testing.T) {
		pool, recorder, adapter := newTestAdapter(t)

		want := []string{
			"https://example.com/terminal-a",
			"https://example.com/terminal-b",
			"https://example.com/terminal-c",
		}
		seedInput := append(append([]string(nil), want...), want[0])
		if err := newSeedAdapter(pool).SaveTerminalURLs(t.Context(), seedInput); err != nil {
			t.Fatalf("seed discovered terminal URLs: %v", err)
		}

		got, err := adapter.GetTerminalURLs(t.Context())
		if err != nil {
			t.Fatalf("GetTerminalURLs() unexpected error: %v", err)
		}
		if diff := cmp.Diff(want, got, cmpopts.SortSlices(stdcmp.Less[string])); diff != "" {
			t.Errorf("GetTerminalURLs() mismatch (-want +got):\n%s", diff)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".GetTerminalURLs", codes.Unset)
	})
}

func TestPostgres_UpsertTerminal(t *testing.T) {
	const (
		origName = "Altus AFB Passenger Terminal"
		newName  = "Renamed Altus Terminal"
		pageURL  = "https://www.amc.af.mil/terminals/altus"
	)

	t.Run("inserts new terminal", func(t *testing.T) {
		_, recorder, adapter := newTestAdapter(t)

		got, isNew, err := adapter.UpsertTerminal(t.Context(), origName, pageURL)
		if err != nil {
			t.Fatalf("UpsertTerminal() unexpected error: %v", err)
		}
		if !isNew {
			t.Error("UpsertTerminal() isNew = false, want true")
		}
		if got.ID <= 0 {
			t.Errorf("UpsertTerminal() ID = %d, want > 0", got.ID)
		}

		want := terminal.Terminal{ID: got.ID, Name: origName, PageURL: pageURL}
		if diff := cmp.Diff(want, got); diff != "" {
			t.Errorf("UpsertTerminal() mismatch (-want +got):\n%s", diff)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".UpsertTerminal", codes.Unset)
	})

	t.Run("conflict preserves name and advances last_checked_at", func(t *testing.T) {
		pool, recorder, adapter := newTestAdapter(t)
		orig := seedTerminal(t, pool, origName, pageURL)

		var backdatedCheckedAt time.Time
		err := pool.QueryRow(
			t.Context(),
			"UPDATE terminals SET last_checked_at = NOW() - INTERVAL '1 hour' WHERE id = $1 RETURNING last_checked_at;",
			orig.ID,
		).Scan(&backdatedCheckedAt)
		if err != nil {
			t.Fatalf("backdate last_checked_at: %v", err)
		}

		got, isNew, err := adapter.UpsertTerminal(t.Context(), newName, pageURL)
		if err != nil {
			t.Fatalf("UpsertTerminal() conflict unexpected error: %v", err)
		}
		if isNew {
			t.Error("UpsertTerminal() isNew = true, want false on page_url conflict")
		}
		if diff := cmp.Diff(orig, got); diff != "" {
			t.Errorf("UpsertTerminal() conflict result mismatch (-want +got):\n%s", diff)
		}

		var (
			storedName    string
			lastCheckedAt time.Time
		)
		err = pool.QueryRow(
			t.Context(),
			"SELECT name, last_checked_at FROM terminals WHERE id = $1;",
			orig.ID,
		).Scan(&storedName, &lastCheckedAt)
		if err != nil {
			t.Fatalf("query terminal after conflict: %v", err)
		}
		if storedName != origName {
			t.Errorf("stored name = %q, want preserved %q", storedName, origName)
		}
		if !lastCheckedAt.After(backdatedCheckedAt) {
			t.Errorf("last_checked_at = %v, want after %v", lastCheckedAt, backdatedCheckedAt)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".UpsertTerminal", codes.Unset)
	})
}

func TestPostgres_UpsertTerminalReview(t *testing.T) {
	t.Run("inserts and overwrites pending review in place", func(t *testing.T) {
		pool, recorder, adapter := newTestAdapter(t)
		term := seedTerminal(t, pool, "Dover AFB", "https://example.com/dover")

		initialCfg := terminal.ReviewCfg{
			TerminalID: term.ID,
			Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
			Payload:    terminal.ReviewPayload{ProposedName: strPtr("Dover AFB")},
		}
		if err := newSeedAdapter(pool).UpsertTerminalReview(t.Context(), initialCfg); err != nil {
			t.Fatalf("seed initial review: %v", err)
		}

		updatedCfg := terminal.ReviewCfg{
			TerminalID: term.ID,
			Reason:     dbgen.TerminalReviewReasonNAMECHANGE,
			Payload: terminal.ReviewPayload{
				CurrentName:  strPtr("Dover AFB"),
				ProposedName: strPtr("Dover Air Force Base"),
			},
		}
		if err := adapter.UpsertTerminalReview(t.Context(), updatedCfg); err != nil {
			t.Fatalf("UpsertTerminalReview() overwrite unexpected error: %v", err)
		}

		var (
			count           int
			reason          dbgen.TerminalReviewReason
			proposedChanges []byte
			status          dbgen.ReviewStatus
		)
		if err := pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM terminal_reviews WHERE terminal_id = $1;", term.ID).Scan(&count); err != nil {
			t.Fatalf("count terminal reviews: %v", err)
		}
		if count != 1 {
			t.Fatalf("terminal_reviews row count = %d, want 1", count)
		}

		err := pool.QueryRow(
			t.Context(),
			"SELECT reason, proposed_changes, status FROM terminal_reviews WHERE terminal_id = $1;",
			term.ID,
		).Scan(&reason, &proposedChanges, &status)
		if err != nil {
			t.Fatalf("query overwritten review: %v", err)
		}
		if reason != dbgen.TerminalReviewReasonNAMECHANGE {
			t.Errorf("reason = %q, want %q", reason, dbgen.TerminalReviewReasonNAMECHANGE)
		}
		if status != dbgen.ReviewStatusPENDING {
			t.Errorf("status = %q, want %q", status, dbgen.ReviewStatusPENDING)
		}

		var gotPayload terminal.ReviewPayload
		if err = json.Unmarshal(proposedChanges, &gotPayload); err != nil {
			t.Fatalf("unmarshal proposed_changes: %v", err)
		}
		if diff := cmp.Diff(updatedCfg.Payload, gotPayload); diff != "" {
			t.Errorf("proposed_changes payload mismatch (-want +got):\n%s", diff)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".UpsertTerminalReview", codes.Unset)
	})

	t.Run("allows new pending review after prior review is resolved", func(t *testing.T) {
		pool, recorder, adapter := newTestAdapter(t)
		term := seedTerminal(t, pool, "Ramstein AB", "https://example.com/ramstein")

		seedCfg := terminal.ReviewCfg{
			TerminalID: term.ID,
			Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
			Payload:    terminal.ReviewPayload{ProposedName: strPtr("Ramstein AB")},
		}
		if err := newSeedAdapter(pool).UpsertTerminalReview(t.Context(), seedCfg); err != nil {
			t.Fatalf("seed initial review: %v", err)
		}
		if _, err := pool.Exec(t.Context(), "UPDATE terminal_reviews SET status = 'APPROVED' WHERE terminal_id = $1;", term.ID); err != nil {
			t.Fatalf("approve initial review: %v", err)
		}

		nextCfg := terminal.ReviewCfg{
			TerminalID: term.ID,
			Reason:     dbgen.TerminalReviewReasonNAMECHANGE,
			Payload: terminal.ReviewPayload{
				CurrentName:  strPtr("Ramstein AB"),
				ProposedName: strPtr("Ramstein Air Base"),
			},
		}
		if err := adapter.UpsertTerminalReview(t.Context(), nextCfg); err != nil {
			t.Fatalf("UpsertTerminalReview() unexpected error: %v", err)
		}

		var approvedCount, pendingCount int
		err := pool.QueryRow(
			t.Context(),
			`SELECT
				COUNT(*) FILTER (WHERE status = 'APPROVED'),
				COUNT(*) FILTER (WHERE status = 'PENDING')
			 FROM terminal_reviews
			 WHERE terminal_id = $1;`,
			term.ID,
		).Scan(&approvedCount, &pendingCount)
		if err != nil {
			t.Fatalf("count reviews by status: %v", err)
		}
		if approvedCount != 1 || pendingCount != 1 {
			t.Errorf("review counts = (approved:%d, pending:%d), want (1, 1)", approvedCount, pendingCount)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".UpsertTerminalReview", codes.Unset)
	})

	t.Run("unknown terminal returns error", func(t *testing.T) {
		_, recorder, adapter := newTestAdapter(t)

		err := adapter.UpsertTerminalReview(t.Context(), terminal.ReviewCfg{
			TerminalID: 999999,
			Reason:     dbgen.TerminalReviewReasonNEWTERMINAL,
			Payload:    terminal.ReviewPayload{ProposedName: strPtr("Unknown")},
		})
		if err == nil {
			t.Fatal("UpsertTerminalReview() expected error for unknown terminal, got nil")
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".UpsertTerminalReview", codes.Error)
	})
}

func TestPostgres_InsertDocumentIfNew_Success(t *testing.T) {
	tests := []struct {
		name       string
		docFormat  terminal.DocumentFormat
		wantFormat dbgen.DocumentFormat
		hash       string
	}{
		{
			name:       "pdf",
			docFormat:  terminal.DocumentFormatPdf,
			wantFormat: dbgen.DocumentFormatPdf,
			hash:       testHash("a"),
		},
		{
			name:       "pptx",
			docFormat:  terminal.DocumentFormatPptx,
			wantFormat: dbgen.DocumentFormatPptx,
			hash:       testHash("b"),
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool, recorder, adapter := newTestAdapter(t)
			term := seedTerminal(t, pool, "McGuire AFB", "https://example.com/mcguire")

			docID, discoveredAt, err := adapter.InsertDocumentIfNew(
				t.Context(),
				term.ID,
				terminal.DocumentTypeSchedule72h,
				tc.docFormat,
				"https://example.com/schedules/72h."+tc.name,
				tc.hash,
			)
			if err != nil {
				t.Fatalf("InsertDocumentIfNew() unexpected error: %v", err)
			}
			if docID <= 0 {
				t.Errorf("InsertDocumentIfNew() docID = %d, want > 0", docID)
			}
			if discoveredAt.IsZero() {
				t.Error("InsertDocumentIfNew() discoveredAt is zero, want non-zero timestamp")
			}

			var (
				storedFormat  dbgen.DocumentFormat
				storedHash    string
				storedArchive *string
				storedStatus  dbgen.DocumentStatus
			)
			err = pool.QueryRow(
				t.Context(),
				"SELECT format, hash, archive_url, status FROM terminal_documents WHERE id = $1;",
				docID,
			).Scan(&storedFormat, &storedHash, &storedArchive, &storedStatus)
			if err != nil {
				t.Fatalf("query inserted document: %v", err)
			}
			if storedFormat != tc.wantFormat {
				t.Errorf("format = %q, want %q", storedFormat, tc.wantFormat)
			}
			if storedHash != tc.hash {
				t.Errorf("hash = %q, want %q", storedHash, tc.hash)
			}
			if storedArchive != nil {
				t.Errorf("archive_url = %q, want nil for pending document", *storedArchive)
			}
			if storedStatus != dbgen.DocumentStatusPENDING {
				t.Errorf("status = %q, want %q", storedStatus, dbgen.DocumentStatusPENDING)
			}

			assertSpan(t, recorder, store.PostgresAdapterName+".InsertDocumentIfNew", codes.Unset)
		})
	}
}

func TestPostgres_InsertDocumentIfNew_DuplicateHash(t *testing.T) {
	pool, recorder, adapter := newTestAdapter(t)
	term := seedTerminal(t, pool, "McGuire AFB", "https://example.com/mcguire")

	hash := testHash("c")
	seedDocument(t, pool, term.ID, terminal.DocumentFormatPdf, "https://example.com/original.pdf", hash)

	docID, discoveredAt, err := adapter.InsertDocumentIfNew(
		t.Context(),
		term.ID,
		terminal.DocumentTypeSchedule72h,
		terminal.DocumentFormatPdf,
		"https://example.com/different-url.pdf",
		hash,
	)
	if !errors.Is(err, store.ErrDocumentExists) {
		t.Fatalf("InsertDocumentIfNew() error = %v, want %v", err, store.ErrDocumentExists)
	}
	if docID != 0 || !discoveredAt.IsZero() {
		t.Errorf("InsertDocumentIfNew() = (%d, %v), want (0, zero)", docID, discoveredAt)
	}

	// Expected deduplication must not mark the trace span as errored.
	assertSpan(t, recorder, store.PostgresAdapterName+".InsertDocumentIfNew", codes.Unset)
}

func TestPostgres_InsertDocumentIfNew_Errors(t *testing.T) {
	tests := []struct {
		name           string
		docType        terminal.DocumentType
		docFormat      terminal.DocumentFormat
		useMissingTerm bool
	}{
		{
			name:      "invalid document type",
			docType:   terminal.DocumentType("unknown_schedule"),
			docFormat: terminal.DocumentFormatPdf,
		},
		{
			name:      "invalid document format",
			docType:   terminal.DocumentTypeSchedule72h,
			docFormat: terminal.DocumentFormat("docx"),
		},
		{
			name:           "unknown terminal returns non-duplicate error",
			docType:        terminal.DocumentTypeSchedule72h,
			docFormat:      terminal.DocumentFormatPdf,
			useMissingTerm: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pool, recorder, adapter := newTestAdapter(t)

			var terminalID int32 = 999999
			if !tc.useMissingTerm {
				term := seedTerminal(t, pool, "Charleston AFB", "https://example.com/charleston")
				terminalID = term.ID
			}

			_, _, err := adapter.InsertDocumentIfNew(
				t.Context(),
				terminalID,
				tc.docType,
				tc.docFormat,
				"https://example.com/doc.pdf",
				testHash("d"),
			)
			if err == nil {
				t.Fatal("InsertDocumentIfNew() expected error, got nil")
			}
			if errors.Is(err, store.ErrDocumentExists) {
				t.Errorf("InsertDocumentIfNew() error = %v, must not be ErrDocumentExists", err)
			}

			assertSpan(t, recorder, store.PostgresAdapterName+".InsertDocumentIfNew", codes.Error)
		})
	}
}

func TestPostgres_SetDocumentReady(t *testing.T) {
	t.Run("transitions pending document to ready", func(t *testing.T) {
		pool, recorder, adapter := newTestAdapter(t)
		term := seedTerminal(t, pool, "BWI Terminal", "https://example.com/bwi")
		docID := seedDocument(t, pool, term.ID, terminal.DocumentFormatPdf, "https://example.com/72h.pdf", testHash("e"))

		const archiveURL = "https://archive.example.com/schedule_72h-bwi.pdf"
		if err := adapter.SetDocumentReady(t.Context(), docID, archiveURL); err != nil {
			t.Fatalf("SetDocumentReady(%d, %q) unexpected error: %v", docID, archiveURL, err)
		}

		var (
			status     dbgen.DocumentStatus
			gotArchive *string
		)
		err := pool.QueryRow(
			t.Context(),
			"SELECT status, archive_url FROM terminal_documents WHERE id = $1;",
			docID,
		).Scan(&status, &gotArchive)
		if err != nil {
			t.Fatalf("query document after SetDocumentReady: %v", err)
		}
		if status != dbgen.DocumentStatusREADY {
			t.Errorf("status = %q, want %q", status, dbgen.DocumentStatusREADY)
		}
		if gotArchive == nil || *gotArchive != archiveURL {
			t.Errorf("archive_url = %v, want %q", gotArchive, archiveURL)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".SetDocumentReady", codes.Unset)
	})

	t.Run("does not overwrite already ready document", func(t *testing.T) {
		pool, recorder, adapter := newTestAdapter(t)
		term := seedTerminal(t, pool, "BWI Terminal", "https://example.com/bwi")
		docID := seedDocument(t, pool, term.ID, terminal.DocumentFormatPdf, "https://example.com/72h.pdf", testHash("f"))

		const firstArchiveURL = "https://archive.example.com/first.pdf"
		if err := newSeedAdapter(pool).SetDocumentReady(t.Context(), docID, firstArchiveURL); err != nil {
			t.Fatalf("seed ready document: %v", err)
		}

		if err := adapter.SetDocumentReady(t.Context(), docID, "https://archive.example.com/overwrite.pdf"); err != nil {
			t.Fatalf("SetDocumentReady() unexpected error: %v", err)
		}

		var gotArchive *string
		if err := pool.QueryRow(t.Context(), "SELECT archive_url FROM terminal_documents WHERE id = $1;", docID).Scan(&gotArchive); err != nil {
			t.Fatalf("query document archive_url: %v", err)
		}
		if gotArchive == nil || *gotArchive != firstArchiveURL {
			t.Errorf("archive_url = %v, want preserved %q", gotArchive, firstArchiveURL)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".SetDocumentReady", codes.Unset)
	})

	t.Run("missing document id is a no-op", func(t *testing.T) {
		_, recorder, adapter := newTestAdapter(t)

		if err := adapter.SetDocumentReady(t.Context(), 999999, "https://archive.example.com/missing.pdf"); err != nil {
			t.Fatalf("SetDocumentReady() unexpected error: %v", err)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".SetDocumentReady", codes.Unset)
	})
}

func TestPostgres_GetReadyDocuments(t *testing.T) {
	pool, recorder, adapter := newTestAdapter(t)
	termA := seedTerminal(t, pool, "Ramstein AB", "https://example.com/ramstein")
	termB := seedTerminal(t, pool, "McGuire AFB", "https://example.com/mcguire")

	seed := newSeedAdapter(pool)

	// Excluded: PENDING PDF, READY PPTX, and already EXTRACTED PDF.
	seedDocument(t, pool, termA.ID, terminal.DocumentFormatPdf, "https://example.com/pending.pdf", testHash("1"))

	pptxID := seedDocument(t, pool, termA.ID, terminal.DocumentFormatPptx, "https://example.com/ready.pptx", testHash("2"))
	if err := seed.SetDocumentReady(t.Context(), pptxID, "https://archive.example.com/ready.pptx"); err != nil {
		t.Fatalf("mark pptx ready: %v", err)
	}

	extractedID := seedDocument(t, pool, termA.ID, terminal.DocumentFormatPdf, "https://example.com/extracted.pdf", testHash("5"))
	if err := seed.SetDocumentReady(t.Context(), extractedID, "https://archive.example.com/extracted.pdf"); err != nil {
		t.Fatalf("mark extracted candidate ready: %v", err)
	}
	if err := seed.SaveRawFlights(t.Context(), extractedID, nil); err != nil {
		t.Fatalf("mark document extracted: %v", err)
	}

	// Included: two READY PDFs (backdate second to verify oldest-first ordering).
	newerID := seedDocument(t, pool, termA.ID, terminal.DocumentFormatPdf, "https://example.com/newer.pdf", testHash("3"))
	const newerArchive = "https://archive.example.com/newer.pdf"
	if err := seed.SetDocumentReady(t.Context(), newerID, newerArchive); err != nil {
		t.Fatalf("mark newer doc ready: %v", err)
	}

	olderID := seedDocument(t, pool, termB.ID, terminal.DocumentFormatPdf, "https://example.com/older.pdf", testHash("4"))
	const olderArchive = "https://archive.example.com/older.pdf"
	if err := seed.SetDocumentReady(t.Context(), olderID, olderArchive); err != nil {
		t.Fatalf("mark older doc ready: %v", err)
	}
	if _, err := pool.Exec(t.Context(), "UPDATE terminal_documents SET discovered_at = NOW() - INTERVAL '1 hour' WHERE id = $1;", olderID); err != nil {
		t.Fatalf("backdate older document: %v", err)
	}

	got, err := adapter.GetReadyDocuments(t.Context())
	if err != nil {
		t.Fatalf("GetReadyDocuments() unexpected error: %v", err)
	}

	want := []terminal.DocumentWithTerminal{
		{
			Document: terminal.Document{
				ID:         olderID,
				TerminalID: termB.ID,
				Type:       terminal.DocumentTypeSchedule72h,
				Format:     terminal.DocumentFormatPdf,
				SourceURL:  "https://example.com/older.pdf",
				Hash:       testHash("4"),
				ArchiveURL: olderArchive,
				Status:     terminal.DocumentStatusReady,
			},
			Terminal: termB,
		},
		{
			Document: terminal.Document{
				ID:         newerID,
				TerminalID: termA.ID,
				Type:       terminal.DocumentTypeSchedule72h,
				Format:     terminal.DocumentFormatPdf,
				SourceURL:  "https://example.com/newer.pdf",
				Hash:       testHash("3"),
				ArchiveURL: newerArchive,
				Status:     terminal.DocumentStatusReady,
			},
			Terminal: termA,
		},
	}

	if diff := cmp.Diff(want, got, cmpopts.IgnoreFields(terminal.Document{}, "DiscoveredAt")); diff != "" {
		t.Errorf("GetReadyDocuments() mismatch (-want +got):\n%s", diff)
	}
	assertSpan(t, recorder, store.PostgresAdapterName+".GetReadyDocuments", codes.Unset)
}

func TestPostgres_SaveRawFlights(t *testing.T) {
	t.Run("persists raw flights and transitions document to extracted", func(t *testing.T) {
		pool, recorder, adapter := newTestAdapter(t)
		term := seedTerminal(t, pool, "Travis AFB", "https://example.com/travis")
		docID := seedDocument(t, pool, term.ID, terminal.DocumentFormatPdf, "https://example.com/travis-72h.pdf", testHash("6"))
		if err := newSeedAdapter(pool).SetDocumentReady(t.Context(), docID, "https://archive.example.com/travis-72h.pdf"); err != nil {
			t.Fatalf("seed ready document: %v", err)
		}

		inputFlights := []terminal.RawFlight{
			{
				Date:         strPtr("26 DEC 2026"),
				RollCall:     strPtr("0630L"),
				Destinations: []string{"HICKAM AFB, HI", "YOKOTA AB, JP"},
				Seats:        strPtr("45T"),
				Remarks:      []string{"**PATRIOT EXPRESS**"},
			},
			{
				Date:         strPtr("27 DEC 2026"),
				RollCall:     nil,
				Destinations: []string{"JB ELMENDORF-RICHARDSON, AK"},
				Seats:        strPtr("0F"),
				Remarks:      nil,
			},
		}

		if err := adapter.SaveRawFlights(t.Context(), docID, inputFlights); err != nil {
			t.Fatalf("SaveRawFlights() unexpected error: %v", err)
		}

		var status dbgen.DocumentStatus
		if err := pool.QueryRow(t.Context(), "SELECT status FROM terminal_documents WHERE id = $1;", docID).Scan(&status); err != nil {
			t.Fatalf("query document status: %v", err)
		}
		if status != dbgen.DocumentStatusEXTRACTED {
			t.Errorf("document status = %q, want %q", status, dbgen.DocumentStatusEXTRACTED)
		}

		rows, err := pool.Query(
			t.Context(),
			"SELECT document_id, date, roll_call, destinations, seats, remarks FROM raw_flights WHERE document_id = $1 ORDER BY id ASC;",
			docID,
		)
		if err != nil {
			t.Fatalf("query raw_flights: %v", err)
		}
		defer rows.Close()

		var gotFlights []terminal.RawFlight
		for rows.Next() {
			var (
				gotDocID int32
				f        terminal.RawFlight
			)
			if err := rows.Scan(&gotDocID, &f.Date, &f.RollCall, &f.Destinations, &f.Seats, &f.Remarks); err != nil {
				t.Fatalf("scan raw_flight: %v", err)
			}
			if gotDocID != docID {
				t.Errorf("raw_flight document_id = %d, want %d", gotDocID, docID)
			}
			gotFlights = append(gotFlights, f)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("iterate raw_flights: %v", err)
		}

		if diff := cmp.Diff(inputFlights, gotFlights); diff != "" {
			t.Errorf("stored raw_flights mismatch (-want +got):\n%s", diff)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".SaveRawFlights", codes.Unset)
	})

	t.Run("marks document extracted when zero flights are extracted", func(t *testing.T) {
		pool, recorder, adapter := newTestAdapter(t)
		term := seedTerminal(t, pool, "Altus AFB", "https://example.com/altus")
		docID := seedDocument(t, pool, term.ID, terminal.DocumentFormatPdf, "https://example.com/empty.pdf", testHash("7"))
		if err := newSeedAdapter(pool).SetDocumentReady(t.Context(), docID, "https://archive.example.com/empty.pdf"); err != nil {
			t.Fatalf("seed ready document: %v", err)
		}

		if err := adapter.SaveRawFlights(t.Context(), docID, []terminal.RawFlight{}); err != nil {
			t.Fatalf("SaveRawFlights() unexpected error: %v", err)
		}

		var (
			status      dbgen.DocumentStatus
			flightCount int
		)
		if err := pool.QueryRow(t.Context(), "SELECT status FROM terminal_documents WHERE id = $1;", docID).Scan(&status); err != nil {
			t.Fatalf("query document status: %v", err)
		}
		if err := pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM raw_flights WHERE document_id = $1;", docID).Scan(&flightCount); err != nil {
			t.Fatalf("count raw_flights: %v", err)
		}

		if status != dbgen.DocumentStatusEXTRACTED {
			t.Errorf("document status = %q, want %q", status, dbgen.DocumentStatusEXTRACTED)
		}
		if flightCount != 0 {
			t.Errorf("raw_flights count = %d, want 0", flightCount)
		}

		assertSpan(t, recorder, store.PostgresAdapterName+".SaveRawFlights", codes.Unset)
	})

	t.Run("returns ErrDocumentNotReady and inserts nothing for pending, extracted, or missing documents", func(t *testing.T) {
		pool, _, _ := newTestAdapter(t)
		term := seedTerminal(t, pool, "BWI Terminal", "https://example.com/bwi")

		pendingID := seedDocument(t, pool, term.ID, terminal.DocumentFormatPdf, "https://example.com/pending.pdf", testHash("8"))
		extractedID := seedDocument(t, pool, term.ID, terminal.DocumentFormatPdf, "https://example.com/extracted.pdf", testHash("9"))
		if err := newSeedAdapter(pool).SetDocumentReady(t.Context(), extractedID, "https://archive.example.com/extracted.pdf"); err != nil {
			t.Fatalf("seed ready document: %v", err)
		}
		if err := newSeedAdapter(pool).SaveRawFlights(t.Context(), extractedID, nil); err != nil {
			t.Fatalf("seed extracted document: %v", err)
		}

		cases := []struct {
			name  string
			docID int32
		}{
			{name: "pending document", docID: pendingID},
			{name: "already extracted document", docID: extractedID},
			{name: "missing document", docID: 999999},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				recorder, tracer := telemetrytest.SetupTracer(t)
				adapter := store.NewPostgresAdapter(pool, tracer)

				err := adapter.SaveRawFlights(t.Context(), tc.docID, []terminal.RawFlight{
					{Destinations: []string{"DOVER AFB, DE"}},
				})
				if !errors.Is(err, store.ErrDocumentNotReady) {
					t.Errorf("SaveRawFlights(%d) error = %v, want %v", tc.docID, err, store.ErrDocumentNotReady)
				}

				var count int
				if err := pool.QueryRow(t.Context(), "SELECT COUNT(*) FROM raw_flights WHERE document_id = $1;", tc.docID).Scan(&count); err != nil {
					t.Fatalf("count raw_flights: %v", err)
				}
				if count != 0 {
					t.Errorf("raw_flights count for doc %d = %d, want 0", tc.docID, count)
				}

				assertSpan(t, recorder, store.PostgresAdapterName+".SaveRawFlights", codes.Error)
			})
		}
	})
}
