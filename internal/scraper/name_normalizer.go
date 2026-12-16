package scraper

import (
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

var invariantTokens = map[string]string{
	"afb":  "AFB",
	"jb":   "JB",
	"nas":  "NAS",
	"ab":   "AB",
	"nsa":  "NSA",
	"raf":  "RAF",
	"ns":   "NS",
	"amc":  "AMC",
	"mcas": "MCAS",

	// Special names
	"macdill":   "MacDill",
	"mcconnell": "McConnell",
	"mcchord":   "McChord",
	"nc":        "NC", // North Carolina
}

// NormalizeTerminalName trims whitespace, normalizes casing and hyphenated tokens, and preserves
// military abbreviations, ordinals, and proper nouns. It returns an error if raw contains no words.
func NormalizeTerminalName(raw string) (string, error) {
	words := strings.Fields(raw)
	if len(words) == 0 {
		return "", fmt.Errorf("empty name")
	}

	for i, word := range words {
		words[i] = normalizeWord(word, invariantTokens)
	}

	return strings.Join(words, " "), nil
}

func normalizeWord(word string, invariants map[string]string) string {
	tokens := strings.Split(word, "-")
	caser := cases.Title(language.English)

	for i, token := range tokens {
		lower := strings.ToLower(token)

		if replacement, ok := invariants[lower]; ok {
			tokens[i] = replacement
			continue
		}

		if ordinal, ok := formatOrdinal(token); ok {
			tokens[i] = ordinal
			continue
		}

		tokens[i] = caser.String(lower)
	}

	return strings.Join(tokens, "-")
}

func formatOrdinal(token string) (string, bool) {
	idx := strings.IndexFunc(token, func(r rune) bool {
		return !unicode.IsDigit(r)
	})

	if idx <= 0 || idx >= len(token) {
		return "", false
	}

	digits := token[:idx]
	suffix := strings.ToLower(token[idx:])

	switch suffix {
	case "st", "nd", "rd", "th":
		return digits + suffix, true
	default:
		return "", false
	}
}
