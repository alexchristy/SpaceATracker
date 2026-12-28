ALTER TYPE document_status RENAME VALUE 'DELETE' TO 'EXTRACTED';

CREATE TABLE raw_flights (
	id BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	document_id INTEGER NOT NULL REFERENCES terminal_documents(id) ON DELETE CASCADE,
	date TEXT,
	roll_call TEXT,
	destinations TEXT[] NOT NULL,
	seats TEXT,
	remarks TEXT[],
	extracted_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_raw_flights_document_id
ON raw_flights (document_id);

CREATE INDEX idx_terminal_documents_ready_pdf
ON terminal_documents (discovered_at, id)
WHERE status = 'READY' AND format = 'pdf';
