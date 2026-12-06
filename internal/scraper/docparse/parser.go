package docparse

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

var ErrUnknownFormat = errors.New("unknown document format")

var ValidDocumentFormats []string = []string{
	"pdf",
	"pptx",
}

type Strategy interface {
	Name() string
	Match(data []byte) bool
	Parse(data []byte) ([]*url.URL, error)
}

type Parser struct {
	strategies     []Strategy
	successCounter metric.Int64Counter
}

func NewParser(meter metric.Meter) (*Parser, error) {
	counter, err := meter.Int64Counter(
		"document_parser_strategy_success_total",
		metric.WithDescription("Counts successful document parsing grouped by strategy name."),
	)
	if err != nil {
		return nil, fmt.Errorf("initializing document parser strategy success counter: %w", err)
	}

	return &Parser{
		successCounter: counter,
	}, nil
}

func (p *Parser) Register(s Strategy) {
	p.strategies = append(p.strategies, s)
}

func (p *Parser) Execute(ctx context.Context, data []byte) ([]*url.URL, error) {
	for _, s := range p.strategies {
		// Light weight check before attempting to parse
		if !s.Match(data) {
			continue
		}

		found, err := s.Parse(data)
		if err != nil {
			return nil, fmt.Errorf("document strategy %s failed: %w", s.Name(), err)
		}

		if len(found) < 1 {
			continue
		}

		p.successCounter.Add(ctx, 1, metric.WithAttributes(
			attribute.String("strategy.name", s.Name()),
		))

		return found, nil
	}
	return nil, ErrUnknownFormat
}
