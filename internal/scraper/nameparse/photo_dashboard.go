package nameparse

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"golang.org/x/net/html"

	"github.com/alexchristy/SpaceATracker/internal/htmlnode"
)

const photoDashboardClass = "DNNModuleContent ModPhotoDashboardC"

type photoDashboard struct {
	signature []byte
}

// NewPhotoDashboard returns a Strategy that extracts the terminal name from the <h1> heading
// inside a DNN ModPhotoDashboardC container.
func NewPhotoDashboard() Strategy {
	return &photoDashboard{
		signature: []byte(`class="DNNModuleContent ModPhotoDashboardC">`),
	}
}

func (s *photoDashboard) Name() string {
	return "photo_dashboard"
}

func (s *photoDashboard) Match(data []byte) bool {
	return bytes.Contains(data, s.signature)
}

func (s *photoDashboard) Parse(data []byte) (val string, ok bool, err error) {
	var name strings.Builder
	var inDashboardDiv bool
	var inH1 bool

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

			if isDashboardDiv(t) {
				inDashboardDiv = true
			}

			if t.Data == "h1" {
				inH1 = true
			}

		case html.TextToken:
			if inDashboardDiv && inH1 {
				t := z.Token()
				name.WriteString(t.Data)
			}

		case html.EndTagToken:
			t := z.Token()

			// Return the first title we find
			if inDashboardDiv && inH1 && t.Data == "h1" {
				return strings.TrimSpace(name.String()), true, nil
			}
		}
	}
}

func isDashboardDiv(t html.Token) bool {
	if t.Data != "div" {
		return false
	}

	if htmlnode.Attr(t.Attr, "class") != photoDashboardClass {
		return false
	}

	return true
}
