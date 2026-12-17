package docparse

import (
	"bytes"
	"fmt"
	"io"
	"net/url"

	"golang.org/x/net/html"

	"github.com/alexchristy/SpaceATracker/internal/htmlnode"
)

const littleBlueShortAltSig = "72-Hour Schedule"

type littleBlueShortAlt struct {
	signature []byte
}

// NewLittleBlueShortAlt returns a Strategy that locates 72-hour schedule links wrapped around an
// image with the alt attribute "72-Hour Schedule".
func NewLittleBlueShortAlt() Strategy {
	return &littleBlueShortAlt{
		signature: []byte(`alt="72-Hour Schedule"`),
	}
}

func (s *littleBlueShortAlt) Name() string {
	return "little_blue_short_alt"
}

func (s *littleBlueShortAlt) Match(data []byte) bool {
	return bytes.Contains(data, s.signature)
}

func (s *littleBlueShortAlt) Parse(data []byte) ([]*url.URL, error) {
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
				if htmlnode.Attr(t.Attr, "alt") == littleBlueShortAltSig {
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
