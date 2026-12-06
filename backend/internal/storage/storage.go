// Package storage wraps the S3 client used for all object storage.
package storage

import (
	"context"
	"fmt"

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
