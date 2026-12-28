package client

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/genai"
	gaos_interactions "google.golang.org/genai/interactions/models/interactions"
	"google.golang.org/genai/interactions/models/operations"

	"github.com/alexchristy/SpaceATracker/internal/terminal"
)

// GeminiClientName is the canonical name of the Gemini API client for logging and telemetry spans.
const GeminiClientName = "gemini"

const (
	flightExtractModel           = gaos_interactions.Model("models/gemini-3.5-flash-lite")
	flightExtractThinkingLevel   = gaos_interactions.ThinkingLevelMinimal
	flightExtractMediaResolution = gaos_interactions.MediaResolutionMedium
	flightExtractMaxOutputTokens = 65536
	flightExtractUserPrompt      = "Extract all scheduled departure rows from this Space-A schedule PDF."
	flightExtractSystemPrompt    = `You are a verbatim extractor for US military Space-A scheduled departure tables. Extract ONLY scheduled departure rows from the provided PDF.

### Scope & Filtering
- Include every populated flight row in a scheduled departures table, including closed or non-bookable rows (e.g., ` + "`CLOSED`, `0F`, `0T`, `TBD`, `DUTY ONLY`" + `).
- Ignore non-departure pages: cover slides, maps, legal notices, country/travel requirement slides, terminal hours/announcements, **arrivals** tables (` + "`ARRIVALS`, `FROM:`, `PAX PICK-UP`" + `), and historical/past roll call summaries.
- Ignore non-flight table elements: empty template rows, banner/divider lines (e.g., ` + "`ROLL CALL TIME IS FOR SPACE A TRAVEL ONLY`, `******`" + `), slide footers/legends, and no-flight placeholders (` + "`NO SCHEDULED DEPARTURES`, `NO DEPARTURES`, `NO SCHEDULED MISSION DEPARTURE`" + `).
- If no scheduled departure rows exist anywhere in the PDF, return ` + "`{\"flights\": []}`" + `.

### Exhaustive Row-by-Row Scan
- On each departure slide, scan down the leftmost (` + "`ROLL CALL`" + `) column one row at a time from top to bottom, verifying every populated row is captured before moving to the next page.
- Emit exactly one object per populated table row in page and top-to-bottom order.
- Never skip, deduplicate, or merge separate rows—even when consecutive rows repeat the exact same destination, ` + "`roll_call`" + `, or ` + "`seats`" + `.

### Separating Destinations vs. Row Remarks
- ` + "`destinations`" + `: Place ONLY actual destination/stop locations here—never flight types, instructions, warnings, or comments.
  - Multi-stop cell: When one row lists multiple distinct destination stops on separate lines, put each stop as its own ordered string in ` + "`destinations`" + `.
  - Line-wrap guard: When a single destination wraps across lines due to column width, join it with a single space into one string.
  - Keep short inline parentheticals on the same line as a specific stop (e.g., ` + "`(PASSPORT REQ)`" + `) attached to that stop so stop-level attribution is preserved.
- ` + "`remarks`" + `: Array of flight/row-scoped comments in top-to-bottom order, sourced ONLY from inside that flight's table row:
  - Standalone comment/note lines embedded inside the Destination cell (e.g., flight types like ` + "`**PATRIOT EXPRESS**`/`**ORGANIC FLIGHT**`" + `, check-in/baggage rules, dress codes, eligibility restrictions, slide references). Join wrapped lines of a single remark into one string.
  - Non-empty, non-dash entries from a ` + "`REMARKS`/`NOTES`" + ` (or equivalent row-specific) column.
  - Visual row status cues not in text (e.g., ` + "`\"STRIKETHROUGH\"`" + ` for struck-through text).
  - Never pull content from separate country-info/announcement slides (even if referenced by a row) or from slide footers/legends. Omit ` + "`remarks`" + ` when a row has none.

### Strict Verbatim Transcription (Zero Normalization)
- Transcribe strictly from the visible characters on the page—never autocorrect typos, expand abbreviations, or substitute formatting/delimiters from memory (keep exact asterisks, parentheses, punctuation, time suffixes like ` + "`14:55L`" + `, and misspelled codes as printed). Collapse accidental internal line breaks within a single item to one space.
- ` + "`date`" + `: Verbatim governing departure date from the slide header, or the row's date column if a table spans multiple days; ` + "`null`" + ` if absent.
- ` + "`roll_call` & `seats`" + `: Verbatim cell text; ` + "`null`" + ` only if blank or a dash placeholder (e.g., ` + "`-`, `--`, `-//-`" + `).`
)

var flightExtractSchema = map[string]any{
	"type": "object",
	"properties": map[string]any{
		"flights": map[string]any{
			"type":        "array",
			"description": "Scheduled departure rows in page and top-to-bottom order. Empty array if none.",
			"items": map[string]any{
				"type": "object",
				"properties": map[string]any{
					"date": map[string]any{
						"type":        []string{"string", "null"},
						"description": "Verbatim governing departure date from slide header or date column; null if missing.",
					},
					"roll_call": map[string]any{
						"type":        []string{"string", "null"},
						"description": "Verbatim roll call cell text; null if blank or dash placeholder.",
					},
					"destinations": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Ordered verbatim destination/stop names only (no comments or notices).",
					},
					"seats": map[string]any{
						"type":        []string{"string", "null"},
						"description": "Verbatim seats cell text; null if blank or dash placeholder.",
					},
					"remarks": map[string]any{
						"type":        "array",
						"items":       map[string]any{"type": "string"},
						"description": "Ordered verbatim row-scoped comments/remarks from the destination cell, remarks column, or visual cues. Omit when none.",
					},
				},
				"required":             []string{"date", "roll_call", "destinations", "seats"},
				"additionalProperties": false,
			},
		},
	},
	"required":             []string{"flights"},
	"additionalProperties": false,
}

// Sentinel errors returned by Gemini client validation and API handling.
var (
	ErrEmptyGeminiAPIKey = errors.New("gemini api key cannot be empty")
	ErrEmptyPDF          = errors.New("pdf payload cannot be empty")
	ErrEmptyGeminiOutput = errors.New("gemini returned an empty response")
)

type geminiClient struct {
	svc    *genai.Client
	tracer trace.Tracer
}

// NewGemini constructs a generic Gemini API client for all GenAI interactions.
func NewGemini(ctx context.Context, apiKey string, tracer trace.Tracer) (*geminiClient, error) {
	if apiKey == "" {
		return nil, ErrEmptyGeminiAPIKey
	}

	svc, err := genai.NewClient(ctx, &genai.ClientConfig{
		APIKey: apiKey,
	})
	if err != nil {
		return nil, fmt.Errorf("create gemini sdk client: %w", err)
	}

	return &geminiClient{
		svc:    svc,
		tracer: tracer,
	}, nil
}

// ExtractFlights extracts raw scheduled departure rows and call metadata from a Space-A schedule PDF.
func (c *geminiClient) ExtractFlights(ctx context.Context, pdf []byte) (result terminal.ExtractionResult, err error) {
	ctx, span := c.tracer.Start(ctx, GeminiClientName+".ExtractFlights")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	if len(pdf) == 0 {
		err = ErrEmptyPDF
		return terminal.ExtractionResult{}, err
	}

	span.SetAttributes(
		attribute.String("model", string(flightExtractModel)),
		attribute.String("media_resolution", string(flightExtractMediaResolution)),
		attribute.Int("pdf_bytes", len(pdf)),
	)

	encodedPDF := base64.StdEncoding.EncodeToString(pdf)
	input := gaos_interactions.NewInteractionsInput([]gaos_interactions.Content{
		gaos_interactions.NewContent(gaos_interactions.DocumentContent{
			Data:       &encodedPDF,
			MimeType:   gaos_interactions.DocumentContentMimeTypeApplicationPdf.ToPointer(),
			Resolution: flightExtractMediaResolution.ToPointer(),
		}),
		gaos_interactions.NewContent(gaos_interactions.TextContent{
			Text: flightExtractUserPrompt,
		}),
	})

	responseFormat := gaos_interactions.NewCreateModelInteractionResponseFormat(
		gaos_interactions.NewResponseFormat(gaos_interactions.TextResponseFormat{
			MimeType: gaos_interactions.TextResponseFormatMimeTypeApplicationJSON.ToPointer(),
			Schema:   flightExtractSchema,
		}),
	)

	sysPrompt := flightExtractSystemPrompt
	maxTokens := flightExtractMaxOutputTokens
	storeInteraction := false

	res, err := c.svc.Interactions.Create(ctx, operations.CreateInteractionRequest{
		Body: operations.NewCreateInteractionRequestBody(gaos_interactions.CreateModelInteraction{
			Model:             flightExtractModel,
			Input:             &input,
			SystemInstruction: &sysPrompt,
			GenerationConfig: &gaos_interactions.GenerationConfig{
				MaxOutputTokens: &maxTokens,
				ThinkingLevel:   flightExtractThinkingLevel.ToPointer(),
			},
			ResponseFormat: &responseFormat,
			Store:          &storeInteraction,
		}),
	})
	if err != nil {
		return terminal.ExtractionResult{}, fmt.Errorf("create gemini flight extraction interaction: %w", err)
	}

	interaction := res.GetInteraction()
	if interaction == nil {
		err = ErrEmptyGeminiOutput
		return terminal.ExtractionResult{}, err
	}

	var tokenUsage terminal.TokenUsage
	if usage := interaction.GetUsage(); usage != nil {
		if inTok := usage.GetTotalInputTokens(); inTok != nil {
			tokenUsage.PromptTokens = int64(*inTok)
			span.SetAttributes(attribute.Int("input_tokens", *inTok))
		}
		if outTok := usage.GetTotalOutputTokens(); outTok != nil {
			tokenUsage.ResponseTokens = int64(*outTok)
			span.SetAttributes(attribute.Int("output_tokens", *outTok))
		}
		if thoughtTok := usage.GetTotalThoughtTokens(); thoughtTok != nil {
			tokenUsage.ThoughtTokens = int64(*thoughtTok)
			span.SetAttributes(attribute.Int("thought_tokens", *thoughtTok))
		}
	}

	outputText := interaction.GetOutputText()
	if outputText == nil || *outputText == "" {
		err = ErrEmptyGeminiOutput
		return terminal.ExtractionResult{}, err
	}

	responseBytes := len(*outputText)
	span.SetAttributes(attribute.Int("response_bytes", responseBytes))

	var payload terminal.RawScheduleFlightExtraction
	if err = json.Unmarshal([]byte(*outputText), &payload); err != nil {
		return terminal.ExtractionResult{}, fmt.Errorf("unmarshal gemini flight extraction response: %w", err)
	}

	result = terminal.ExtractionResult{
		Flights:         payload.Flights,
		Model:           string(flightExtractModel),
		MediaResolution: string(flightExtractMediaResolution),
		ResponseBytes:   responseBytes,
		Usage:           tokenUsage,
	}

	span.SetAttributes(attribute.Int("extracted_flights", len(result.Flights)))

	return result, nil
}
