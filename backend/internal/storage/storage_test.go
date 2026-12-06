package storage

import (
	"bytes"
	"context"
	"io"
	"os"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/dusansimic/wabkp/backend/internal/config"
)

// Runs against the Garage dev daemon. Skipped when the config is not in the environment.
func TestRoundTripAgainstGarage(t *testing.T) {
	if os.Getenv("WABKP_S3_ENDPOINT") == "" {
		t.Skip("WABKP_S3_ENDPOINT is not set (run through mise)")
	}
	cfg, err := config.Load()
	if err != nil {
		t.Skipf("config incomplete: %v", err)
	}
	ctx := context.Background()
	store := New(cfg)
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("ping: %v", err)
	}

	key := aws.String("test/roundtrip.txt")
	body := []byte("hello garage")
	if _, err := store.Client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(store.Bucket), Key: key, Body: bytes.NewReader(body),
	}); err != nil {
		t.Fatalf("put: %v", err)
	}
	t.Cleanup(func() {
		_, _ = store.Client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(store.Bucket), Key: key})
	})
	out, err := store.Client.GetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(store.Bucket), Key: key})
	if err != nil {
		t.Fatalf("get: %v", err)
	}
	defer func() { _ = out.Body.Close() }()
	got, _ := io.ReadAll(out.Body)
	if !bytes.Equal(got, body) {
		t.Errorf("got %q", got)
	}
}
