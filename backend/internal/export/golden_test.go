package export

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/")

var fixedNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

// buildZip runs a build against the fixture and opens the ZIP.
func buildZip(t *testing.T, store *memStore, p Params) (*zip.Reader, Progress) {
	t.Helper()
	b := &Builder{Store: store, Objects: store, Now: func() time.Time { return fixedNow }, BatchSize: 4}
	var buf bytes.Buffer
	prog, err := b.Build(context.Background(), p, &buf)
	if err != nil {
		t.Fatal(err)
	}
	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	return zr, prog
}

func entries(zr *zip.Reader) map[string]*zip.File {
	out := map[string]*zip.File{}
	for _, f := range zr.File {
		out[f.Name] = f
	}
	return out
}

func readEntry(t *testing.T, f *zip.File) []byte {
	t.Helper()
	rc, err := f.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rc.Close() }()
	b, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// checkGolden compares the text entries of the ZIP with testdata/golden/{name}.
// With -update it writes them.
func checkGolden(t *testing.T, name string, zr *zip.Reader) {
	t.Helper()
	root := filepath.Join("testdata", "golden", name)
	var textNames []string
	for _, f := range zr.File {
		if !strings.HasPrefix(f.Name, "media/") {
			textNames = append(textNames, f.Name)
		}
	}
	if *update {
		if err := os.RemoveAll(root); err != nil {
			t.Fatal(err)
		}
		for _, n := range textNames {
			path := filepath.Join(root, filepath.FromSlash(n))
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, readEntry(t, entries(zr)[n]), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		return
	}
	var want []string
	err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() {
			rel, _ := filepath.Rel(root, path)
			want = append(want, filepath.ToSlash(rel))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("read golden files (run with -update to make them): %v", err)
	}
	sort.Strings(want)
	sort.Strings(textNames)
	if !slices.Equal(want, textNames) {
		t.Fatalf("ZIP text entries differ from the golden files\n got: %v\nwant: %v", textNames, want)
	}
	for _, n := range want {
		golden, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(n)))
		if err != nil {
			t.Fatal(err)
		}
		if got := readEntry(t, entries(zr)[n]); !bytes.Equal(got, golden) {
			t.Errorf("%s differs from the golden file (run with -update to see the diff in git)\n--- got ---\n%s", n, firstDiff(got, golden))
		}
	}
}

func firstDiff(got, want []byte) string {
	g, w := strings.Split(string(got), "\n"), strings.Split(string(want), "\n")
	for i := range g {
		if i >= len(w) || g[i] != w[i] {
			wl := "<end>"
			if i < len(w) {
				wl = w[i]
			}
			return "line " + itoa(i+1) + ":\n got: " + g[i] + "\nwant: " + wl
		}
	}
	return "got is shorter than want"
}

func itoa(i int) string { return strconv.Itoa(i) }

func allFormats() []Format { return []Format{FormatHTML, FormatJSON, FormatTXT} }

func TestGoldenAllFormats(t *testing.T) {
	store := fixtureStore()
	zr, prog := buildZip(t, store, Params{Chats: fixtureChats(), Formats: allFormats(), ContentKinds: 255})
	checkGolden(t, "all", zr)

	// Media: stored once, with Store, at the same path for all formats.
	files := entries(zr)
	wantMedia := map[string]string{
		"media/aa/" + shaPhoto + ".jpg":  "PHOTO-BYTES",
		"media/bb/" + shaVoice + ".ogg":  "VOICE-OGG",
		"media/cc/" + shaVideo + ".mp4":  "VIDEO-MP4",
		"media/dd/" + shaDoc + ".pdf":    "PDF-BYTE",
		"media/ee/" + shaStick + ".webp": "STICKER!",
	}
	n := 0
	for name, f := range files {
		if !strings.HasPrefix(name, "media/") {
			if f.Method != zip.Deflate {
				t.Errorf("%s: method %d, want Deflate", name, f.Method)
			}
			continue
		}
		n++
		want, ok := wantMedia[name]
		if !ok {
			t.Errorf("unexpected media entry %s", name)
			continue
		}
		if f.Method != zip.Store {
			t.Errorf("%s: method %d, want Store", name, f.Method)
		}
		if got := string(readEntry(t, f)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	if n != len(wantMedia) {
		t.Errorf("%d media entries, want %d", n, len(wantMedia))
	}
	if prog.Media != int64(len(wantMedia)) || prog.ChatsDone != 2 {
		t.Errorf("progress = %+v", prog)
	}
	if prog.Messages != 21 { // base messages of the fixture, counted once
		t.Errorf("messages = %d, want 21", prog.Messages)
	}
	// A media file is copied once, even when three formats refer to it.
	// Each chat is read: 1 index pass + 1 media pass + 3 format passes.
	if store.streamed != 5+4 { // chat 1: 5 passes, chat 2 (empty): index pass, no media pass, 3 formats
		t.Errorf("StreamChat called %d times", store.streamed)
	}
}

func TestGoldenSingleFormats(t *testing.T) {
	for _, f := range allFormats() {
		t.Run(string(f), func(t *testing.T) {
			zr, _ := buildZip(t, fixtureStore(), Params{Chats: fixtureChats()[:1], Formats: []Format{f}, ContentKinds: 255})
			checkGolden(t, "only-"+string(f), zr)
		})
	}
}

func TestFilterKindsAndRange(t *testing.T) {
	// Only text and photos: no voice, video, document, sticker files.
	zr, _ := buildZip(t, fixtureStore(), Params{
		Chats: fixtureChats()[:1], Formats: []Format{FormatTXT}, ContentKinds: 1<<0 | 1<<1,
	})
	for name := range entries(zr) {
		if strings.HasPrefix(name, "media/") && !strings.HasSuffix(name, ".jpg") {
			t.Errorf("unwanted media %s", name)
		}
	}
	txt := string(readEntry(t, entries(zr)["chats/weekend-trip-1/chat.txt"]))
	if strings.Contains(txt, "Packing list") || strings.Contains(txt, "Drive there") {
		t.Errorf("document and video must be left out:\n%s", txt)
	}
	if !strings.Contains(txt, "The cabin") {
		t.Errorf("photo is missing:\n%s", txt)
	}

	// Date range: only December 6. The edit of M01 (in November) is not needed.
	// The poll votes and the deletion (also on Dec 6) apply.
	zr, prog := buildZip(t, fixtureStore(), Params{
		Chats: fixtureChats()[:1], Formats: []Format{FormatTXT}, ContentKinds: 255,
		From: time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC), To: time.Date(2026, 12, 6, 23, 59, 59, 0, time.UTC),
	})
	txt = string(readEntry(t, entries(zr)["chats/weekend-trip-1/chat.txt"]))
	if strings.Contains(txt, "Good morning") || strings.Contains(txt, "Hi all") || strings.Contains(txt, "Packing list") {
		t.Errorf("messages outside the range:\n%s", txt)
	}
	if !strings.Contains(txt, "Mountain Cabin") || !strings.Contains(txt, "(2 voted)") || !strings.Contains(txt, "<This message was deleted>") {
		t.Errorf("messages in the range are missing or not merged:\n%s", txt)
	}
	if prog.Messages != 7 {
		t.Errorf("messages = %d, want 7", prog.Messages)
	}
}

func TestReactionAfterRangeStillApplies(t *testing.T) {
	// Reactions of Nov 29 on M03 (Nov 28). The range ends on Nov 28, the reaction is later.
	zr, _ := buildZip(t, fixtureStore(), Params{
		Chats: fixtureChats()[:1], Formats: []Format{FormatTXT}, ContentKinds: 255,
		To: time.Date(2026, 11, 28, 23, 59, 59, 0, time.UTC),
	})
	txt := string(readEntry(t, entries(zr)["chats/weekend-trip-1/chat.txt"]))
	if !strings.Contains(txt, "😍 Carol") && !strings.Contains(txt, "😍 +381603333333, Alice Smith") {
		t.Errorf("reaction after the range is missing:\n%s", txt)
	}
}

func TestNoJavaScriptInHTML(t *testing.T) {
	zr, _ := buildZip(t, fixtureStore(), Params{Chats: fixtureChats(), Formats: []Format{FormatHTML}, ContentKinds: 255})
	n := 0
	for name, f := range entries(zr) {
		if !strings.HasSuffix(name, ".html") {
			continue
		}
		n++
		body := strings.ToLower(string(readEntry(t, f)))
		for _, bad := range []string{"<script", "javascript:", " onerror=", " onclick=", " onload="} {
			if strings.Contains(body, bad) {
				t.Errorf("%s contains %q", name, bad)
			}
		}
	}
	if n != 3 { // index + 2 monthly pages
		t.Errorf("%d html files, want 3", n)
	}
	// The user text with a script tag must be escaped.
	page := string(readEntry(t, entries(zr)["chats/weekend-trip-1/2026-12.html"]))
	if !strings.Contains(page, "&lt;script&gt;alert(&#39;x&#39;)&lt;/script&gt;") {
		t.Errorf("script text is not escaped")
	}
}

func TestMissingMediaMarked(t *testing.T) {
	zr, _ := buildZip(t, fixtureStore(), Params{Chats: fixtureChats()[:1], Formats: allFormats(), ContentKinds: 255})
	files := entries(zr)
	txt := string(readEntry(t, files["chats/weekend-trip-1/chat.txt"]))
	if got := strings.Count(txt, MediaMissingText); got != 3 { // no row, failed, object gone
		t.Errorf("%d missing markers in TXT, want 3", got)
	}
	page := string(readEntry(t, files["chats/weekend-trip-1/2026-12.html"]))
	if got := strings.Count(page, "&lt;media not available&gt;"); got != 2 {
		t.Errorf("%d missing markers in the December page, want 2", got)
	}
	js := string(readEntry(t, files["chats/weekend-trip-1/messages.json"]))
	if !strings.Contains(js, `"available":false`) {
		t.Errorf("JSON has no unavailable media")
	}
}

func TestBuildErrors(t *testing.T) {
	b := &Builder{Store: fixtureStore(), Objects: fixtureStore()}
	var buf bytes.Buffer
	for name, p := range map[string]Params{
		"no chats":   {Formats: allFormats()},
		"no formats": {Chats: fixtureChats()},
		"bad format": {Chats: fixtureChats(), Formats: []Format{"pdf"}},
	} {
		if _, err := b.Build(context.Background(), p, &buf); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestProgressCallbackStops(t *testing.T) {
	store := fixtureStore()
	stop := io.ErrClosedPipe
	b := &Builder{Store: store, Objects: store, OnProgress: func(Progress) error { return stop }}
	_, err := b.Build(context.Background(), Params{Chats: fixtureChats(), Formats: allFormats(), ContentKinds: 255}, io.Discard)
	if !errors.Is(err, stop) {
		t.Errorf("err = %v, want the error of the callback", err)
	}
}

func TestContextCancel(t *testing.T) {
	store := fixtureStore()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	b := &Builder{Store: store, Objects: store}
	if _, err := b.Build(ctx, Params{Chats: fixtureChats(), Formats: allFormats(), ContentKinds: 255}, io.Discard); err == nil {
		t.Error("want an error for a canceled context")
	}
}

// The times of the files use the zone of the export: TXT and HTML show the
// local time, JSON keeps RFC 3339 with the offset.
func TestExportTimeZone(t *testing.T) {
	loc, err := LoadZone("Asia/Tokyo") // UTC+9, no daylight saving
	if err != nil {
		t.Fatal(err)
	}
	utc, _ := buildZip(t, fixtureStore(), Params{Chats: fixtureChats()[:1], Formats: allFormats(), ContentKinds: 255})
	tokyo, _ := buildZip(t, fixtureStore(), Params{Chats: fixtureChats()[:1], Formats: allFormats(), ContentKinds: 255, Location: loc})
	read := func(zr *zip.Reader, name string) string {
		t.Helper()
		for _, f := range zr.File {
			if f.Name == name {
				rc, err := f.Open()
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = rc.Close() }()
				b, _ := io.ReadAll(rc)
				return string(b)
			}
		}
		t.Fatalf("%s is not in the ZIP", name)
		return ""
	}
	msgs := "chats/weekend-trip-1/messages.json"
	if j := read(tokyo, msgs); !strings.Contains(j, "+09:00") || strings.Contains(read(utc, msgs), "+09:00") {
		t.Errorf("JSON times do not carry the zone offset:\n%.300s", j)
	}
	if !strings.Contains(read(utc, msgs), `"ts":"2026-11-28T09:00:`) && !strings.Contains(read(utc, msgs), `"ts": "2026-11-28T09:00:`) {
		t.Logf("UTC JSON sample: %.200s", read(utc, msgs))
	}
	if txt := read(tokyo, "chats/weekend-trip-1/chat.txt"); txt == read(utc, "chats/weekend-trip-1/chat.txt") {
		t.Error("TXT times did not change with the zone")
	}
	if !strings.Contains(read(tokyo, "README.txt"), "Asia/Tokyo") || !strings.Contains(read(tokyo, "index.html"), "Asia/Tokyo") {
		t.Error("README and index do not name the zone")
	}
	if _, err := LoadZone("Not/AZone"); err == nil {
		t.Error("an unknown zone was accepted")
	}
	if _, err := LoadZone("Local"); err == nil {
		t.Error("Local was accepted")
	}
}
