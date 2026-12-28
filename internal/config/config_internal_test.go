package config

import (
	"testing"
	"time"

	"github.com/caarlos0/env/v11"
)

func defaultValidEnvOpts() env.Options {
	return env.Options{
		Environment: map[string]string{
			"DATABASE_URI":                 "postgresql://username:hellothere@hostname:port/database_name?option=value",
			"TERMINAL_INDEX_URL":           "https://www.example.com",
			"SCRAPER_API_KEY":              "this-is-a-fake-api-key",
			"GEMINI_API_KEY":               "this-is-a-fake-gemini-key",
			"DISCOVERY_INTERVAL":           "1s",
			"SCRAPER_INTERVAL":             "1h",
			"EXTRACT_INTERVAL":             "5m",
			"EXTRACT_MAX_CONCURRENCY":      "3",
			"AWS_ENDPOINT_URL_S3":          "https://www.s3.for.me.com",
			"AWS_REGION":                   "us-middle-59",
			"BUCKET_NAME":                  "my-test-bucket",
			"SCRAPER_BURST_INTERVAL":       "1s",
			"SCRAPER_MAX_JITTER":           "1s",
			"SCRAPER_BURST_BACKOFF_FACTOR": "99",
		},
	}
}

func Test_parse(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		mutate   func(opts *env.Options) // Inject changes to default
		wantErr  bool
		validate func(t *testing.T, cfg Config)
	}{
		{
			name:    "valid baseline executes successfully",
			mutate:  func(opts *env.Options) {}, // No mutation
			wantErr: false,
		},
		{
			name: "missing terminal index URL",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "TERMINAL_INDEX_URL")
			},
			wantErr: true,
		},
		{
			name: "empty terminal index URL",
			mutate: func(opts *env.Options) {
				opts.Environment["TERMINAL_INDEX_URL"] = ""
			},
			wantErr: true,
		},
		{
			name: "missing aws endpoint url s3",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "AWS_ENDPOINT_URL_S3")
			},
			wantErr: true,
		},
		{
			name: "empty aws endpoint url s3",
			mutate: func(opts *env.Options) {
				opts.Environment["AWS_ENDPOINT_URL_S3"] = ""
			},
			wantErr: true,
		},
		{
			name: "missing s3 bucket name",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "BUCKET_NAME")
			},
			wantErr: true,
		},
		{
			name: "empty s3 bucket name",
			mutate: func(opts *env.Options) {
				opts.Environment["BUCKET_NAME"] = ""
			},
			wantErr: true,
		},
		{
			name: "missing discovery interval populates default value",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "DISCOVERY_INTERVAL")
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				want := 1 * time.Hour
				got := cfg.DiscoveryInterval
				if got != want {
					t.Errorf("got %v, expected default %v", got, want)
				}
			},
		},
		{
			name: "missing scraper interval populates default value",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "SCRAPER_INTERVAL")
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				want := 1 * time.Hour
				got := cfg.ScraperInterval
				if got != want {
					t.Errorf("got %v, expected default %v", got, want)
				}
			},
		},
		{
			name: "missing scraper burst interval populates default value",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "SCRAPER_BURST_INTERVAL")
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				want := 10 * time.Minute
				got := cfg.ScraperBurstInterval
				if got != want {
					t.Errorf("got %v, expected default %v", got, want)
				}
			},
		},
		{
			name: "missing scraper max jitter populates default value",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "SCRAPER_MAX_JITTER")
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				want := 120 * time.Second
				got := cfg.ScraperMaxJitter
				if got != want {
					t.Errorf("got %v, expected default %v", got, want)
				}
			},
		},
		{
			name: "missing scraper burst backoff factor populates default value",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "SCRAPER_BURST_BACKOFF_FACTOR")
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				want := 1.2
				got := cfg.ScraperBurstBackoffFactor
				if got != want {
					t.Errorf("got %v, expected default %v", got, want)
				}
			},
		},
		{
			name: "missing aws region populates default value",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "AWS_REGION")
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				want := "auto"
				got := cfg.AWSRegion
				if got != want {
					t.Errorf("got %v, expected default %v", got, want)
				}
			},
		},

		{
			name: "missing scraper api key",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "SCRAPER_API_KEY")
			},
			wantErr: true,
		},
		{
			name: "empty scraper api key",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_API_KEY"] = ""
			},
			wantErr: true,
		},
		{
			name: "burst interval plus jitter equals scraper interval",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_INTERVAL"] = "10m"
				opts.Environment["SCRAPER_BURST_INTERVAL"] = "8m"
				opts.Environment["SCRAPER_MAX_JITTER"] = "2m"
			},
			wantErr: true,
		},
		{
			name: "burst interval plus jitter exceeds scraper interval",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_INTERVAL"] = "10m"
				opts.Environment["SCRAPER_BURST_INTERVAL"] = "8m"
				opts.Environment["SCRAPER_MAX_JITTER"] = "5m"
			},
			wantErr: true,
		},
		{
			name: "burst interval alone exceeds scraper interval",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_INTERVAL"] = "5m"
				opts.Environment["SCRAPER_BURST_INTERVAL"] = "6m"
				opts.Environment["SCRAPER_MAX_JITTER"] = "0s"
			},
			wantErr: true,
		},
		{
			name: "burst interval plus jitter just below scraper interval",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_INTERVAL"] = "10m"
				opts.Environment["SCRAPER_BURST_INTERVAL"] = "8m"
				opts.Environment["SCRAPER_MAX_JITTER"] = "1m59s"
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				t.Helper()
				if cfg.ScraperInterval != 10*time.Minute {
					t.Errorf("ScraperInterval = %v, want %v", cfg.ScraperInterval, 10*time.Minute)
				}
				if cfg.ScraperBurstInterval != 8*time.Minute {
					t.Errorf("ScraperBurstInterval = %v, want %v", cfg.ScraperBurstInterval, 8*time.Minute)
				}
				if cfg.ScraperMaxJitter != time.Minute+59*time.Second {
					t.Errorf("ScraperMaxJitter = %v, want %v", cfg.ScraperMaxJitter, time.Minute+59*time.Second)
				}
			},
		},
		{
			name: "burst backoff factor equals one",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_BURST_BACKOFF_FACTOR"] = "1"
			},
			wantErr: true,
		},
		{
			name: "burst backoff factor less than one",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_BURST_BACKOFF_FACTOR"] = "0.5"
			},
			wantErr: true,
		},
		{
			name: "burst backoff factor is zero",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_BURST_BACKOFF_FACTOR"] = "0"
			},
			wantErr: true,
		},
		{
			name: "burst backoff factor is negative",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_BURST_BACKOFF_FACTOR"] = "-1.5"
			},
			wantErr: true,
		},
		{
			name: "burst backoff factor just above one",
			mutate: func(opts *env.Options) {
				opts.Environment["SCRAPER_BURST_BACKOFF_FACTOR"] = "1.01"
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				t.Helper()
				const want = 1.01
				if cfg.ScraperBurstBackoffFactor != want {
					t.Errorf("ScraperBurstBackoffFactor = %v, want %v", cfg.ScraperBurstBackoffFactor, want)
				}
			},
		},
		{
			name: "missing gemini api key",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "GEMINI_API_KEY")
			},
			wantErr: true,
		},
		{
			name: "missing extract interval populates default value",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "EXTRACT_INTERVAL")
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				t.Helper()
				want := 5 * time.Minute
				if cfg.ExtractInterval != want {
					t.Errorf("ExtractInterval = %v, want %v", cfg.ExtractInterval, want)
				}
			},
		},
		{
			name: "missing extract max concurrency populates default value",
			mutate: func(opts *env.Options) {
				delete(opts.Environment, "EXTRACT_MAX_CONCURRENCY")
			},
			wantErr: false,
			validate: func(t *testing.T, cfg Config) {
				t.Helper()
				const want = 3
				if cfg.ExtractMaxConcurrency != want {
					t.Errorf("ExtractMaxConcurrency = %d, want %d", cfg.ExtractMaxConcurrency, want)
				}
			},
		},
		{
			name: "non-positive extract interval",
			mutate: func(opts *env.Options) {
				opts.Environment["EXTRACT_INTERVAL"] = "0s"
			},
			wantErr: true,
		},
		{
			name: "extract max concurrency less than one",
			mutate: func(opts *env.Options) {
				opts.Environment["EXTRACT_MAX_CONCURRENCY"] = "0"
			},
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			opts := defaultValidEnvOpts()
			tc.mutate(&opts)

			// Check error state
			cfg, err := parse(&opts)
			if (err != nil) != tc.wantErr {
				t.Errorf("parse() error = %v, wantErr %v", err, tc.wantErr)
			}

			if tc.wantErr && err != nil && cfg != (Config{}) {
				t.Errorf("parse() = %+v, want zero Config on error", cfg)
			}

			// Check data state
			if err == nil && tc.validate != nil {
				tc.validate(t, cfg)
			}
		})
	}
}
