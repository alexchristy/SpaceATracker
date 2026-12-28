// Package config loads environment variables.
package config

import (
	"fmt"
	"time"

	"github.com/caarlos0/env/v11"
)

// Config contains the configured environment variables.
type Config struct {
	// Required
	DatabaseURI      string `env:"DATABASE_URI,required,notEmpty"`
	TerminalIndexURL string `env:"TERMINAL_INDEX_URL,required,notEmpty"`
	ScraperAPIKey    string `env:"SCRAPER_API_KEY,required,notEmpty"`
	GeminiAPIKey     string `env:"GEMINI_API_KEY,required,notEmpty"`
	AWSEndpointURLS3 string `env:"AWS_ENDPOINT_URL_S3,required,notEmpty"`
	BucketName       string `env:"BUCKET_NAME,required,notEmpty"`

	// Optional
	DiscoveryInterval         time.Duration `env:"DISCOVERY_INTERVAL" envDefault:"1h"`
	ScraperInterval           time.Duration `env:"SCRAPER_INTERVAL" envDefault:"1h"`
	ScraperBurstInterval      time.Duration `env:"SCRAPER_BURST_INTERVAL" envDefault:"10m"`
	ScraperMaxJitter          time.Duration `env:"SCRAPER_MAX_JITTER" envDefault:"120s"`
	ScraperBurstBackoffFactor float64       `env:"SCRAPER_BURST_BACKOFF_FACTOR" envDefault:"1.2"`
	ExtractInterval           time.Duration `env:"EXTRACT_INTERVAL" envDefault:"5m"`
	ExtractMaxConcurrency     int           `env:"EXTRACT_MAX_CONCURRENCY" envDefault:"3"`
	AWSRegion                 string        `env:"AWS_REGION" envDefault:"auto"`
}

// Load configured environment variables.
func Load() (Config, error) {
	return parse(nil)
}

func parse(opts *env.Options) (Config, error) {
	var opt env.Options
	if opts != nil {
		opt = *opts
	}

	var cfg Config
	if err := env.ParseWithOptions(&cfg, opt); err != nil {
		return Config{}, err
	}

	if err := validate(&cfg); err != nil {
		return Config{}, err
	}

	return cfg, nil
}

func validate(cfg *Config) error {
	if (cfg.ScraperBurstInterval + cfg.ScraperMaxJitter) >= cfg.ScraperInterval {
		return fmt.Errorf("scraper burst interval %s and scraper max jitter %s must be less than the scraper interval %s", cfg.ScraperBurstInterval, cfg.ScraperMaxJitter, cfg.ScraperInterval)
	}

	if cfg.ScraperBurstBackoffFactor <= 1 {
		return fmt.Errorf("scraper burst backoff factor must be greater than 1")
	}

	if cfg.ExtractInterval <= 0 {
		return fmt.Errorf("extract interval %s must be greater than 0", cfg.ExtractInterval)
	}

	if cfg.ExtractMaxConcurrency < 1 {
		return fmt.Errorf("extract max concurrency %d must be at least 1", cfg.ExtractMaxConcurrency)
	}

	return nil
}
