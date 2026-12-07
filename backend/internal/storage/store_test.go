package storage_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"sync"
	"testing"

	"github.com/aws/smithy-go"

	"github.com/dusansimic/wabkp/backend/internal/storage"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

func TestPutGetDeleteAndMissingObjects(t *testing.T) {
	store, prefix := storagetest.Store(t)
	ctx := context.Background()
	key := prefix + "a/b.bin"

	if err := store.Put(ctx, key, []byte("hello"), "text/plain"); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, key)
	if err != nil || string(got) != "hello" {
		t.Fatalf("get = %q, %v", got, err)
	}
	// An empty object is a valid object.
	if err := store.Put(ctx, prefix+"empty", nil, ""); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(ctx, prefix+"empty"); err != nil || len(got) != 0 {
		t.Errorf("empty object: %q, %v", got, err)
	}

	if err := store.Delete(ctx, key); err != nil {
		t.Fatal(err)
	}
	// A missing object: Get and Open say "not found", Delete does not fail.
	if _, err := store.Get(ctx, key); !storage.IsNotFound(err) {
		t.Errorf("get after delete: %v", err)
	}
	if _, err := store.Open(ctx, key, ""); !storage.IsNotFound(err) {
		t.Errorf("open after delete: %v", err)
	}
	if err := store.Delete(ctx, key); err != nil {
		t.Errorf("second delete: %v", err)
	}
}

func TestOpenRanges(t *testing.T) {
	store, prefix := storagetest.Store(t)
	ctx := context.Background()
	key := prefix + "range.bin"
	data := []byte("0123456789abcdefghij")
	if err := store.Put(ctx, key, data, "application/octet-stream"); err != nil {
		t.Fatal(err)
	}

	read := func(rng string) (*storage.ObjectBody, string) {
		t.Helper()
		ob, err := store.Open(ctx, key, rng)
		if err != nil {
			t.Fatalf("open %q: %v", rng, err)
		}
		defer func() { _ = ob.Body.Close() }()
		b, _ := io.ReadAll(ob.Body)
		return ob, string(b)
	}

	ob, body := read("")
	if body != string(data) || ob.Size != 20 || ob.ContentLength != 20 || ob.ContentRange != "" {
		t.Errorf("whole: %q %+v", body, ob)
	}
	ob, body = read("bytes=5-9")
	if body != "56789" || ob.Size != 20 || ob.ContentLength != 5 || ob.ContentRange != "bytes 5-9/20" {
		t.Errorf("range: %q %+v", body, ob)
	}
	_, body = read("bytes=15-")
	if body != "fghij" {
		t.Errorf("open range: %q", body)
	}
	_, body = read("bytes=-4")
	if body != "ghij" {
		t.Errorf("suffix range: %q", body)
	}
	// The end past the object is cut to the object size.
	_, body = read("bytes=18-100")
	if body != "ij" {
		t.Errorf("range past the end: %q", body)
	}

	// A range that starts after the end is an S3 InvalidRange error. The file
	// handlers rely on that error code.
	_, err := store.Open(ctx, key, "bytes=100-200")
	var apiErr smithy.APIError
	if !errors.As(err, &apiErr) || apiErr.ErrorCode() != "InvalidRange" {
		t.Errorf("range after the end: %v", err)
	}
	if storage.IsNotFound(err) {
		t.Error("InvalidRange must not look like not found")
	}
}

func TestListPagesAndStops(t *testing.T) {
	store, prefix := storagetest.Store(t)
	ctx := context.Background()

	var empty int
	if err := store.List(ctx, prefix+"nothing/", func([]storage.Object) error { empty++; return nil }); err != nil || empty != 0 {
		t.Fatalf("empty listing: %d pages, %v", empty, err)
	}

	// More than one page of 1000 keys.
	const n = 1003
	var wg sync.WaitGroup
	errs := make(chan error, n)
	sem := make(chan struct{}, 16)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			if err := store.Put(ctx, fmt.Sprintf("%slist/%04d", prefix, i), []byte{byte(i)}, ""); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	var pages, total int
	if err := store.List(ctx, prefix+"list/", func(page []storage.Object) error {
		pages++
		total += len(page)
		for _, o := range page {
			if o.Size != 1 || o.LastModified.IsZero() {
				t.Errorf("object entry: %+v", o)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if total != n || pages < 2 {
		t.Errorf("listed %d objects in %d pages, want %d in at least 2", total, pages, n)
	}

	// The error of the callback stops the walk and comes back unchanged.
	stop := errors.New("stop")
	calls := 0
	if err := store.List(ctx, prefix+"list/", func([]storage.Object) error { calls++; return stop }); !errors.Is(err, stop) || calls != 1 {
		t.Errorf("stop: err=%v after %d calls", err, calls)
	}
}

func TestUploadLargeAndCancelled(t *testing.T) {
	store, prefix := storagetest.Store(t)
	ctx := context.Background()

	// A body above the multipart threshold.
	data := make([]byte, 17<<20)
	_, _ = rand.Read(data)
	if err := store.Upload(ctx, prefix+"big.bin", bytes.NewReader(data), "application/octet-stream"); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, prefix+"big.bin")
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("big object differs: %v (len %d)", err, len(got))
	}

	// A reader that fails in the middle must not leave an object behind.
	failing := io.MultiReader(bytes.NewReader(data[:6<<20]), errReader{errors.New("source broke")})
	if err := store.UploadStream(ctx, prefix+"broken.bin", failing, ""); err == nil {
		t.Error("upload of a broken stream did not fail")
	}
	if _, err := store.Get(ctx, prefix+"broken.bin"); !storage.IsNotFound(err) {
		t.Errorf("a partial object exists: %v", err)
	}

	// A cancelled context stops the call.
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if err := store.Put(cctx, prefix+"cancelled", []byte("x"), ""); err == nil {
		t.Error("put with a cancelled context did not fail")
	}
}

type errReader struct{ err error }

func (r errReader) Read([]byte) (int, error) { return 0, r.err }

func TestIsNotFoundOnlyForMissingObjects(t *testing.T) {
	if storage.IsNotFound(nil) || storage.IsNotFound(errors.New("boom")) {
		t.Error("unrelated errors are not 'not found'")
	}
	if !storage.IsNotFound(&smithy.GenericAPIError{Code: "NoSuchKey"}) || !storage.IsNotFound(&smithy.GenericAPIError{Code: "NotFound"}) {
		t.Error("NoSuchKey and NotFound must be 'not found'")
	}
	if storage.IsNotFound(&smithy.GenericAPIError{Code: "AccessDenied"}) {
		t.Error("AccessDenied is not 'not found'")
	}
	// A wrapped error is found too (the store wraps with %w).
	if !storage.IsNotFound(fmt.Errorf("open: %w", &smithy.GenericAPIError{Code: "NoSuchKey"})) {
		t.Error("wrapped error")
	}
}

func TestBadBucketFails(t *testing.T) {
	store, prefix := storagetest.Store(t)
	other := *store
	other.Bucket = "no-such-bucket-" + fmt.Sprint(len(prefix))
	if err := other.Ping(context.Background()); err == nil {
		t.Error("ping of a missing bucket did not fail")
	}
	if err := other.Put(context.Background(), "k", []byte("x"), ""); err == nil {
		t.Error("put into a missing bucket did not fail")
	}
}
