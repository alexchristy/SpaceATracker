package docparse

import (
	"bytes"
	"fmt"
	"io"
	"net/url"

	"golang.org/x/net/html"

	"github.com/alexchristy/SpaceATracker/internal/htmlnode"
)

const littleBlueJPG = "72-Hour schedule little Blue.jpg"

type littleBlue struct {
	signature []byte
}

// NewLittleBlue returns a Strategy that locates 72-hour schedule links wrapped around the
// "72-Hour schedule little Blue.jpg" image alt text.
func NewLittleBlue() Strategy {
	return &littleBlue{
		signature: []byte(`alt="72-Hour schedule little Blue.jpg"`),
	}
}

func (s *littleBlue) Name() string {
	return "little_blue"
}

func (s *littleBlue) Match(data []byte) bool {
	return bytes.Contains(data, s.signature)
}

func (s *littleBlue) Parse(data []byte) ([]*url.URL, error) {
	var schedules []*url.URL
	var activeParentTarget *url.URL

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

			// Identify parent and cache it's href URL
			if t.Data == "a" {
				// Ignore a tags with no href attribute
				parentHref := htmlnode.Attr(t.Attr, "href")
				if parentHref == "" {
					continue
				}

				// Ignore invalid href links
				parsedHref, err := url.Parse(parentHref)
				if err != nil {
					continue
				}

				activeParentTarget = parsedHref
			}

			// Identify child, check if it is a img tag with little blue JPG
			if t.Data == "img" && activeParentTarget != nil {
				if htmlnode.Attr(t.Attr, "alt") == littleBlueJPG {
					schedules = append(schedules, activeParentTarget)
				}
			}

		case html.EndTagToken:
			t := z.Token()

			if t.Data == "a" {
				activeParentTarget = nil
			}
		}
	}
}
