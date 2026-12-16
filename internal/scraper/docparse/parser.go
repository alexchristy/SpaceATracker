// Package docparse extracts schedule document URLs from AMC terminal HTML pages using pluggable parsing strategies.
package docparse

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
)

// ErrUnknownFormat is returned when no registered strategy matches or extracts document URLs from the HTML payload.
var ErrUnknownFormat = errors.New("unknown document format")

// Strategy defines a single HTML parsing heuristic for locating terminal schedule document links.
type Strategy interface {
	Name() string
	Match(data []byte) bool
	Parse(data []byte) ([]*url.URL, error)
}

// Parser runs registered document parsing strategies in order and records success metrics.
type Parser struct {
	strategies     []Strategy
	successCounter metric.Int64Counter
}

// NewParser constructs a Parser instrumented with an OpenTelemetry success counter on meter.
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

// Register appends s to the ordered list of strategies attempted by Execute.
func (p *Parser) Register(s Strategy) {
	p.strategies = append(p.strategies, s)
}

// Execute evaluates registered strategies in order and returns the first non-empty set of document URLs,
// or ErrUnknownFormat if no strategy matches and extracts links.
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
