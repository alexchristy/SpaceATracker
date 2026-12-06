CREATE TYPE document_type AS ENUM ('schedule_72h');
CREATE TYPE document_format AS ENUM ('pdf', 'pptx');
CREATE TYPE review_status AS ENUM ('PENDING', 'APPROVED', 'REJECTED');
CREATE TYPE terminal_review_reason AS ENUM ('NEW_TERMINAL', 'NAME_CHANGE');
CREATE TYPE document_status AS ENUM ('PENDING', 'READY', 'DELETE');

CREATE TABLE terminals (
	id INTEGER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	name TEXT NOT NULL,
	page_url TEXT UNIQUE NOT NULL,
	last_update_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	last_checked_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE terminal_reviews (
	id INTEGER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	terminal_id INTEGER NOT NULL REFERENCES terminals(id) ON DELETE CASCADE,
	reason terminal_review_reason NOT NULL,
	proposed_changes JSONB NOT NULL,
	status review_status NOT NULL DEFAULT 'PENDING',
	created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

--- Limit to a max of ONE pending review per terminal
CREATE UNIQUE INDEX idx_unique_pending_terminal_review
ON terminal_reviews (terminal_id)
WHERE status = 'PENDING';

CREATE TABLE terminal_documents (
	id INTEGER GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
	terminal_id INT NOT NULL REFERENCES terminals(id) ON DELETE CASCADE,
	type document_type NOT NULL,
	format document_format NOT NULL,
	source_url TEXT NOT NULL,
	hash CHAR(64) UNIQUE NOT NULL,

	--- Nullable because we need to check if a hash exists before uploading
	archive_url TEXT,

	discovered_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
	status document_status NOT NULL DEFAULT 'PENDING'
);
