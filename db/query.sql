-- name: InsertTerminalURLsIfAbsent :batchexec
INSERT INTO discovered_terminals (url)
VALUES ($1)
ON CONFLICT (url) DO NOTHING;

-- name: GetTerminalURLs :many
SELECT url
FROM discovered_terminals;

-- name: UpsertTerminal :one
INSERT INTO terminals (name, page_url)
VALUES ($1, $2)
ON CONFLICT (page_url) DO UPDATE
SET last_checked_at = NOW()
RETURNING id, name AS current_name, (xmax = 0)::boolean AS is_new;

-- name: UpsertTerminalReview :exec
INSERT INTO terminal_reviews (terminal_id, reason, proposed_changes, status)
VALUES ($1, $2, $3, 'PENDING')
ON CONFLICT (terminal_id) WHERE status = 'PENDING'
DO UPDATE SET
	--- Explicitly overwriting old reviews so human reviews focus on latest update
	reason = EXCLUDED.reason,
	proposed_changes = EXCLUDED.proposed_changes,
	updated_at = NOW();

-- name: InsertDocumentIfAbsent :one
INSERT INTO terminal_documents (terminal_id, type, format, source_url, hash)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT (hash) DO NOTHING
RETURNING id, discovered_at;

-- name: SetDocumentReady :execrows
UPDATE terminal_documents
SET 
	archive_url = $2,
	status = 'READY'
WHERE id = $1 AND STATUS = 'PENDING';

-- name: GetReadyPDFDocuments :many
SELECT
	d.id,
	d.terminal_id,
	d.type,
	d.format,
	d.source_url,
	d.hash,
	d.archive_url,
	d.discovered_at,
	d.status,
	t.name AS terminal_name,
	t.page_url AS terminal_page_url
FROM terminal_documents d
JOIN terminals t ON t.id = d.terminal_id
WHERE d.status = 'READY'
	AND d.format = 'pdf'
	AND d.archive_url IS NOT NULL
ORDER BY d.discovered_at ASC, d.id ASC;

-- name: SetDocumentExtracted :execrows
UPDATE terminal_documents
SET status = 'EXTRACTED'
WHERE id = $1 AND status = 'READY';

-- name: InsertRawFlights :copyfrom
INSERT INTO raw_flights (document_id, date, roll_call, destinations, seats, remarks)
VALUES ($1, $2, $3, $4, $5, $6);
