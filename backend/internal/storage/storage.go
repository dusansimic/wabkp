// Package storage wraps the S3 client used for all object storage.
package storage

import (
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/dusansimic/wabkp/backend/internal/config"
)

// Store is an S3 client bound to one bucket.
type Store struct {
	Client *s3.Client
	Bucket string
}

// New builds the S3 client from the config.
//
// Checksums are set to "when required". The SDK default adds CRC checksums to
// every request. Some S3-compatible servers do not accept these.
func New(cfg *config.Config) *Store {
	client := s3.New(s3.Options{
		BaseEndpoint:               aws.String(cfg.S3Endpoint),
		Region:                     cfg.S3Region,
		UsePathStyle:               cfg.S3PathStyle,
		Credentials:                credentials.NewStaticCredentialsProvider(cfg.S3AccessKeyID, cfg.S3SecretAccessKey, ""),
		RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
	})
	return &Store{Client: client, Bucket: cfg.S3Bucket}
}

// Ping checks that the bucket exists and is reachable.
func (s *Store) Ping(ctx context.Context) error {
	if _, err := s.Client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: aws.String(s.Bucket)}); err != nil {
		return fmt.Errorf("head bucket %q: %w", s.Bucket, err)
	}
	return nil
}

// Put stores an object. The body is read from memory, so the object must be small
// enough for that. Large objects (media, exports) use the S3 upload manager.
func (s *Store) Put(ctx context.Context, key string, body []byte, contentType string) error {
	in := &s3.PutObjectInput{
		Bucket: aws.String(s.Bucket),
		Key:    aws.String(key),
		Body:   bytes.NewReader(body),
	}
	if contentType != "" {
		in.ContentType = aws.String(contentType)
	}
	if _, err := s.Client.PutObject(ctx, in); err != nil {
		return fmt.Errorf("put %q: %w", key, err)
	}
	return nil
}

// Get reads a whole object into memory.
func (s *Store) Get(ctx context.Context, key string) ([]byte, error) {
	out, err := s.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(key)})
	if err != nil {
		return nil, fmt.Errorf("get %q: %w", key, err)
	}
	defer func() { _ = out.Body.Close() }()
	data, err := io.ReadAll(out.Body)
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", key, err)
	}
	return data, nil
}

// Delete removes an object. A missing object is not an error.
func (s *Store) Delete(ctx context.Context, key string) error {
	if _, err := s.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(key)}); err != nil {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	return nil
}
