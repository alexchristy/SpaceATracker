package terminal

// RawScheduleFlightExtraction represents the structured JSON payload returned by GenAI flight extraction.
type RawScheduleFlightExtraction struct {
	Flights []RawFlight `json:"flights"`
}

// RawFlight represents a single verbatim scheduled departure row extracted from a terminal document.
type RawFlight struct {
	Date         *string  `json:"date"`
	RollCall     *string  `json:"roll_call"`
	Destinations []string `json:"destinations"`
	Seats        *string  `json:"seats"`
	Remarks      []string `json:"remarks,omitempty"`
}

// TokenUsage records token counts reported by a GenAI extraction call.
type TokenUsage struct {
	PromptTokens   int64
	ResponseTokens int64
	ThoughtTokens  int64
}

// ExtractionResult holds extracted raw flights alongside GenAI execution metadata.
type ExtractionResult struct {
	Flights         []RawFlight
	Model           string
	MediaResolution string
	ResponseBytes   int
	Usage           TokenUsage
}
