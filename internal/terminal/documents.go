// Package terminal contains all domain and business logic for Space-A terminals.
package terminal

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"time"
)

// DocumentType identifies the category of a terminal schedule document.
type DocumentType string

// Supported terminal document types.
const (
	DocumentTypeSchedule72h DocumentType = "schedule_72h"
)

// DocumentStatus identifies the processing lifecycle state of a terminal document.
type DocumentStatus string

// Supported terminal document lifecycle statuses.
const (
	DocumentStatusPending   DocumentStatus = "PENDING"
	DocumentStatusReady     DocumentStatus = "READY"
	DocumentStatusExtracted DocumentStatus = "EXTRACTED"
)

// DocumentFormat identifies the file format of a scraped terminal document.
type DocumentFormat string

// Document represents a scraped terminal document record stored in the database.
type Document struct {
	ID           int32
	TerminalID   int32
	Type         DocumentType
	Format       DocumentFormat
	SourceURL    string
	Hash         string
	ArchiveURL   string
	DiscoveredAt time.Time
	Status       DocumentStatus
}

// DocumentWithTerminal pairs a stored terminal document with its owning terminal metadata.
type DocumentWithTerminal struct {
	Document Document
	Terminal Terminal
}

// ErrUnknownFormat is returned when a document does not match any supported format signature.
var ErrUnknownFormat = errors.New("unknown document format")

// Supported terminal document file formats.
const (
	DocumentFormatPdf  DocumentFormat = "pdf"
	DocumentFormatPptx DocumentFormat = "pptx"
)

type signature struct {
	format DocumentFormat
	magic  []byte
}

var signatures = []signature{
	{format: DocumentFormatPdf, magic: []byte("%PDF-")},
	{format: DocumentFormatPptx, magic: []byte{0x50, 0x4B, 0x03, 0x04}},
}

const maxSignatureLength = 8

// MatchDocFormat inspects the leading magic bytes of r and returns the matching DocumentFormat,
// or ErrUnknownFormat if none matches.
func MatchDocFormat(r io.Reader) (DocumentFormat, error) {
	var header [maxSignatureLength]byte

	n, err := io.ReadFull(r, header[:])
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", fmt.Errorf("read file signature: %w", err)
	}

	captured := header[:n]
	for _, sig := range signatures {
		if bytes.HasPrefix(captured, sig.magic) {
			return sig.format, nil
		}
	}

	// No match
	return "", ErrUnknownFormat
}
