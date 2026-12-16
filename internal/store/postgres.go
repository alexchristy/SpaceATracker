package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/alexchristy/SpaceATracker/internal/store/dbgen"
	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

// PostgresAdapterName is the canonical name used for logging and telemetry spans.
const PostgresAdapterName = "postgres"

// NewPostgresPool creates a connection pool for query execution.
func NewPostgresPool(ctx context.Context, connStr string) (*pgxpool.Pool, error) {
	pool, err := pgxpool.New(ctx, connStr)
	if err != nil {
		return nil, fmt.Errorf("database connection pool creation: %w", err)
	}

	return pool, nil
}

// PostgresAdapter orchestrates queries and interactions with the database layer.
type PostgresAdapter struct {
	db      *pgxpool.Pool
	queries *dbgen.Queries
	tracer  trace.Tracer
}

// NewPostgresAdapter constructs a postgres adapter with required dependencies.
func NewPostgresAdapter(pool *pgxpool.Pool, tracer trace.Tracer) *PostgresAdapter {
	return &PostgresAdapter{
		db:      pool,
		queries: dbgen.New(pool),
		tracer:  tracer,
	}
}

// SaveTerminalURLs stores discovered Space-A terminal URLs in the postgres database.
//
// URLs are stored in the `discovered_terminals` table.
func (p *PostgresAdapter) SaveTerminalURLs(ctx context.Context, terminalURLs []string) (err error) {
	// Start telemetry trace
	ctx, span := p.tracer.Start(ctx, PostgresAdapterName+".SaveTerminalURLs")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	batch := p.queries.InsertTerminalURLsIfAbsent(ctx, terminalURLs)
	defer func() {
		_ = batch.Close()
	}()

	var batchErr error
	batch.Exec(func(i int, err error) {
		if err != nil && batchErr == nil {
			batchErr = fmt.Errorf("upsert terminal '%q': %w", terminalURLs[i], err)
		}
	})

	if batchErr != nil {
		return fmt.Errorf("batch update terminal URLs: %w", batchErr)
	}

	if err := batch.Close(); err != nil {
		return fmt.Errorf("close batch flush: %w", err)
	}

	return nil
}

// GetTerminalURLs returns all discovered terminal URLs stored in the database.
func (p *PostgresAdapter) GetTerminalURLs(ctx context.Context) (urls []string, err error) {
	ctx, span := p.tracer.Start(ctx, PostgresAdapterName+".GetTerminalURLs")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	urls, err = p.queries.GetTerminalURLs(ctx)
	if err != nil {
		return nil, fmt.Errorf("get terminal urls: %w", err)
	}

	return urls, nil
}

// UpsertTerminal inserts a terminal or updates last_checked_at on a page_url conflict, preserving the existing name.
func (p *PostgresAdapter) UpsertTerminal(ctx context.Context, name, url string) (terminalResult terminal.Terminal, isNew bool, err error) {
	ctx, span := p.tracer.Start(ctx, PostgresAdapterName+".UpsertTerminal")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	result, err := p.queries.UpsertTerminal(
		ctx,
		dbgen.UpsertTerminalParams{
			Name:    name,
			PageUrl: url,
		},
	)
	if err != nil {
		return terminal.Terminal{}, false, fmt.Errorf("upsert terminal: %w", err)
	}

	return terminal.Terminal{
		ID:      result.ID,
		Name:    result.CurrentName,
		PageURL: url,
	}, result.IsNew, nil
}

// UpsertTerminalReview creates a pending terminal review or overwrites an existing pending review for the terminal.
func (p *PostgresAdapter) UpsertTerminalReview(ctx context.Context, cfg terminal.ReviewCfg) (err error) {
	ctx, span := p.tracer.Start(ctx, PostgresAdapterName+".UpsertTerminalReview")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	payloadBytes, err := json.Marshal(cfg.Payload)
	if err != nil {
		return fmt.Errorf("marshal terminal review: %w", err)
	}

	err = p.queries.UpsertTerminalReview(
		ctx,
		dbgen.UpsertTerminalReviewParams{
			TerminalID:      cfg.TerminalID,
			Reason:          cfg.Reason,
			ProposedChanges: payloadBytes,
		},
	)
	if err != nil {
		return fmt.Errorf("upsert terminal review: %w", err)
	}

	return nil
}

func mapDocTypeToDb(dt terminal.DocumentType) (dbgen.DocumentType, error) {
	switch dt {
	case terminal.DocumentTypeSchedule72h:
		return dbgen.DocumentTypeSchedule72h, nil
	default:
		return "", fmt.Errorf("unknown document type: %s", dt)
	}
}

func mapDocFormatToDb(df terminal.DocumentFormat) (dbgen.DocumentFormat, error) {
	switch df {
	case terminal.DocumentFormatPdf:
		return dbgen.DocumentFormatPdf, nil
	case terminal.DocumentFormatPptx:
		return dbgen.DocumentFormatPptx, nil
	default:
		return "", fmt.Errorf("unknown document format: %s", df)
	}
}

// InsertDocumentIfNew inserts a pending terminal document and returns its ID and discovery timestamp,
// or ErrDocumentExists if a document with the same hash already exists.
func (p *PostgresAdapter) InsertDocumentIfNew(ctx context.Context, terminalID int32, docType terminal.DocumentType, docFormat terminal.DocumentFormat, docURL, hash string) (docID int32, discoveredAt time.Time, err error) {
	ctx, span := p.tracer.Start(ctx, PostgresAdapterName+".InsertDocumentIfNew")
	defer func() {
		if err != nil && !errors.Is(err, ErrDocumentExists) {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	docTypeDb, err := mapDocTypeToDb(docType)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("convert document type: %w", err)
	}

	docFormatDb, err := mapDocFormatToDb(docFormat)
	if err != nil {
		return 0, time.Time{}, fmt.Errorf("convert document format: %w", err)
	}

	result, err := p.queries.InsertDocumentIfAbsent(
		ctx,
		dbgen.InsertDocumentIfAbsentParams{
			TerminalID: terminalID,
			Type:       docTypeDb,
			Format:     docFormatDb,
			SourceUrl:  docURL,
			Hash:       hash,
		},
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return 0, time.Time{}, ErrDocumentExists
		}

		return 0, time.Time{}, fmt.Errorf("insert document hash %s: %w", hash, err)
	}

	return result.ID, result.DiscoveredAt, nil
}

// SetDocumentReady marks a pending document as ready and records its archive URL.
// It is a no-op if the document does not exist or is not pending.
func (p *PostgresAdapter) SetDocumentReady(ctx context.Context, docID int32, archiveURL string) (err error) {
	ctx, span := p.tracer.Start(ctx, PostgresAdapterName+".SetDocumentReady")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	_, err = p.queries.SetDocumentReady(
		ctx,
		dbgen.SetDocumentReadyParams{
			ID:         docID,
			ArchiveUrl: &archiveURL,
		},
	)
	if err != nil {
		return fmt.Errorf("set document %d to ready status: %w", docID, err)
	}

	return nil
}
