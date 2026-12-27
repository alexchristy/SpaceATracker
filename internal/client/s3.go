package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// S3ClientName is the canonical name of the S3 client for logging and telemetry spans.
const S3ClientName = "s3"

const maxDownloadBytes int64 = 50 << 20 // 50 MiB defensive cap for worker memory safety.

// Sentinel errors returned by S3 client validation and downloads.
var (
	ErrEmptyBucket       = errors.New("bucket name cannot be empty")
	ErrEmptyKey          = errors.New("object key cannot be empty")
	ErrEmptyEndpoint     = errors.New("endpoint cannot be empty")
	ErrInvalidArchiveURL = errors.New("invalid archive URL")
	ErrObjectTooLarge    = errors.New("object exceeds maximum download size")
)

type s3Client struct {
	svc          *s3.Client
	tracer       trace.Tracer
	BaseEndpoint string
	Region       string
}

// S3ClientConfig holds connection settings for constructing an S3 client.
type S3ClientConfig struct {
	BaseEndpoint string
	Region       string
}

// NewS3 constructs an S3-compatible object storage client using default AWS SDK credentials.
func NewS3(ctx context.Context, tracer trace.Tracer, cfg S3ClientConfig) (*s3Client, error) {
	if cfg.BaseEndpoint == "" {
		return nil, ErrEmptyEndpoint
	}

	sdkConfig, err := config.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("loading AWS sdk default config: %w", err)
	}

	return &s3Client{
		svc: s3.NewFromConfig(sdkConfig, func(o *s3.Options) {
			o.BaseEndpoint = aws.String(cfg.BaseEndpoint)
			o.Region = cfg.Region
			o.UsePathStyle = false
			o.DisableLogOutputChecksumValidationSkipped = true
		}),
		tracer:       tracer,
		BaseEndpoint: cfg.BaseEndpoint,
		Region:       cfg.Region,
	}, nil
}

// UploadFile uploads the contents of file to bucketName under key.
func (s *s3Client) UploadFile(ctx context.Context, bucketName, key string, file io.Reader) (err error) {
	// Start telemetry trace span
	ctx, span := s.tracer.Start(ctx, S3ClientName+".UploadFile")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	if bucketName == "" {
		err = ErrEmptyBucket
		return err
	}

	if key == "" {
		err = ErrEmptyKey
		return err
	}

	_, err = s.svc.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(bucketName),
		Key:    aws.String(key),
		Body:   file,
	})
	if err != nil {
		return fmt.Errorf("upload file to %s bucket with path %q: %w", bucketName, key, err)
	}

	return nil
}

// DownloadFile downloads the object at key from bucketName and returns its raw bytes.
func (s *s3Client) DownloadFile(ctx context.Context, bucketName, key string) (data []byte, err error) {
	ctx, span := s.tracer.Start(ctx, S3ClientName+".DownloadFile")
	defer func() {
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
		}
		span.End()
	}()

	if bucketName == "" {
		err = ErrEmptyBucket
		return nil, err
	}

	if key == "" {
		err = ErrEmptyKey
		return nil, err
	}

	span.SetAttributes(
		attribute.String("bucket", bucketName),
		attribute.String("object_key", key),
	)

	resp, err := s.svc.GetObject(ctx, &s3.GetObjectInput{
		Bucket: aws.String(bucketName),
		Key:    aws.String(key),
	})
	if err != nil {
		return nil, fmt.Errorf("download file from %s bucket with key %q: %w", bucketName, key, err)
	}
	defer func() {
		_ = resp.Body.Close()
	}()

	data, err = readBounded(resp.Body, maxDownloadBytes)
	if err != nil {
		return nil, fmt.Errorf("read downloaded file %q from %s bucket: %w", key, bucketName, err)
	}

	span.SetAttributes(attribute.Int("bytes", len(data)))

	return data, nil
}

func readBounded(r io.Reader, limit int64) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, ErrObjectTooLarge
	}
	return data, nil
}

// PublicObjectLocation returns the public virtual-hosted URL for key in bucket.
func (s *s3Client) PublicObjectLocation(bucket, key string) (string, error) {
	if bucket == "" {
		return "", ErrEmptyBucket
	}

	if key == "" {
		return "", ErrEmptyKey
	}

	parsedEndpoint, err := url.Parse(s.BaseEndpoint)
	if err != nil {
		return "", fmt.Errorf("parse base endpoint %q: %w", s.BaseEndpoint, err)
	}

	targetURL := &url.URL{
		Scheme: parsedEndpoint.Scheme,
		Host:   fmt.Sprintf("%s.%s", bucket, parsedEndpoint.Host),
	}

	resolved, err := targetURL.Parse(key)
	if err != nil {
		return "", fmt.Errorf("resolve key path %q with target URL %q: %w", key, targetURL.String(), err)
	}

	return resolved.String(), nil
}

// ObjectKeyFromURL extracts the decoded S3 object key from an archive URL previously built by PublicObjectLocation.
func (s *s3Client) ObjectKeyFromURL(archiveURL string) (string, error) {
	if archiveURL == "" {
		return "", ErrInvalidArchiveURL
	}

	parsed, err := url.Parse(archiveURL)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "", fmt.Errorf("%w: %q", ErrInvalidArchiveURL, archiveURL)
	}

	key := strings.TrimPrefix(parsed.Path, "/")
	if key == "" {
		return "", fmt.Errorf("%w: empty object key in %q", ErrInvalidArchiveURL, archiveURL)
	}

	return key, nil
}
