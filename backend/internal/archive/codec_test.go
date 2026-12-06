package archive_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waWeb"
	"google.golang.org/protobuf/proto"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/archive/archivetest"
)

func newCodec(t testing.TB) *archive.Codec {
	t.Helper()
	c, err := archive.NewCodec()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func trainDict(t testing.TB, msgs []*archivev1.ArchivedMessage, dbID int64) []byte {
	t.Helper()
	d, err := archive.TrainDict(archivetest.Records(msgs), dbID)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func segmentOf(t testing.TB, msgs []*archivev1.ArchivedMessage) []byte {
	t.Helper()
	b, err := proto.Marshal(&archivev1.Segment{Messages: msgs})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestCodecRoundTrip(t *testing.T) {
	msgs := archivetest.Messages(archivetest.Options{Messages: 500, Seed: 1, Thumbnails: true, Group: true})
	raw := segmentOf(t, msgs)
	c := newCodec(t)
	dict := trainDict(t, msgs, 1)
	if err := c.AddDict(1, dict); err != nil {
		t.Fatal(err)
	}
	for _, dictID := range []uint32{0, 1} {
		blob, err := c.Encode(dictID, raw)
		if err != nil {
			t.Fatal(err)
		}
		h, err := archive.ParseHeader(blob)
		if err != nil {
			t.Fatal(err)
		}
		if h.DictID != dictID || (dictID != 0) != (h.Flags&archive.FlagDict != 0) {
			t.Errorf("header = %+v for dict %d", h, dictID)
		}
		got, err := c.Decode(blob)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, raw) {
			t.Fatalf("dict %d: decoded segment differs", dictID)
		}
	}
}

func TestCodecCorruption(t *testing.T) {
	msgs := archivetest.Messages(archivetest.Options{Messages: 300, Seed: 2})
	raw := segmentOf(t, msgs)
	c := newCodec(t)
	blob, err := c.Encode(0, raw)
	if err != nil {
		t.Fatal(err)
	}
	dictBlob := func() (*archive.Codec, []byte) {
		c2 := newCodec(t)
		if err := c2.AddDict(5, trainDict(t, msgs, 5)); err != nil {
			t.Fatal(err)
		}
		b, err := c2.Encode(5, raw)
		if err != nil {
			t.Fatal(err)
		}
		return c2, b
	}

	mutate := func(f func(b []byte) []byte) []byte {
		return f(append([]byte(nil), blob...))
	}
	tests := []struct {
		name string
		blob []byte
		want error
	}{
		{"bad magic", mutate(func(b []byte) []byte { b[0] = 'X'; return b }), archive.ErrBadMagic},
		{"bad version", mutate(func(b []byte) []byte { b[4] = 9; return b }), archive.ErrBadVersion},
		{"encrypted flag", mutate(func(b []byte) []byte { b[5] = archive.FlagEncrypted; return b }), archive.ErrEncrypted},
		{"empty", nil, archive.ErrTruncated},
		{"short header", blob[:7], archive.ErrTruncated},
		{"header only", blob[:12], archive.ErrCorrupt},
		{"truncated frame", blob[:len(blob)/2], archive.ErrCorrupt},
		{"truncated checksum", blob[:len(blob)-2], archive.ErrCorrupt},
		{"flipped payload bit", mutate(func(b []byte) []byte { b[len(b)/2] ^= 0x01; return b }), archive.ErrCorrupt},
		{"flipped checksum", mutate(func(b []byte) []byte { b[len(b)-1] ^= 0xff; return b }), archive.ErrCorrupt},
		{"dict id without flag", mutate(func(b []byte) []byte { binary.LittleEndian.PutUint32(b[8:], 3); return b }), archive.ErrCorrupt},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := c.Decode(tt.blob)
			if !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}

	t.Run("unknown dictionary", func(t *testing.T) {
		_, b := dictBlob()
		if _, err := c.Decode(b); !errors.Is(err, archive.ErrUnknownDict) {
			t.Errorf("error = %v, want ErrUnknownDict", err)
		}
	})
	t.Run("wrong dictionary under the same ID", func(t *testing.T) {
		_, b := dictBlob()
		other := newCodec(t)
		if err := other.AddDict(5, trainDict(t, archivetest.Messages(archivetest.Options{Messages: 300, Seed: 99}), 6)); err != nil {
			t.Fatal(err)
		}
		if _, err := other.Decode(b); !errors.Is(err, archive.ErrCorrupt) {
			t.Errorf("error = %v, want ErrCorrupt", err)
		}
	})
	t.Run("flag cleared on a dictionary frame", func(t *testing.T) {
		c2, b := dictBlob()
		b[5], b[8] = 0, 0
		if _, err := c2.Decode(b); !errors.Is(err, archive.ErrCorrupt) {
			t.Errorf("error = %v, want ErrCorrupt", err)
		}
	})
	t.Run("encode with unknown dictionary", func(t *testing.T) {
		if _, err := c.Encode(77, raw); !errors.Is(err, archive.ErrUnknownDict) {
			t.Errorf("error = %v, want ErrUnknownDict", err)
		}
	})
}

func TestCodecManyDictionaries(t *testing.T) {
	c := newCodec(t)
	type item struct {
		blob []byte
		raw  []byte
	}
	var items []item
	for id := uint32(1); id <= 3; id++ {
		msgs := archivetest.Messages(archivetest.Options{Messages: 400, Seed: uint64(id) * 11})
		if err := c.AddDict(id, trainDict(t, msgs, int64(id))); err != nil {
			t.Fatal(err)
		}
		raw := segmentOf(t, msgs)
		blob, err := c.Encode(id, raw)
		if err != nil {
			t.Fatal(err)
		}
		items = append(items, item{blob, raw})
	}
	// Adding another dictionary later keeps the old ones working.
	if err := c.AddDict(4, trainDict(t, archivetest.Messages(archivetest.Options{Messages: 400, Seed: 5}), 4)); err != nil {
		t.Fatal(err)
	}
	if err := c.AddDict(1, []byte("not a dictionary")); err == nil {
		t.Error("AddDict accepted bad data")
	}
	for i, it := range items {
		got, err := c.Decode(it.blob)
		if err != nil || !bytes.Equal(got, it.raw) {
			t.Errorf("segment with dictionary %d: err=%v equal=%v", i+1, err, bytes.Equal(got, it.raw))
		}
	}
}

// TestRoundTrip100k seals 100,000 synthetic messages into segments of 5,000
// with a trained dictionary and checks that every raw record comes back byte
// for byte. It also reports the compression ratio.
func TestRoundTrip100k(t *testing.T) {
	n := 100_000
	if testing.Short() {
		n = 10_000
	}
	msgs := archivetest.Messages(archivetest.Options{Messages: n, Seed: 42, Group: true})
	records := archivetest.Records(msgs)

	trainStart := time.Now()
	dict, err := archive.TrainDict(records[:min(len(records), 5000)], 1)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("trained a %d byte dictionary from %d samples in %.1f s", len(dict), min(len(records), 5000), time.Since(trainStart).Seconds())
	c := newCodec(t)
	if err := c.AddDict(1, dict); err != nil {
		t.Fatal(err)
	}

	type result struct {
		raw, stored int
		err         error
	}
	nSeg := (n + archive.MaxSegmentMessages - 1) / archive.MaxSegmentMessages
	results := make([]result, nSeg)
	var wg sync.WaitGroup
	sem := make(chan struct{}, 4) // leave CPU cores free
	for i := range nSeg {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			start := i * archive.MaxSegmentMessages
			end := min(start+archive.MaxSegmentMessages, n)
			raw := segmentOf(t, msgs[start:end])
			blob, err := c.Encode(1, raw)
			if err != nil {
				results[i].err = err
				return
			}
			seg, err := c.DecodeSegment(blob)
			if err != nil {
				results[i].err = err
				return
			}
			if len(seg.Messages) != end-start {
				results[i].err = fmt.Errorf("segment %d: %d messages, want %d", start, len(seg.Messages), end-start)
				return
			}
			for j, got := range seg.Messages {
				rec, err := proto.Marshal(got)
				if err != nil {
					results[i].err = err
					return
				}
				if !bytes.Equal(rec, records[start+j]) ||
					!bytes.Equal(got.WebMessageInfo, msgs[start+j].WebMessageInfo) ||
					!bytes.Equal(got.E2EMessage, msgs[start+j].E2EMessage) {
					results[i].err = fmt.Errorf("message %d differs after the round trip", start+j)
					return
				}
			}
			results[i].raw, results[i].stored = len(raw), len(blob)
		}()
	}
	wg.Wait()
	var rawTotal, storedTotal int
	for _, r := range results {
		if r.err != nil {
			t.Fatal(r.err)
		}
		rawTotal += r.raw
		storedTotal += r.stored
	}
	ratio := float64(rawTotal) / float64(storedTotal)
	t.Logf("%d messages: raw %d bytes, stored %d bytes, ratio %.2fx", n, rawTotal, storedTotal, ratio)
	if ratio < 3 {
		t.Errorf("ratio %.2fx is below the 3x target", ratio)
	}
}

func TestStripThumbnails(t *testing.T) {
	with := archivetest.Messages(archivetest.Options{Messages: 400, Seed: 3, Thumbnails: true})
	var stripped int
	for i, m := range with {
		rec, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		got, err := archive.StripThumbnails(rec)
		if err != nil {
			t.Fatal(err)
		}
		if len(got) < len(rec) {
			stripped++
		}
		var msg archivev1.ArchivedMessage
		if err := proto.Unmarshal(got, &msg); err != nil {
			t.Fatal(err)
		}
		if msg.WaId != m.WaId || msg.Text != m.Text || msg.MediaSha256 != m.MediaSha256 {
			t.Fatalf("message %d: fields changed", i)
		}
		// The raw proto must still parse, have no thumbnail and keep the rest.
		var e2e *waE2E.Message
		if len(msg.WebMessageInfo) > 0 {
			var wmi waWeb.WebMessageInfo
			if err := proto.Unmarshal(msg.WebMessageInfo, &wmi); err != nil {
				t.Fatal(err)
			}
			e2e = wmi.Message
		} else {
			e2e = &waE2E.Message{}
			if err := proto.Unmarshal(msg.E2EMessage, e2e); err != nil {
				t.Fatal(err)
			}
		}
		if len(e2e.GetImageMessage().GetJPEGThumbnail()) != 0 || len(e2e.GetVideoMessage().GetJPEGThumbnail()) != 0 ||
			len(e2e.GetStickerMessage().GetPngThumbnail()) != 0 {
			t.Fatalf("message %d: thumbnail is still there", i)
		}
		if img := e2e.GetImageMessage(); img != nil {
			if img.GetDirectPath() == "" || len(img.GetMediaKey()) != 32 || len(img.GetFileSHA256()) != 32 {
				t.Fatalf("message %d: download fields lost", i)
			}
		}
	}
	if stripped == 0 {
		t.Error("no record was changed")
	}
}

func TestStripThumbnailsKeepsQuotedAndPlain(t *testing.T) {
	quoted := &waE2E.Message{
		ExtendedTextMessage: &waE2E.ExtendedTextMessage{
			Text: proto.String("reply"),
			ContextInfo: &waE2E.ContextInfo{
				QuotedMessage: &waE2E.Message{ImageMessage: &waE2E.ImageMessage{JPEGThumbnail: []byte{1, 2, 3}}},
			},
			JPEGThumbnail: []byte{9, 9}, // link preview, not a file thumbnail
		},
	}
	raw, _ := proto.Marshal(quoted)
	rec := mustMarshal(t, &archivev1.ArchivedMessage{WaId: "a", E2EMessage: raw})
	got, err := archive.StripThumbnails(rec)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, rec) {
		t.Error("record changed, but only quoted and link preview thumbnails were there")
	}
}

func mustMarshal(t testing.TB, m proto.Message) []byte {
	t.Helper()
	b, err := proto.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestNeedsTraining(t *testing.T) {
	tests := []struct {
		count   int64
		hasDict bool
		atLast  int64
		want    bool
	}{
		{1999, false, 0, false},
		{2000, false, 0, true},
		{50000, true, 2000, true},
		{19999, true, 2000, false},
		{20000, true, 2000, true},
		{100, true, 0, true},
	}
	for _, tt := range tests {
		if got := archive.NeedsTraining(tt.count, tt.hasDict, tt.atLast); got != tt.want {
			t.Errorf("NeedsTraining(%d, %v, %d) = %v, want %v", tt.count, tt.hasDict, tt.atLast, got, tt.want)
		}
	}
}

func TestShouldSeal(t *testing.T) {
	now := time.Date(2026, 1, 10, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		count  int64
		bytes  int64
		oldest time.Time
		want   bool
	}{
		{"nothing staged", 0, 0, now.Add(-time.Hour * 100), false},
		{"few and fresh", 10, 1000, now.Add(-time.Hour), false},
		{"5000 rows", 5000, 1000, now, true},
		{"4999 rows", 4999, 1000, now, false},
		{"4 MiB", 10, 4 << 20, now, true},
		{"just under 4 MiB", 10, 4<<20 - 1, now, false},
		{"older than 24 h", 1, 100, now.Add(-24 * time.Hour), true},
		{"23 h 59 min", 1, 100, now.Add(-24*time.Hour + time.Minute), false},
	}
	for _, tt := range tests {
		if got := archive.ShouldSeal(tt.count, tt.bytes, tt.oldest, now); got != tt.want {
			t.Errorf("%s: ShouldSeal = %v, want %v", tt.name, got, tt.want)
		}
	}
}

// A tiny payload has no content size in the zstd frame. It must still decode.
func TestDecodeTinyPayload(t *testing.T) {
	c, err := archive.NewCodec()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{1, 20, 200, 240, 400} {
		raw := bytes.Repeat([]byte("ab"), n)
		blob, err := c.Encode(0, raw)
		if err != nil {
			t.Fatal(err)
		}
		got, err := c.Decode(blob)
		if err != nil || !bytes.Equal(got, raw) {
			t.Errorf("payload of %d bytes: err = %v", len(raw), err)
		}
	}
}
