package export

import (
	"archive/zip"
	"context"
	"io"
	"strconv"
	"testing"

	"github.com/dusansimic/wabkp/backend/internal/storage"
)

// zipLister is a ZIP that is read with range requests, so a test can open a
// ZIP of gigabytes.
type zipLister struct {
	*zip.Reader
}

type rangeReader struct {
	store *storage.Store
	key   string
	size  int64
	t     *testing.T
}

func (r *rangeReader) ReadAt(p []byte, off int64) (int, error) {
	if off >= r.size {
		return 0, io.EOF
	}
	end := min(off+int64(len(p)), r.size) - 1
	obj, err := r.store.Open(context.Background(), r.key, "bytes="+strconv.FormatInt(off, 10)+"-"+strconv.FormatInt(end, 10))
	if err != nil {
		return 0, err
	}
	defer func() { _ = obj.Body.Close() }()
	n, err := io.ReadFull(obj.Body, p[:end-off+1])
	if err == nil && int64(n) < int64(len(p)) {
		err = io.EOF
	}
	return n, err
}

func newZipLister(t *testing.T, e *svcEnv, key string) *zipLister {
	t.Helper()
	obj, err := e.store.Open(context.Background(), key, "bytes=0-0")
	if err != nil {
		t.Fatal(err)
	}
	size := obj.Size
	_ = obj.Body.Close()
	zr, err := zip.NewReader(&rangeReader{store: e.store, key: key, size: size, t: t}, size)
	if err != nil {
		t.Fatal(err)
	}
	return &zipLister{zr}
}
