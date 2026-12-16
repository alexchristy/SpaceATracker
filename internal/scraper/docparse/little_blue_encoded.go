package docparse

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"strings"

	"golang.org/x/net/html"

	"github.com/alexchristy/SpaceATracker/internal/htmlnode"
)

const littleBlueEncodedJPG = `72-Hour%20schedule%20little%20Blue.jpg`

type littleBlueEncoded struct {
	signature []byte
}

// NewLittleBlueEncoded returns a Strategy that locates 72-hour schedule links wrapped around an
// image whose URL-encoded src ends with "72-Hour%20schedule%20little%20Blue.jpg".
func NewLittleBlueEncoded() Strategy {
	return &littleBlueEncoded{
		signature: []byte(littleBlueEncodedJPG),
	}
}

func (s *littleBlueEncoded) Name() string {
	return "little_blue_encoded"
}

func (s *littleBlueEncoded) Match(data []byte) bool {
	return bytes.Contains(data, s.signature)
}

func (s *littleBlueEncoded) Parse(data []byte) ([]*url.URL, error) {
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
				if strings.HasSuffix(htmlnode.Attr(t.Attr, "src"), littleBlueEncodedJPG) {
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
