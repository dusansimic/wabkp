// Package storage wraps the S3 client used for all object storage.
package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/transfermanager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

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

// Upload stores an object from a reader of any size. Large bodies go as a
// multipart upload (transfer manager), so memory stays bounded. Use it for
// media files.
func (s *Store) Upload(ctx context.Context, key string, body io.Reader, contentType string) error {
	return s.upload(ctx, key, body, contentType, nil)
}

// Sizes of UploadStream. At most about 4 parts are in memory: 4 x 5 MiB.
const (
	streamPartSize    = 5 << 20 // the smallest part size that S3 accepts
	streamConcurrency = 2
)

// UploadStream is Upload for a long stream that is made while it is read (an
// export ZIP). It uses small parts and few parallel requests, so the upload
// needs about 20 MiB of memory. The stream is slower than the network anyway.
func (s *Store) UploadStream(ctx context.Context, key string, body io.Reader, contentType string) error {
	return s.upload(ctx, key, body, contentType, func(o *transfermanager.Options) {
		o.PartSizeBytes = streamPartSize
		o.MultipartUploadThreshold = streamPartSize
		o.Concurrency = streamConcurrency
	})
}

func (s *Store) upload(ctx context.Context, key string, body io.Reader, contentType string, mod func(*transfermanager.Options)) error {
	tm := transfermanager.New(s.Client, func(o *transfermanager.Options) {
		// Some S3-compatible servers do not accept the default checksums.
		o.RequestChecksumCalculation = aws.RequestChecksumCalculationWhenRequired
		o.DisableChecksumValidation = true
		if mod != nil {
			mod(o)
		}
	})
	in := &transfermanager.UploadObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(key), Body: body}
	if contentType != "" {
		in.ContentType = aws.String(contentType)
	}
	if _, err := tm.UploadObject(ctx, in); err != nil {
		return fmt.Errorf("upload %q: %w", key, err)
	}
	return nil
}

// ObjectBody is an open object (a part of it, if a range was requested).
type ObjectBody struct {
	Body io.ReadCloser
	// Size is the full size of the object.
	Size int64
	// ContentLength is the number of bytes in Body.
	ContentLength int64
	ContentType   string
	// ContentRange is the Content-Range header value for a range answer, else empty.
	ContentRange string
	ETag         string
	LastModified time.Time
}

// Open starts a read of an object. rangeHeader is an HTTP Range header value
// ("bytes=0-99") or empty for the whole object. The caller closes Body.
func (s *Store) Open(ctx context.Context, key, rangeHeader string) (*ObjectBody, error) {
	in := &s3.GetObjectInput{Bucket: aws.String(s.Bucket), Key: aws.String(key)}
	if rangeHeader != "" {
		in.Range = aws.String(rangeHeader)
	}
	out, err := s.Client.GetObject(ctx, in)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", key, err)
	}
	ob := &ObjectBody{
		Body:          out.Body,
		ContentLength: aws.ToInt64(out.ContentLength),
		ContentType:   aws.ToString(out.ContentType),
		ContentRange:  aws.ToString(out.ContentRange),
		ETag:          aws.ToString(out.ETag),
		LastModified:  aws.ToTime(out.LastModified),
	}
	ob.Size = ob.ContentLength
	if ob.ContentRange != "" {
		// Format: bytes 0-99/1234
		if _, total, ok := strings.Cut(ob.ContentRange, "/"); ok {
			if n, err := strconv.ParseInt(total, 10, 64); err == nil {
				ob.Size = n
			}
		}
	}
	return ob, nil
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

// Object is an entry of a listing.
type Object struct {
	Key          string
	Size         int64
	LastModified time.Time
}

// List walks all objects under a prefix. fn gets one page (up to 1000
// objects) at a time. An error of fn stops the walk and is returned.
func (s *Store) List(ctx context.Context, prefix string, fn func(page []Object) error) error {
	pager := s3.NewListObjectsV2Paginator(s.Client, &s3.ListObjectsV2Input{Bucket: aws.String(s.Bucket), Prefix: aws.String(prefix)})
	for pager.HasMorePages() {
		out, err := pager.NextPage(ctx)
		if err != nil {
			return fmt.Errorf("list %q: %w", prefix, err)
		}
		page := make([]Object, 0, len(out.Contents))
		for _, o := range out.Contents {
			page = append(page, Object{Key: aws.ToString(o.Key), Size: aws.ToInt64(o.Size), LastModified: aws.ToTime(o.LastModified)})
		}
		if len(page) == 0 {
			continue
		}
		if err := fn(page); err != nil {
			return err
		}
	}
	return nil
}

// IsNotFound tells if the error says that the object does not exist.
func IsNotFound(err error) bool {
	var nsk *types.NoSuchKey
	if errors.As(err, &nsk) {
		return true
	}
	var nf *types.NotFound
	if errors.As(err, &nf) {
		return true
	}
	var api smithy.APIError
	if errors.As(err, &api) {
		return api.ErrorCode() == "NoSuchKey" || api.ErrorCode() == "NotFound"
	}
	return false
}
