package nameparse_test

import (
	"testing"

	"github.com/alexchristy/SpaceATracker/internal/scraper/nameparse"
)

func TestStrategy_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		strategy nameparse.Strategy
		htmlFile string
		want     string
	}{
		{
			name:     "parse_seattle_tacoma_name_head_title_09-16-2026",
			strategy: nameparse.NewHeadTitle(),
			htmlFile: "seattle_tacoma_page_20260916.html",
			want:     "Seattle-Tacoma International Gateway",
		},
		{
			name:     "parse_seattle_tacoma_name_photo_dashboard_09-16-2026",
			strategy: nameparse.NewPhotoDashboard(),
			htmlFile: "seattle_tacoma_page_20260916.html",
			want:     "Seattle-Tacoma International Gateway",
		},
		{
			name:     "parse_190th_arw_site_title_09-25-2026",
			strategy: nameparse.NewSiteTitle(),
			htmlFile: "190th_arw_page_20260925.html",
			want:     "190th Air Refueling Wing",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			htmlBytes := loadTestFile(t, testDataDir, tt.htmlFile)

			if !tt.strategy.Match(htmlBytes) {
				t.Errorf("%s failed to match %q", tt.strategy.Name(), tt.htmlFile)
			}

			name, ok, err := tt.strategy.Parse(htmlBytes)
			if err != nil {
				t.Fatalf("%s failed to parse %q", tt.strategy.Name(), tt.htmlFile)
			}
			if !ok {
				t.Errorf("%s failed to parse out name from %q", tt.strategy.Name(), tt.htmlFile)
			}

			if want, got := tt.want, name; got != want {
				t.Errorf("%s strategy = %q, want %q", tt.strategy.Name(), got, want)
			}
		})
	}
}

func TestStrategyName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		strategy nameparse.Strategy
		expected string
	}{
		{
			name:     "site_title strategy name",
			strategy: nameparse.NewSiteTitle(),
			expected: "site_title",
		},
		{
			name:     "photo_dashboard strategy name",
			strategy: nameparse.NewPhotoDashboard(),
			expected: "photo_dashboard",
		},
		{
			name:     "head_title strategy name",
			strategy: nameparse.NewHeadTitle(),
			expected: "head_title",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if tt.strategy.Name() != tt.expected {
				t.Errorf("strategy expected name %s, got %s", tt.expected, tt.strategy.Name())
			}
		})
	}
}
