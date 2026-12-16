package nameparse

import (
	"bytes"
	"fmt"
	"io"
	"strings"

	"golang.org/x/net/html"

	"github.com/alexchristy/SpaceATracker/internal/htmlnode"
)

type siteTitle struct {
	signature []byte
}

// NewSiteTitle returns a Strategy that extracts the terminal name from a <span class="site-title">
// element nested inside an anchor link.
func NewSiteTitle() Strategy {
	return &siteTitle{
		signature: []byte(`<span class="site-title">`),
	}
}

func (s *siteTitle) Name() string {
	return "site_title"
}

func (s *siteTitle) Match(data []byte) bool {
	return bytes.Contains(data, s.signature)
}

func (s *siteTitle) Parse(data []byte) (val string, ok bool, err error) {
	var name strings.Builder
	inAHref := false
	inSiteTitleSpan := false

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

			if t.Data == "a" && htmlnode.Attr(t.Attr, "href") != "" {
				inAHref = true
			}

			if t.Data == "span" && htmlnode.Attr(t.Attr, "class") == "site-title" {
				inSiteTitleSpan = true
			}

		case html.TextToken:
			if inAHref && inSiteTitleSpan {
				t := z.Token()
				name.WriteString(t.Data)
			}

		case html.EndTagToken:
			t := z.Token()

			// Return the first title we find
			if inAHref && inSiteTitleSpan && t.Data == "span" {
				return strings.TrimSpace(name.String()), true, nil
			}
		}
	}
}
