package client

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/alexchristy/SpaceATracker/internal/telemetry/telemetrytest"
)

func newTestS3Client(t *testing.T, endpoint string, httpClient *http.Client, tracer trace.Tracer) *s3Client {
	t.Helper()

	return &s3Client{
		svc: s3.New(s3.Options{
			BaseEndpoint:     aws.String(endpoint),
			Region:           "us-east-1",
			Credentials:      aws.AnonymousCredentials{},
			HTTPClient:       httpClient,
			RetryMaxAttempts: 1,
			UsePathStyle:     true,
			DisableLogOutputChecksumValidationSkipped: true,
		}),
		tracer:       tracer,
		BaseEndpoint: endpoint,
		Region:       "us-east-1",
	}
}

func TestNewS3(t *testing.T) {
	t.Run("empty endpoint returns ErrEmptyEndpoint", func(t *testing.T) {
		_, tracer := telemetrytest.SetupTracer(t)

		got, err := NewS3(t.Context(), tracer, S3ClientConfig{
			Region: "auto",
		})
		if !errors.Is(err, ErrEmptyEndpoint) {
			t.Errorf("NewS3() error = %v, want %v", err, ErrEmptyEndpoint)
		}
		if got != nil {
			t.Errorf("NewS3() = %v, want nil client on error", got)
		}
	})

	t.Run("valid config initializes client", func(t *testing.T) {
		tmpDir := t.TempDir()
		t.Setenv("AWS_EC2_METADATA_DISABLED", "true")
		t.Setenv("AWS_CONFIG_FILE", filepath.Join(tmpDir, "config"))
		t.Setenv("AWS_SHARED_CREDENTIALS_FILE", filepath.Join(tmpDir, "credentials"))

		_, tracer := telemetrytest.SetupTracer(t)
		cfg := S3ClientConfig{
			BaseEndpoint: "https://s3.example.com",
			Region:       "us-east-1",
		}

		got, err := NewS3(t.Context(), tracer, cfg)
		if err != nil {
			t.Fatalf("NewS3() unexpected error: %v", err)
		}
		if got.svc == nil {
			t.Error("NewS3() svc = nil, want non-nil *s3.Client")
		}
		if got.BaseEndpoint != cfg.BaseEndpoint {
			t.Errorf("NewS3() BaseEndpoint = %q, want %q", got.BaseEndpoint, cfg.BaseEndpoint)
		}
		if got.Region != cfg.Region {
			t.Errorf("NewS3() Region = %q, want %q", got.Region, cfg.Region)
		}
	})
}

func TestS3Client_PublicObjectLocation_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		endpoint string
		bucket   string
		key      string
		want     string
	}{
		{
			name:     "simple object key",
			endpoint: "https://s3.example.com",
			bucket:   "my-bucket",
			key:      "doc.pdf",
			want:     "https://my-bucket.s3.example.com/doc.pdf",
		},
		{
			name:     "nested object key",
			endpoint: "https://s3.example.com",
			bucket:   "my-bucket",
			key:      "schedules/2026/doc.pdf",
			want:     "https://my-bucket.s3.example.com/schedules/2026/doc.pdf",
		},
		{
			name:     "key with spaces is percent-encoded",
			endpoint: "https://s3.example.com",
			bucket:   "my-bucket",
			key:      "schedule_72h-Altus AFB Passenger Terminal-deadbeef.pdf",
			want:     "https://my-bucket.s3.example.com/schedule_72h-Altus%20AFB%20Passenger%20Terminal-deadbeef.pdf",
		},
		{
			name:     "endpoint with explicit port",
			endpoint: "http://storage.local:9000",
			bucket:   "archive",
			key:      "file.pptx",
			want:     "http://archive.storage.local:9000/file.pptx",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := &s3Client{BaseEndpoint: tt.endpoint}

			got, err := c.PublicObjectLocation(tt.bucket, tt.key)
			if err != nil {
				t.Fatalf("PublicObjectLocation(%q, %q) unexpected error: %v", tt.bucket, tt.key, err)
			}
			if got != tt.want {
				t.Errorf("PublicObjectLocation(%q, %q) = %q, want %q", tt.bucket, tt.key, got, tt.want)
			}
		})
	}
}

func TestS3Client_PublicObjectLocation_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		endpoint string
		bucket   string
		key      string
		wantErr  error
	}{
		{
			name:     "empty bucket",
			endpoint: "https://s3.example.com",
			bucket:   "",
			key:      "doc.pdf",
			wantErr:  ErrEmptyBucket,
		},
		{
			name:     "empty key",
			endpoint: "https://s3.example.com",
			bucket:   "my-bucket",
			key:      "",
			wantErr:  ErrEmptyKey,
		},
		{
			name:     "invalid base endpoint url",
			endpoint: "://bad-endpoint",
			bucket:   "my-bucket",
			key:      "doc.pdf",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := &s3Client{BaseEndpoint: tt.endpoint}

			got, err := c.PublicObjectLocation(tt.bucket, tt.key)
			if err == nil {
				t.Fatalf("PublicObjectLocation(%q, %q) error = nil, want error", tt.bucket, tt.key)
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("PublicObjectLocation(%q, %q) error = %v, want %v", tt.bucket, tt.key, err, tt.wantErr)
			}
			if got != "" {
				t.Errorf("PublicObjectLocation(%q, %q) = %q, want empty string on error", tt.bucket, tt.key, got)
			}
		})
	}
}

func TestS3Client_UploadFile_Success(t *testing.T) {
	t.Parallel()

	wantBody := []byte("%PDF-1.7\n%test-payload")

	var (
		mu         sync.Mutex
		gotMethod  string
		gotPath    string
		gotBody    []byte
		gotReadErr error
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		_, readErr := buf.ReadFrom(r.Body)

		mu.Lock()
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotBody = buf.Bytes()
		gotReadErr = readErr
		mu.Unlock()

		w.Header().Set("ETag", `"deadbeef"`)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	recorder, tracer := telemetrytest.SetupTracer(t)
	c := newTestS3Client(t, ts.URL, ts.Client(), tracer)

	err := c.UploadFile(t.Context(), "test-bucket", "docs/schedule.pdf", bytes.NewReader(wantBody))
	if err != nil {
		t.Fatalf("UploadFile() unexpected error: %v", err)
	}

	mu.Lock()
	method, path, body, readErr := gotMethod, gotPath, gotBody, gotReadErr
	mu.Unlock()

	if readErr != nil {
		t.Fatalf("mock server reading request body: %v", readErr)
	}
	if method != http.MethodPut {
		t.Errorf("request method = %q, want %q", method, http.MethodPut)
	}
	if wantPath := "/test-bucket/docs/schedule.pdf"; path != wantPath {
		t.Errorf("request path = %q, want %q", path, wantPath)
	}
	if !bytes.Equal(body, wantBody) {
		t.Errorf("request body = %q, want %q", string(body), string(wantBody))
	}

	spans := recorder.Ended()
	if got, want := len(spans), 1; got != want {
		t.Fatalf("UploadFile() recorded %d spans, want %d", got, want)
	}
	if got, want := spans[0].Name(), S3ClientName+".UploadFile"; got != want {
		t.Errorf("UploadFile() span name = %q, want %q", got, want)
	}
	if got, want := spans[0].Status().Code, codes.Unset; got != want {
		t.Errorf("UploadFile() span status = %v, want %v", got, want)
	}
}

func TestS3Client_UploadFile_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name         string
		bucket       string
		key          string
		wantErr      error
		wantAttempts int32
	}{
		{
			name:         "empty bucket",
			bucket:       "",
			key:          "docs/schedule.pdf",
			wantErr:      ErrEmptyBucket,
			wantAttempts: 0,
		},
		{
			name:         "empty key",
			bucket:       "test-bucket",
			key:          "",
			wantErr:      ErrEmptyKey,
			wantAttempts: 0,
		},
		{
			name:         "s3 server error",
			bucket:       "test-bucket",
			key:          "docs/schedule.pdf",
			wantAttempts: 1,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var attempts atomic.Int32
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				attempts.Add(1)
				w.Header().Set("Content-Type", "application/xml")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`<Error><Code>InternalError</Code><Message>upload failed</Message></Error>`))
			}))
			defer ts.Close()

			recorder, tracer := telemetrytest.SetupTracer(t)
			c := newTestS3Client(t, ts.URL, ts.Client(), tracer)

			err := c.UploadFile(t.Context(), tt.bucket, tt.key, bytes.NewReader([]byte("payload")))
			if err == nil {
				t.Fatal("UploadFile() error = nil, want error")
			}
			if tt.wantErr != nil && !errors.Is(err, tt.wantErr) {
				t.Errorf("UploadFile() error = %v, want %v", err, tt.wantErr)
			}
			if got := attempts.Load(); got != tt.wantAttempts {
				t.Errorf("UploadFile() HTTP attempts = %d, want %d", got, tt.wantAttempts)
			}

			spans := recorder.Ended()
			if got, want := len(spans), 1; got != want {
				t.Fatalf("UploadFile() recorded %d spans, want %d", got, want)
			}
			if got, want := spans[0].Status().Code, codes.Error; got != want {
				t.Errorf("UploadFile() span status = %v, want %v", got, want)
			}
		})
	}
}

func TestS3Client_DownloadFile_Success(t *testing.T) {
	t.Parallel()

	wantBody := []byte("%PDF-1.7\n%downloaded-schedule")

	var (
		mu        sync.Mutex
		gotMethod string
		gotPath   string
	)

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		gotMethod = r.Method
		gotPath = r.URL.Path
		mu.Unlock()

		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(wantBody)
	}))
	defer ts.Close()

	recorder, tracer := telemetrytest.SetupTracer(t)
	c := newTestS3Client(t, ts.URL, ts.Client(), tracer)

	got, err := c.DownloadFile(t.Context(), "test-bucket", "docs/schedule.pdf")
	if err != nil {
		t.Fatalf("DownloadFile() unexpected error: %v", err)
	}

	mu.Lock()
	method, path := gotMethod, gotPath
	mu.Unlock()

	if method != http.MethodGet {
		t.Errorf("request method = %q, want %q", method, http.MethodGet)
	}
	if wantPath := "/test-bucket/docs/schedule.pdf"; path != wantPath {
		t.Errorf("request path = %q, want %q", path, wantPath)
	}
	if !bytes.Equal(got, wantBody) {
		t.Errorf("DownloadFile() body = %q, want %q", string(got), string(wantBody))
	}

	spans := recorder.Ended()
	if gotCount, wantCount := len(spans), 1; gotCount != wantCount {
		t.Fatalf("DownloadFile() recorded %d spans, want %d", gotCount, wantCount)
	}
	if gotName, wantName := spans[0].Name(), S3ClientName+".DownloadFile"; gotName != wantName {
		t.Errorf("DownloadFile() span name = %q, want %q", gotName, wantName)
	}
	if gotCode, wantCode := spans[0].Status().Code, codes.Unset; gotCode != wantCode {
		t.Errorf("DownloadFile() span status = %v, want %v", gotCode, wantCode)
	}
}

func TestS3Client_DownloadFile_Error(t *testing.T) {
	t.Parallel()

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/xml")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`<Error><Code>InternalError</Code><Message>download failed</Message></Error>`))
	}))
	defer ts.Close()

	recorder, tracer := telemetrytest.SetupTracer(t)
	c := newTestS3Client(t, ts.URL, ts.Client(), tracer)

	got, err := c.DownloadFile(t.Context(), "test-bucket", "docs/schedule.pdf")
	if err == nil {
		t.Fatal("DownloadFile() error = nil, want error")
	}
	if got != nil {
		t.Errorf("DownloadFile() data = %q, want nil on error", string(got))
	}

	spans := recorder.Ended()
	if gotCount, wantCount := len(spans), 1; gotCount != wantCount {
		t.Fatalf("DownloadFile() recorded %d spans, want %d", gotCount, wantCount)
	}
	if gotCode, wantCode := spans[0].Status().Code, codes.Error; gotCode != wantCode {
		t.Errorf("DownloadFile() span status = %v, want %v", gotCode, wantCode)
	}
}

func TestS3Client_ObjectKeyFromURL_Success(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		endpoint string
		bucket   string
		wantKey  string
	}{
		{
			name:     "simple object key",
			endpoint: "https://t3.storage.dev",
			bucket:   "spacea-bucket",
			wantKey:  "doc.pdf",
		},
		{
			name:     "nested object key",
			endpoint: "https://t3.storage.dev",
			bucket:   "spacea-bucket",
			wantKey:  "schedules/2026/doc.pdf",
		},
		{
			name:     "key with spaces round-trips percent encoding",
			endpoint: "https://t3.storage.dev",
			bucket:   "spacea-bucket",
			wantKey:  "schedule_72h-Altus AFB Passenger Terminal-deadbeef-2026-09-16T14-30-45.123Z.pdf",
		},
		{
			name:     "endpoint with explicit port",
			endpoint: "http://storage.local:9000",
			bucket:   "archive",
			wantKey:  "file.pptx",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := &s3Client{BaseEndpoint: tt.endpoint}

			archiveURL, err := c.PublicObjectLocation(tt.bucket, tt.wantKey)
			if err != nil {
				t.Fatalf("PublicObjectLocation(%q, %q) unexpected error: %v", tt.bucket, tt.wantKey, err)
			}

			gotKey, err := c.ObjectKeyFromURL(archiveURL)
			if err != nil {
				t.Fatalf("ObjectKeyFromURL(%q) unexpected error: %v", archiveURL, err)
			}
			if gotKey != tt.wantKey {
				t.Errorf("ObjectKeyFromURL(%q) = %q, want %q", archiveURL, gotKey, tt.wantKey)
			}
		})
	}
}

func TestS3Client_ObjectKeyFromURL_Error(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		archiveURL string
		wantErr    error
	}{
		{
			name:       "empty url",
			archiveURL: "",
			wantErr:    ErrInvalidArchiveURL,
		},
		{
			name:       "malformed url",
			archiveURL: "://malformed",
			wantErr:    ErrInvalidArchiveURL,
		},
		{
			name:       "relative path without scheme or host",
			archiveURL: "/relative/path.pdf",
			wantErr:    ErrInvalidArchiveURL,
		},
		{
			name:       "missing path",
			archiveURL: "https://my-bucket.s3.example.com",
			wantErr:    ErrInvalidArchiveURL,
		},
		{
			name:       "empty object key after slash",
			archiveURL: "https://my-bucket.s3.example.com/",
			wantErr:    ErrInvalidArchiveURL,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			c := &s3Client{}

			gotKey, err := c.ObjectKeyFromURL(tt.archiveURL)
			if !errors.Is(err, tt.wantErr) {
				t.Errorf("ObjectKeyFromURL(%q) error = %v, want %v", tt.archiveURL, err, tt.wantErr)
			}
			if gotKey != "" {
				t.Errorf("ObjectKeyFromURL(%q) = %q, want empty string on error", tt.archiveURL, gotKey)
			}
		})
	}
}
