DROP INDEX IF EXISTS idx_terminal_documents_ready_pdf;
DROP INDEX IF EXISTS idx_raw_flights_document_id;
DROP TABLE IF EXISTS raw_flights;
ALTER TYPE document_status RENAME VALUE 'EXTRACTED' TO 'DELETE';
