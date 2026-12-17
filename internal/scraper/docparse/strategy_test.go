package docparse_test

import (
	"net/url"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/alexchristy/SpaceATracker/internal/scraper/docparse"
)

func TestStrategy_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		strategy docparse.Strategy
		htmlFile string
		want     []string
	}{
		{
			name:     "parse_seattle_tacoma_schedule_72h_png_72h_09-16-2026",
			strategy: docparse.NewPng72h(),
			htmlFile: "seattle_tacoma_page_20260916.html",
			want:     []string{`/Portals/12/AMC%20Tvl%20Pg/Passenger%20Terminals/AMC%20CONUS%20Terminals/Seattle-Tacoma%20International%20Gateway/SEA_72hr.pdf?ver=ABRhChmUJ46O6hEUve7TNw%3d%3d`},
		},
		{
			name:     "parse_aviano_ab_schedule_72h_little_blue_09-24-2026",
			strategy: docparse.NewLittleBlue(),
			htmlFile: "aviano_ab_page_20260924.html",
			want:     []string{`/LinkClick.aspx?fileticket=OMUBq7MXvPk%3d&portalid=12`},
		},
		{
			name:     "parse_lewis_mcchord_schedule_72h_little_blue_09-24-2026",
			strategy: docparse.NewLittleBlueEncoded(),
			htmlFile: "lewis_mcchord_page_20260924.html",
			want:     []string{`/Portals/12/AMC Tvl Pg/Passenger Terminals/AMC CONUS Terminals/Joint Base Lewis-McChord Passenger Terminal/TCM72hr.pdf?ver=aVz6PtINknywoUFEoBknhw%3d%3d`},
		},
		{
			name:     "parse_scott_afb_page_schedule_72h_little_blue_short_alt_09-24-26",
			strategy: docparse.NewLittleBlueShortAlt(),
			htmlFile: "scott_afb_page_20260924.html",
			want:     []string{`/Portals/12/AMC Tvl Pg/Passenger Terminals/AMC CONUS Terminals/Scott Air Force Base Air Passenger Terminal/New 72 Hr SA Flight Schedule.pdf?ver=p-By-8WCvfsHTgLqeLT8WQ%3d%3d`},
		},
		{
			name:     "parse_mcas_iwakuni_page_schedule_72h_mi_a_tag_title_09-24-26",
			strategy: docparse.NewMiATagTitle(),
			htmlFile: "mcas_iwakuni_page_20260924.html",
			want:     []string{`/Portals/112/Docs/AMC/72%20Hour%20SlidesSEPT025.pdf?`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			htmlBytes := loadTestFile(t, testDataDir, tt.htmlFile)

			// Allows for easy test create by copy pasting from broswer
			want := make([]*url.URL, len(tt.want))
			for i, wantURL := range tt.want {
				parsed, err := url.Parse(wantURL)
				if err != nil {
					t.Fatalf("failed to parse want URL: %q", wantURL)
				}

				want[i] = parsed
			}

			if !tt.strategy.Match(htmlBytes) {
				t.Errorf("%s failed to match %q", tt.strategy.Name(), tt.htmlFile)
			}

			got, err := tt.strategy.Parse(htmlBytes)
			if err != nil {
				t.Fatalf("%s failed to parse %q", tt.strategy.Name(), tt.htmlFile)
			}

			if len(got) < 1 {
				t.Fatalf("%s strategy found no documents", tt.strategy.Name())
			}

			urlComparer := cmp.Comparer(func(x, y *url.URL) bool {
				if x == nil || y == nil {
					return x == y
				}
				return x.String() == y.String()
			})

			if diff := cmp.Diff(want, got, urlComparer); diff != "" {
				t.Errorf("%s strategy mismatch:\n%s", tt.strategy.Name(), diff)
			}
		})
	}
}

func TestStrategy_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		strategy docparse.Strategy
		htmlFile string
		numUrls  int
		wantErr  bool
	}{
		{
			name:     "parse_url_error_seattle_tacoma_schedule_72h_png_72h_09-16-2026",
			strategy: docparse.NewPng72h(),
			htmlFile: "seattle_tacoma_error_page_20260916.html",
			numUrls:  0,
			wantErr:  false,
		},
		{
			name:     "parse_url_error_aviano_ab_schedule_72h_little_blue_09-24-2026",
			strategy: docparse.NewLittleBlue(),
			htmlFile: "aviano_ab_error_page_20260924.html",
			numUrls:  0,
			wantErr:  false,
		},
		{
			name:     "parse_url_error_lewis_mcchord_schedule_72h_little_blue_encoded_09-24-2026",
			strategy: docparse.NewLittleBlueEncoded(),
			htmlFile: "lewis_mcchord_error_page_20260924.html",
			numUrls:  0,
			wantErr:  false,
		},
		{
			name:     "parse_url_error_scott_afb_schedule_72h_little_blue_short_alt_09-24-26",
			strategy: docparse.NewLittleBlueShortAlt(),
			htmlFile: "scott_afb_error_page_20260924.html",
			numUrls:  0,
			wantErr:  false,
		},
		{
			name:     "parse_url_error_mcas_iwakuni_schedule_72h_mi_a_tag_title_09-24-26",
			strategy: docparse.NewMiATagTitle(),
			htmlFile: "mcas_iwakuni_error_page_20260924.html",
			numUrls:  0,
			wantErr:  false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			htmlBytes := loadTestFile(t, testDataDir, tt.htmlFile)

			if !tt.strategy.Match(htmlBytes) {
				t.Errorf("%s failed to match %q", tt.strategy.Name(), tt.htmlFile)
			}

			got, err := tt.strategy.Parse(htmlBytes)
			if tt.wantErr && err == nil {
				t.Errorf("%s parsing %q expected error, got none", tt.strategy.Name(), tt.htmlFile)
			}

			if len(got) != tt.numUrls {
				t.Errorf("%s parsing %q expected %d urls, got %d\nURLs: %v", tt.strategy.Name(), tt.htmlFile, tt.numUrls, len(got), got)
			}
		})
	}
}

func TestStrategyName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		strategy docparse.Strategy
		expected string
	}{
		{
			name:     "png_72h strategy name",
			strategy: docparse.NewPng72h(),
			expected: "png_72h",
		},
		{
			name:     "little_blue strategy name",
			strategy: docparse.NewLittleBlue(),
			expected: "little_blue",
		},
		{
			name:     "little_blue_encoded name",
			strategy: docparse.NewLittleBlueEncoded(),
			expected: "little_blue_encoded",
		},
		{
			name:     "little_blue_short_alt name",
			strategy: docparse.NewLittleBlueShortAlt(),
			expected: "little_blue_short_alt",
		},
		{
			name:     "mi_a_tag_title name",
			strategy: docparse.NewMiATagTitle(),
			expected: "mi_a_tag_title",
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
