package api

import (
	"context"
	"errors"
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

	obj, err := h.Objects.Open(r.Context(), row.S3Key, r.Header.Get("Range"))
	if err != nil {
		var apiErr smithy.APIError
		switch {
		case storage.IsNotFound(err):
			http.Error(w, "media object is missing", http.StatusNotFound)
		case errors.As(err, &apiErr) && apiErr.ErrorCode() == "InvalidRange":
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(row.FileLength, 10))
			http.Error(w, "range not satisfiable", http.StatusRequestedRangeNotSatisfiable)
		default:
			h.fail(w, "open media object", err)
		}
		return
	}
	defer func() { _ = obj.Body.Close() }()

	mime := row.Mimetype
	if mime == "" {
		mime = obj.ContentType
	}
	hdr := w.Header()
	if inlineType(mime) && r.URL.Query().Get("download") == "" {
		hdr.Set("Content-Type", mime)
		hdr.Set("Content-Disposition", "inline")
	} else {
		hdr.Set("Content-Type", "application/octet-stream")
		hdr.Set("Content-Disposition", "attachment")
	}
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	hdr.Set("Accept-Ranges", "bytes")
	hdr.Set("Cache-Control", "private, max-age=86400")
	hdr.Set("Content-Length", strconv.FormatInt(obj.ContentLength, 10))
	if obj.ETag != "" {
		hdr.Set("ETag", obj.ETag)
	}
	if !obj.LastModified.IsZero() {
		hdr.Set("Last-Modified", obj.LastModified.UTC().Format(http.TimeFormat))
	}
	if obj.ContentRange != "" {
		hdr.Set("Content-Range", obj.ContentRange)
		w.WriteHeader(http.StatusPartialContent)
	}
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, obj.Body)
}

func (h MediaFiles) fail(w http.ResponseWriter, what string, err error) {
	if h.Log != nil {
		h.Log.Error("serve media file", "step", what, "error", err)
	}
	http.Error(w, "internal error", http.StatusInternalServerError)
}
