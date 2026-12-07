package htmlnode_test

import (
	"testing"

	"golang.org/x/net/html"

	"github.com/alexchristy/SpaceATracker/internal/htmlnode"
)

func TestAttr(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		attrs []html.Attribute
		key   string
		want  string
	}{
		{
			name: "matching key among multiple attributes",
			attrs: []html.Attribute{
				{Key: "class", Val: "btn"},
				{Key: "href", Val: "/schedule.pdf"},
				{Key: "target", Val: "_blank"},
			},
			key:  "href",
			want: "/schedule.pdf",
		},
		{
			name: "matching key at first position",
			attrs: []html.Attribute{
				{Key: "alt", Val: "72 Hour Schedule"},
			},
			key:  "alt",
			want: "72 Hour Schedule",
		},
		{
			name: "missing key returns empty string",
			attrs: []html.Attribute{
				{Key: "class", Val: "btn"},
				{Key: "id", Val: "main"},
			},
			key:  "href",
			want: "",
		},
		{
			name:  "empty slice returns empty string",
			attrs: []html.Attribute{},
			key:   "href",
			want:  "",
		},
		{
			name:  "nil slice returns empty string",
			attrs: nil,
			key:   "href",
			want:  "",
		},
		{
			name: "duplicate keys returns first value",
			attrs: []html.Attribute{
				{Key: "class", Val: "primary"},
				{Key: "class", Val: "secondary"},
			},
			key:  "class",
			want: "primary",
		},
		{
			name: "matching key with empty value",
			attrs: []html.Attribute{
				{Key: "disabled", Val: ""},
			},
			key:  "disabled",
			want: "",
		},
		{
			name: "case-sensitive key mismatch",
			attrs: []html.Attribute{
				{Key: "HREF", Val: "/schedule.pdf"},
			},
			key:  "href",
			want: "",
		},
		{
			name: "empty lookup key",
			attrs: []html.Attribute{
				{Key: "href", Val: "/schedule.pdf"},
			},
			key:  "",
			want: "",
		},
		{
			name: "namespaced attribute matches key",
			attrs: []html.Attribute{
				{Namespace: "xlink", Key: "href", Val: "/doc.pdf"},
			},
			key:  "href",
			want: "/doc.pdf",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			got := htmlnode.Attr(tt.attrs, tt.key)
			if got != tt.want {
				t.Errorf("htmlnode.Attr(%+v, %q) = %q, want %q", tt.attrs, tt.key, got, tt.want)
			}
		})
	}
}
