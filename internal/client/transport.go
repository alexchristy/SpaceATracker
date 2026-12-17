package client

import (
	"context"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/hashicorp/go-retryablehttp"
)

// ResilientClientConfig configures timeouts, retries, and connection pooling for an HTTP client.
type ResilientClientConfig struct {
	PerAttemptTimeout time.Duration
	MaxRetries        int
	RetryWaitMin      time.Duration
	RetryWaitMax      time.Duration
	MaxIdleConns      int
	MaxConnsPerHost   int
	IdleConnTimeout   time.Duration
}

// DefaultResilientClientConfig returns sensible default timeouts, retry limits, and pooling settings.
func DefaultResilientClientConfig() ResilientClientConfig {
	return ResilientClientConfig{
		PerAttemptTimeout: 20 * time.Second,
		MaxRetries:        3,
		RetryWaitMin:      500 * time.Millisecond,
		RetryWaitMax:      5 * time.Second,
		MaxIdleConns:      100,
		MaxConnsPerHost:   50, // Scales connection reuse for single scraping endpoints
		IdleConnTimeout:   90 * time.Second,
	}
}

// NewResilientClient returns an *http.Client backed by retryablehttp with custom gateway retry handling.
func NewResilientClient(cfg ResilientClientConfig, logger *slog.Logger) *http.Client {
	retryClient := retryablehttp.NewClient()
	retryClient.RetryMax = cfg.MaxRetries
	retryClient.RetryWaitMin = cfg.RetryWaitMin
	retryClient.RetryWaitMax = cfg.RetryWaitMax

	if logger == nil {
		retryClient.Logger = nil
	} else {
		retryClient.Logger = logger
	}

	// Retry on default network drops + upstream gateway codes
	retryClient.CheckRetry = func(ctx context.Context, resp *http.Response, err error) (bool, error) {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if err != nil {
			return retryablehttp.DefaultRetryPolicy(ctx, resp, err)
		}
		// 520 (Cloudflare unknown error)
		if resp.StatusCode == http.StatusMisdirectedRequest || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == 520 {
			return true, nil
		}
		return retryablehttp.DefaultRetryPolicy(ctx, resp, err)
	}

	baseTransport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
		DialContext: (&net.Dialer{
			Timeout:   10 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		MaxIdleConns:          cfg.MaxIdleConns,
		MaxIdleConnsPerHost:   cfg.MaxConnsPerHost,
		MaxConnsPerHost:       cfg.MaxConnsPerHost,
		IdleConnTimeout:       cfg.IdleConnTimeout,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		ForceAttemptHTTP2:     true,
	}

	retryClient.HTTPClient.Transport = baseTransport
	retryClient.HTTPClient.Timeout = cfg.PerAttemptTimeout

	return retryClient.StandardClient()
}
