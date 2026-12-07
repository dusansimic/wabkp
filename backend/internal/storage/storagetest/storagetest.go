// Package storagetest gives tests an S3 store on the dev Garage daemon.
package storagetest

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/dusansimic/wabkp/backend/internal/config"
	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/testenv"
)

// Store returns the store and a key prefix that is unique for the test. Every
// key of the test must start with the prefix. The objects under the prefix are
// deleted when the test ends. The test is skipped if S3 is not configured.
func Store(t *testing.T) (*storage.Store, string) {
	t.Helper()
	if os.Getenv("WABKP_S3_ENDPOINT") == "" {
		testenv.Missing(t, "WABKP_S3_ENDPOINT is not set (run through mise)")
	}
	cfg, err := config.Load()
	if err != nil {
		testenv.Missing(t, "config incomplete: %v", err)
	}
	store := storage.New(cfg)
	ctx := context.Background()
	if err := store.Ping(ctx); err != nil {
		t.Fatalf("S3 is not reachable: %v", err)
	}
	prefix := fmt.Sprintf("test-%d/", time.Now().UnixNano())
	t.Cleanup(func() {
		pager := s3.NewListObjectsV2Paginator(store.Client, &s3.ListObjectsV2Input{Bucket: aws.String(store.Bucket), Prefix: aws.String(prefix)})
		for pager.HasMorePages() {
			page, err := pager.NextPage(ctx)
			if err != nil {
				return
			}
			for _, o := range page.Contents {
				_ = store.Delete(ctx, aws.ToString(o.Key))
			}
		}
	})
	return store, prefix
}

// Keys lists the keys under the prefix.
func Keys(t *testing.T, store *storage.Store, prefix string) []string {
	t.Helper()
	var keys []string
	pager := s3.NewListObjectsV2Paginator(store.Client, &s3.ListObjectsV2Input{Bucket: aws.String(store.Bucket), Prefix: aws.String(prefix)})
	for pager.HasMorePages() {
		page, err := pager.NextPage(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range page.Contents {
			keys = append(keys, aws.ToString(o.Key))
		}
	}
	return keys
}
