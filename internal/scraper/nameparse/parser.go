// Package nameparse extracts Space-A terminal names from AMC terminal HTML pages using pluggable parsing strategies.
package nameparse

import (
	"context"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/alexchristy/SpaceATracker/internal/match"
)

// ErrUnknownFormat is returned when no registered strategy extracts a recognized terminal name from the HTML payload.
var ErrUnknownFormat = errors.New("unknown name format")

var terminalNameSuffixes = []string{
	"passenger terminal",
	"transportation function",
	"air terminal",
	"gateway",
	"air refueling wing",
	"air force base",
	"airlift wing",
	"air national guard",
}

// Strategy defines a single HTML parsing heuristic for extracting a raw terminal name.
type Strategy interface {
	Name() string
	Match(data []byte) bool
	Parse(data []byte) (val string, ok bool, err error)
}

// Parser runs registered terminal name parsing strategies in order and records success metrics.
type Parser struct {
	strategies     []Strategy
	successCounter metric.Int64Counter
}

// NewParser constructs a Parser instrumented with an OpenTelemetry success counter on meter.
func NewParser(meter metric.Meter) (*Parser, error) {
	counter, err := meter.Int64Counter(
		"name_parser_strategy_success_total",
		metric.WithDescription("Counts successful name parsing grouped by strategy name."),
	)
	if err != nil {
		return nil, fmt.Errorf("initializing name parser strategy success counter: %w", err)
	}

	return &Parser{
		successCounter: counter,
	}, nil
}

// Register appends s to the ordered list of strategies attempted by Execute.
func (p *Parser) Register(s Strategy) {
	p.strategies = append(p.strategies, s)
}

// Execute evaluates registered strategies in order and returns the first extracted name matching
// a recognized terminal suffix, or ErrUnknownFormat if none succeeds.
func (p *Parser) Execute(ctx context.Context, data []byte) (string, error) {
	for _, s := range p.strategies {
		// Light weight check before attempting to parse
		if !s.Match(data) {
			continue
		}

		name, ok, err := s.Parse(data)
		if err != nil {
			return "", fmt.Errorf("name strategy %s failed: %w", s.Name(), err)
		}
		if !ok {
			continue
		}

		// Quality check for preferred names
		if !match.AnySuffix(name, terminalNameSuffixes) {
			continue
		}

		p.successCounter.Add(ctx, 1, metric.WithAttributes(
			attribute.String("strategy.name", s.Name()),
		))

		return name, nil
	}
	return "", ErrUnknownFormat
}
