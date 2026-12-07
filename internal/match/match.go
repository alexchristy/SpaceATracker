// Package match provides string matching helpers.
package match

import (
	"slices"
	"strings"
)

// Any reports whether input contains any of targets, matching case-insensitively.
func Any(input string, targets []string) bool {
	if input == "" || len(targets) == 0 {
		return false
	}

	normalized := strings.ToLower(input)

	return slices.ContainsFunc(targets, func(target string) bool {
		return strings.Contains(normalized, strings.ToLower(target))
	})
}

// AnySuffix reports whether input ends with any of targets, matching case-insensitively.
func AnySuffix(input string, targets []string) bool {
	if input == "" || len(targets) == 0 {
		return false
	}

	normalized := strings.ToLower(input)

	return slices.ContainsFunc(targets, func(target string) bool {
		return strings.HasSuffix(normalized, strings.ToLower(target))
	})
}

// DelimitedToken reports whether identifier contains targetToken as an exact token separated by delimiter.
func DelimitedToken(identifier, targetToken, delimiter string) bool {
	tokens := strings.Split(identifier, delimiter)
	for _, token := range tokens {
		if token == targetToken {
			return true
		}
	}

	return false
}
