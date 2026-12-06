package client

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

const S3ClientName = "s3"

var (
	ErrEmptyBucket   = errors.New("bucket name cannot be empty")
	ErrEmptyKey      = errors.New("object key cannot be empty")
	ErrEmptyEndpoint = errors.New("endpoint cannot be empty")
)

type s3Client struct {
	svc          *s3.Client
	tracer       trace.Tracer
	BaseEndpoint string
	Region       string
}

type S3ClientConfig struct {
	BaseEndpoint string
	Region       string
}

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

func (s *s3Client) UploadFile(ctx context.Context, bucketName string, key string, file io.Reader) (err error) {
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
