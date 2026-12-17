package nameparse

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"golang.org/x/net/html"
)

type headTitle struct {
	signature []byte
}

// NewHeadTitle returns a Strategy that extracts the terminal name from the HTML document's
// <head><title> element.
func NewHeadTitle() Strategy {
	return &headTitle{
		signature: []byte(`<head id="Head">`),
	}
}

func (s *headTitle) Name() string {
	return "head_title"
}

func (s *headTitle) Match(data []byte) bool {
	return bytes.Contains(data, s.signature)
}

func (s *headTitle) Parse(data []byte) (val string, ok bool, err error) {
	var name strings.Builder
	var inHead bool
	var inTitle bool

	z := html.NewTokenizer(bytes.NewReader(data))

	for {
		tt := z.Next()

		switch tt {
		case html.ErrorToken:
			err := z.Err()
			if err == io.EOF {
				return "", false, nil
			}
			return "", false, fmt.Errorf("tokenizing stream: %w", err)

		case html.StartTagToken:
			t := z.Token()

			if t.Data == "head" {
				inHead = true
			}

			if t.Data == "title" {
				inTitle = true
			}

		case html.TextToken:
			if inHead && inTitle {
				t := z.Token()
				name.WriteString(t.Data)
			}

		case html.EndTagToken:
			t := z.Token()

			// Return the first title we find
			if inHead && inTitle && t.Data == "title" {
				return strings.TrimSpace(name.String()), true, nil
			}
		}
	}
}
