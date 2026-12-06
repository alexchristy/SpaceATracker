// Package terminal contains all domain and business logic for Space-A terminals.
package terminal

import (
	"bytes"
	"errors"
	"fmt"
	"io"
)

type DocumentType string

const (
	DocumentTypeSchedule72h DocumentType = "schedule_72h"
)

type DocumentFormat string

var ErrUnknownFormat = errors.New("unknown document format")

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
