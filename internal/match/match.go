package match

import (
	"slices"
	"strings"
)

// Returns whether a string contains any of the targets case insenstive
func Any(input string, targets []string) bool {
	if input == "" || len(targets) == 0 {
		return false
	}

	normalized := strings.ToLower(input)

	return slices.ContainsFunc(targets, func(target string) bool {
		return strings.Contains(normalized, strings.ToLower(target))
	})
}

func AnySuffix(input string, targets []string) bool {
	if input == "" || len(targets) == 0 {
		return false
	}

	normalized := strings.ToLower(input)

	return slices.ContainsFunc(targets, func(target string) bool {
		return strings.HasSuffix(normalized, strings.ToLower(target))
	})
}

func DelimitedToken(identifier, targetToken, delimiter string) bool {
	tokens := strings.Split(identifier, delimiter)
	for _, token := range tokens {
		if token == targetToken {
			return true
		}
	}

	return false
}
