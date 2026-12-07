// Package htmlnode provides helpers for inspecting HTML nodes.
package htmlnode

import "golang.org/x/net/html"

// Attr returns the value of the first attribute matching key, or an empty string if none is found.
func Attr(attrs []html.Attribute, key string) string {
	for _, a := range attrs {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
