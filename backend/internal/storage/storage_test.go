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
	"github.com/dusansimic/wabkp/backend/internal/testenv"
)

// Runs against the Garage dev daemon. Skipped when the config is not in the environment.
func TestRoundTripAgainstGarage(t *testing.T) {
	if os.Getenv("WABKP_S3_ENDPOINT") == "" {
		testenv.Missing(t, "WABKP_S3_ENDPOINT is not set (run through mise)")
	}
	cfg, err := config.Load()
	if err != nil {
		testenv.Missing(t, "config incomplete: %v", err)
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

// UploadStream reads a stream that is made while it is read (a pipe) and
// stores it as a multipart object (13 MiB is 3 parts of 5 MiB).
func TestUploadStreamFromPipe(t *testing.T) {
	if os.Getenv("WABKP_S3_ENDPOINT") == "" {
		testenv.Missing(t, "WABKP_S3_ENDPOINT is not set (run through mise)")
	}
	cfg, err := config.Load()
	if err != nil {
		testenv.Missing(t, "config incomplete: %v", err)
	}
	ctx := context.Background()
	store := New(cfg)
	key := "test/stream-" + t.Name()
	t.Cleanup(func() { _ = store.Delete(ctx, key) })

	want := make([]byte, 13<<20+123)
	for i := range want {
		want[i] = byte(i * 7)
	}
	pr, pw := io.Pipe()
	go func() {
		for off := 0; off < len(want); off += 100_000 {
			if _, err := pw.Write(want[off:min(off+100_000, len(want))]); err != nil {
				return
			}
		}
		_ = pw.Close()
	}()
	if err := store.UploadStream(ctx, key, pr, "application/zip"); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, key)
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("stored object differs: %v", err)
	}

	// An error of the writer aborts the upload. No object is left.
	pr, pw = io.Pipe()
	failKey := key + "-failed"
	go func() {
		_, _ = pw.Write(make([]byte, 7<<20))
		_ = pw.CloseWithError(io.ErrUnexpectedEOF)
	}()
	if err := store.UploadStream(ctx, failKey, pr, ""); err == nil {
		t.Fatal("want an error")
	}
	if _, err := store.Get(ctx, failKey); !IsNotFound(err) {
		t.Errorf("the failed upload left an object: %v", err)
	}
}
