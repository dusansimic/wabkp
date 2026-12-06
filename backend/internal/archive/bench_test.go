package archive_test

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/encoding/protowire"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/archive/archivetest"
)

const benchMessages = 100_000

// limitCPUs keeps two cores free (the owner works on the same laptop).
func limitCPUs(b *testing.B) {
	b.Helper()
	n := max(1, min(10, runtime.NumCPU()-2))
	old := runtime.GOMAXPROCS(n)
	b.Cleanup(func() { runtime.GOMAXPROCS(old) })
}

type benchData struct {
	msgs    []*archivev1.ArchivedMessage
	records [][]byte
}

var (
	benchOnce  [2]sync.Once
	benchCache [2]benchData
)

// benchFixture returns 100k synthetic messages, with or without inline thumbnails.
func benchFixture(thumbs bool) benchData {
	i := 0
	if thumbs {
		i = 1
	}
	benchOnce[i].Do(func() {
		msgs := archivetest.Messages(archivetest.Options{Messages: benchMessages, Seed: 42, Group: true, Thumbnails: thumbs})
		benchCache[i] = benchData{msgs: msgs, records: archivetest.Records(msgs)}
	})
	return benchCache[i]
}

func segmentsOf(records [][]byte) [][]byte {
	var out [][]byte
	for start := 0; start < len(records); start += archive.MaxSegmentMessages {
		end := min(start+archive.MaxSegmentMessages, len(records))
		var buf []byte
		for _, r := range records[start:end] {
			buf = protowire.AppendTag(buf, 1, protowire.BytesType)
			buf = protowire.AppendBytes(buf, r)
		}
		out = append(out, buf)
	}
	return out
}

// BenchmarkCompression seals 100k synthetic messages into segments of 5,000
// and reports the compression ratio for four cases: with or without the
// per-account dictionary, with or without inline thumbnails (the sealer removes
// them when the file is stored; "thumbs" is the data before that step).
//
// Run: mise run bench:archive
func BenchmarkCompression(b *testing.B) {
	limitCPUs(b)
	for _, thumbs := range []bool{false, true} {
		for _, useDict := range []bool{false, true} {
			name := fmt.Sprintf("thumbs=%v/dict=%v", thumbs, useDict)
			b.Run(name, func(b *testing.B) {
				data := benchFixture(thumbs)
				c := newCodec(b)
				var dictID uint32
				if useDict {
					// Same rule as the trainer: samples without thumbnails.
					var samples [][]byte
					for _, r := range data.records[:archive.MaxDictSamples] {
						s, err := archive.StripThumbnails(r)
						if err != nil {
							b.Fatal(err)
						}
						samples = append(samples, s)
					}
					start := time.Now()
					d, err := archive.TrainDict(samples, 1)
					if err != nil {
						b.Fatal(err)
					}
					b.ReportMetric(time.Since(start).Seconds(), "train_s")
					b.ReportMetric(float64(len(d)), "dict_bytes")
					if err := c.AddDict(1, d); err != nil {
						b.Fatal(err)
					}
					dictID = 1
				}
				segs := segmentsOf(data.records)
				var raw, stored int
				b.ResetTimer()
				for range b.N {
					raw, stored = 0, 0
					for _, s := range segs {
						blob, err := c.Encode(dictID, s)
						if err != nil {
							b.Fatal(err)
						}
						raw += len(s)
						stored += len(blob)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(raw)/float64(stored), "ratio")
				b.ReportMetric(float64(raw)/(1<<20), "raw_MiB")
				b.ReportMetric(float64(stored)/(1<<20), "stored_MiB")
				b.ReportMetric(float64(raw)/(1<<20)/(b.Elapsed().Seconds()/float64(b.N)), "seal_MiB/s")
				b.ReportMetric(float64(benchMessages)/(b.Elapsed().Seconds()/float64(b.N)), "seal_msgs/s")
			})
		}
	}
}

// BenchmarkSmallSegments is the case that the dictionary is made for: a live
// chat that is sealed each day with a few messages. It cuts the fixture into
// segments of 20, 100 and 500 messages and compares with and without the
// dictionary (trained on other messages of the same chat, without thumbnails).
func BenchmarkSmallSegments(b *testing.B) {
	limitCPUs(b)
	data := benchFixture(false)
	d, err := archive.TrainDict(data.records[:archive.MaxDictSamples], 1)
	if err != nil {
		b.Fatal(err)
	}
	for _, size := range []int{20, 100, 500} {
		for _, useDict := range []bool{false, true} {
			b.Run(fmt.Sprintf("msgs=%d/dict=%v", size, useDict), func(b *testing.B) {
				c := newCodec(b)
				var dictID uint32
				if useDict {
					if err := c.AddDict(1, d); err != nil {
						b.Fatal(err)
					}
					dictID = 1
				}
				// Use messages after the training samples.
				records := data.records[archive.MaxDictSamples:]
				var raw, stored int
				b.ResetTimer()
				for range b.N {
					raw, stored = 0, 0
					// 200 segments are enough for a stable number.
					for i := 0; i < 200 && (i+1)*size <= len(records); i++ {
						seg := segmentsOfRange(records[i*size : (i+1)*size])
						blob, err := c.Encode(dictID, seg)
						if err != nil {
							b.Fatal(err)
						}
						raw += len(seg)
						stored += len(blob)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(raw)/float64(stored), "ratio")
			})
		}
	}
}

func segmentsOfRange(records [][]byte) []byte {
	var buf []byte
	for _, r := range records {
		buf = protowire.AppendTag(buf, 1, protowire.BytesType)
		buf = protowire.AppendBytes(buf, r)
	}
	return buf
}

// BenchmarkThumbnailStrip measures the removal of thumbnails and the
// size that it saves before compression.
func BenchmarkThumbnailStrip(b *testing.B) {
	limitCPUs(b)
	data := benchFixture(true)
	var before, after int
	b.ResetTimer()
	for range b.N {
		before, after = 0, 0
		for _, r := range data.records {
			s, err := archive.StripThumbnails(r)
			if err != nil {
				b.Fatal(err)
			}
			before += len(r)
			after += len(s)
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(before)/(1<<20), "before_MiB")
	b.ReportMetric(float64(after)/(1<<20), "after_MiB")
	b.ReportMetric(float64(benchMessages)/(b.Elapsed().Seconds()/float64(b.N)), "msgs/s")
}

// BenchmarkDecode measures reading: decode and parse of 5,000-message segments.
func BenchmarkDecode(b *testing.B) {
	limitCPUs(b)
	data := benchFixture(false)
	c := newCodec(b)
	var blobs [][]byte
	for _, s := range segmentsOf(data.records) {
		blob, err := c.Encode(0, s)
		if err != nil {
			b.Fatal(err)
		}
		blobs = append(blobs, blob)
	}
	b.ResetTimer()
	for range b.N {
		for _, blob := range blobs {
			seg, err := c.DecodeSegment(blob)
			if err != nil || len(seg.Messages) == 0 {
				b.Fatal(err)
			}
		}
	}
	b.StopTimer()
	b.ReportMetric(float64(benchMessages)/(b.Elapsed().Seconds()/float64(b.N)), "msgs/s")
}

// TestSealThroughput measures the whole sealer on the dev Postgres and Garage:
// read staged rows, compress, upload and commit. It runs only with
// WABKP_BENCH=1 (mise run bench:archive sets it) and needs the mise daemons.
// The rows keep their thumbnails (no media row is "stored").
func TestSealThroughput(t *testing.T) {
	if os.Getenv("WABKP_BENCH") != "1" {
		t.Skip("set WABKP_BENCH=1 to run (mise run bench:archive)")
	}
	old := runtime.GOMAXPROCS(max(1, min(10, runtime.NumCPU()-2)))
	defer runtime.GOMAXPROCS(old)

	const n = 20_000
	msgs := archivetest.Messages(archivetest.Options{Messages: n, Seed: 7, Group: true})
	e := newEnv(t, nil)
	chat := e.newChat(t, 1, "bench@g.us")
	e.stage(t, chat, msgs, nil)
	start := time.Now()
	res, err := e.svc.SealChatNow(context.Background(), chat)
	if err != nil {
		t.Fatal(err)
	}
	el := time.Since(start)
	t.Logf("SEAL PIPELINE: %d messages in %d segments, %.1f s, %.0f msgs/s, raw %.1f MiB, stored %.1f MiB, ratio %.2fx",
		res.Messages, res.Segments, el.Seconds(), float64(res.Messages)/el.Seconds(),
		float64(res.RawBytes)/(1<<20), float64(res.StoredBytes)/(1<<20), float64(res.RawBytes)/float64(res.StoredBytes))

	start = time.Now()
	got := readAll(t, e.svc, chat, 200)
	el = time.Since(start)
	t.Logf("READ PIPELINE: %d messages in pages of 200, %.2f s (cold cache, S3 + decode)", len(got), el.Seconds())
}
