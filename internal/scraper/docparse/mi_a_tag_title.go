package docparse

import (
	"bytes"
	"fmt"
	"io"
	"net/url"

	"golang.org/x/net/html"

	"github.com/alexchristy/SpaceATracker/internal/htmlnode"
)

const aTagTitle = "72-Hour Schedule"

type miATagTitle struct {
	signature []byte
}

// NewMiATagTitle returns a Strategy that locates 72-hour schedule anchor elements whose title
// attribute equals "72-Hour Schedule".
func NewMiATagTitle() Strategy {
	return &miATagTitle{
		signature: []byte(`title="72-Hour Schedule"`),
	}
}

func (m *miATagTitle) Name() string {
	return "mi_a_tag_title"
}

func (m *miATagTitle) Match(data []byte) bool {
	return bytes.Contains(data, m.signature)
}

func (m *miATagTitle) Parse(data []byte) ([]*url.URL, error) {
	var schedules []*url.URL

	z := html.NewTokenizer(bytes.NewReader(data))

	for {
		tt := z.Next()

		switch tt {
		case html.ErrorToken:
			err := z.Err()
			if err == io.EOF {
				return schedules, nil
			}
			return nil, fmt.Errorf("tokenizing stream: %w", err)

		case html.StartTagToken, html.SelfClosingTagToken:
			t := z.Token()

			if t.Data == "a" && htmlnode.Attr(t.Attr, "title") == aTagTitle {
				// Ignore a tags with no href attribute
				href := htmlnode.Attr(t.Attr, "href")
				if href == "" {
					continue
				}

				// Ignore invalid href links
				parsedHref, err := url.Parse(href)
				if err != nil {
					continue
				}

				schedules = append(schedules, parsedHref)
			}

		}
	}
}
