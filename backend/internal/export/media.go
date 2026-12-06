package export

import (
	"mime"
	"slices"
	"strings"
)

// mediaExt gives the file extension for the MIME types that WhatsApp uses.
// The standard library table lacks some of them or gives odd first choices.
var mediaExt = map[string]string{
	"image/jpeg":      ".jpg",
	"image/png":       ".png",
	"image/webp":      ".webp",
	"image/gif":       ".gif",
	"image/heic":      ".heic",
	"video/mp4":       ".mp4",
	"video/3gpp":      ".3gp",
	"video/quicktime": ".mov",
	"video/webm":      ".webm",
	"audio/ogg":       ".ogg",
	"audio/mpeg":      ".mp3",
	"audio/mp4":       ".m4a",
	"audio/aac":       ".aac",
	"audio/amr":       ".amr",
	"audio/opus":      ".opus",
	"application/pdf": ".pdf",
}

// MediaPath is the path of a media file inside the ZIP: media/ab/abcdef….jpg.
// All formats use the same file. sha is the lowercase hex of the SHA-256.
func MediaPath(sha, mimetype string) string {
	dir := "00"
	if len(sha) >= 2 {
		dir = sha[:2]
	}
	return "media/" + dir + "/" + sha + extFor(mimetype)
}

func extFor(mimetype string) string {
	base, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(mimetype)), ";")
	base = strings.TrimSpace(base)
	if e, ok := mediaExt[base]; ok {
		return e
	}
	if base != "" && base != "application/octet-stream" {
		if exts, err := mime.ExtensionsByType(base); err == nil && len(exts) > 0 {
			// The order of the list is not defined. Sort for a stable result.
			return slices.Min(exts)
		}
	}
	return ".bin"
}
