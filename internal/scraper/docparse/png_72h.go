package docparse

import (
	"bytes"
	"fmt"
	"io"
	"net/url"
	"regexp"

	"golang.org/x/net/html"

	"github.com/alexchristy/SpaceATracker/internal/htmlnode"
)

var png72hRegex = regexp.MustCompile(`.*72h.*\.png`)

type png72h struct {
	signature *regexp.Regexp
}

// NewPng72h returns a Strategy that locates 72-hour schedule links wrapped around an image whose
// src matches a 72-hour PNG filename pattern.
func NewPng72h() Strategy {
	return &png72h{
		signature: png72hRegex,
	}
}

func (s *png72h) Name() string {
	return "png_72h"
}

func (s *png72h) Match(data []byte) bool {
	return s.signature.Match(data)
}

func (s *png72h) Parse(data []byte) ([]*url.URL, error) {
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
				src := []byte(htmlnode.Attr(t.Attr, "src"))
				if s.signature.Match(src) {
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
