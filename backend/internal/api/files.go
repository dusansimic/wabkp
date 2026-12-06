package api

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/aws/smithy-go"
	"github.com/jackc/pgx/v5"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/storage"
)

// ObjectOpener opens objects of the S3 storage. storage.Store does.
type ObjectOpener interface {
	Open(ctx context.Context, key, rangeHeader string) (*storage.ObjectBody, error)
}

// MediaFiles serves GET /files/media/{id}: a stored media file, streamed from
// S3, with Range support. Wrap it with auth.RequireSession.
type MediaFiles struct {
	Queries *sqlcgen.Queries
	Objects ObjectOpener
	Log     *slog.Logger
}

// inlineTypes are shown by the browser inside the page. Everything else is a
// download: files of other types (HTML, SVG) could run script on our origin.
func inlineType(mime string) bool {
	mime = strings.ToLower(strings.TrimSpace(strings.SplitN(mime, ";", 2)[0]))
	switch {
	case mime == "image/svg+xml":
		return false
	case strings.HasPrefix(mime, "image/"), strings.HasPrefix(mime, "video/"), strings.HasPrefix(mime, "audio/"):
		return true
	}
	return mime == "application/pdf"
}

func (h MediaFiles) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	row, err := h.Queries.GetMedia(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		h.fail(w, "get media row", err)
		return
	}
	if row.State != "stored" || row.S3Key == "" {
		http.Error(w, "media file is not stored", http.StatusNotFound)
		return
	}

	mime := row.Mimetype
	hdr := http.Header{}
	if inlineType(mime) && r.URL.Query().Get("download") == "" {
		hdr.Set("Content-Type", mime)
		hdr.Set("Content-Disposition", "inline")
	} else {
		hdr.Set("Content-Type", "application/octet-stream")
		hdr.Set("Content-Disposition", "attachment")
	}
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	hdr.Set("Cache-Control", "private, max-age=86400")
	serveObject(w, r, h.Objects, row.S3Key, row.FileLength, hdr, h.Log)
}

func (h MediaFiles) fail(w http.ResponseWriter, what string, err error) {
	if h.Log != nil {
		h.Log.Error("serve media file", "step", what, "error", err)
	}
	http.Error(w, "internal error", http.StatusInternalServerError)
}

// serveObject streams an S3 object as the answer to a GET or HEAD request,
// with Range support. hdr has the headers of the answer (type, disposition,
// cache). The function adds the length, range and validator headers.
// size is the expected size, used for the answer to an invalid range.
func serveObject(w http.ResponseWriter, r *http.Request, objects ObjectOpener, key string, size int64, hdr http.Header, log *slog.Logger) {
	obj, err := objects.Open(r.Context(), key, r.Header.Get("Range"))
	if err != nil {
		var apiErr smithy.APIError
		switch {
		case storage.IsNotFound(err):
			http.Error(w, "file object is missing", http.StatusNotFound)
		case errors.As(err, &apiErr) && apiErr.ErrorCode() == "InvalidRange":
			if size > 0 {
				w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(size, 10))
			}
			http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		default:
			if log != nil {
				log.Error("open object", "key", key, "error", err)
			}
			http.Error(w, "internal error", http.StatusInternalServerError)
		}
		return
	}
	defer func() { _ = obj.Body.Close() }()

	out := w.Header()
	for k, v := range hdr {
		out[k] = v
	}
	out.Set("Accept-Ranges", "bytes")
	out.Set("Content-Length", strconv.FormatInt(obj.ContentLength, 10))
	if obj.ETag != "" {
		out.Set("ETag", obj.ETag)
	}
	if !obj.LastModified.IsZero() {
		out.Set("Last-Modified", obj.LastModified.UTC().Format(http.TimeFormat))
	}
	if obj.ContentRange != "" {
		out.Set("Content-Range", obj.ContentRange)
		w.WriteHeader(http.StatusPartialContent)
	}
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, obj.Body)
}

// ExportFiles serves GET /files/exports/{id}: the ZIP of a finished export,
// streamed from S3, with Range support (downloads can resume). Wrap it with
// auth.RequireSession.
type ExportFiles struct {
	Queries *sqlcgen.Queries
	Objects ObjectOpener
	Log     *slog.Logger
}

func (h ExportFiles) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	row, err := h.Queries.GetExport(r.Context(), id)
	if errors.Is(err, pgx.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		if h.Log != nil {
			h.Log.Error("get export row", "error", err)
		}
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if row.State != "done" || row.S3Key == "" {
		http.Error(w, "export is not ready", http.StatusNotFound)
		return
	}
	hdr := http.Header{}
	hdr.Set("Content-Type", "application/zip")
	hdr.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="wabkp-export-%s-%d.zip"`, row.CreatedAt.Time.UTC().Format("2006-01-02"), row.ID))
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Cache-Control", "private, no-store")
	serveObject(w, r, h.Objects, row.S3Key, row.Size, hdr, h.Log)
}
