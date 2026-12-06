package export

import (
	"bufio"
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/archive/archivetest"
)

// rssBytes reads the resident set size of the process.
func rssBytes() int64 {
	f, err := os.Open("/proc/self/status")
	if err != nil {
		return 0
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if v, ok := strings.CutPrefix(sc.Text(), "VmRSS:"); ok {
			kb, _ := strconv.ParseInt(strings.Fields(v)[0], 10, 64)
			return kb << 10
		}
	}
	return 0
}

// TestBigExportMemory builds a large export and checks that the memory stays
// bounded. It needs WABKP_BIG_TEST=1 and the mise daemons. Size knobs:
// WABKP_BIG_MEDIA_MB (default 300) and WABKP_BIG_MESSAGES (default 200000).
//
// The Go heap in use (HeapInuse + StackInuse) is sampled every 50 ms while the
// export runs and must stay under 200 MiB. The test also logs the peak RSS.
func TestBigExportMemory(t *testing.T) {
	if os.Getenv("WABKP_BIG_TEST") != "1" {
		t.Skip("set WABKP_BIG_TEST=1 to run")
	}
	old := runtime.GOMAXPROCS(max(1, min(10, runtime.NumCPU()-2)))
	defer runtime.GOMAXPROCS(old)

	mediaMB := envInt("WABKP_BIG_MEDIA_MB", 300)
	nMessages := envInt("WABKP_BIG_MESSAGES", 200_000)
	const fileMB = 2

	e := newSvcEnv(t, func(o *Options) { o.ProgressInterval = time.Second })
	ctx := context.Background()
	chat := e.newChat(t, "Big chat")

	// Media: random files (they do not compress, like real photos).
	nFiles := max(1, mediaMB/fileMB)
	start := time.Now()
	shas := make([]string, nFiles)
	func() { // the buffer is freed when the function returns
		buf := make([]byte, fileMB<<20)
		for i := range nFiles {
			_, _ = rand.Read(buf)
			shas[i] = e.newMedia(t, i+1, "image/jpeg", buf)
		}
	}()
	t.Logf("setup: %d media files, %d MiB uploaded in %.1fs", nFiles, nFiles*fileMB, time.Since(start).Seconds())

	// Messages, in batches. Every 20th media message points to a real file.
	start = time.Now()
	const batch = 20_000
	total, mediaRefs, mediaCounter := 0, 0, 0
	at := time.Date(2022, 1, 1, 8, 0, 0, 0, time.UTC)
	for b := 0; total < nMessages; b++ {
		n := min(batch, nMessages-total)
		msgs := archivetest.Messages(archivetest.Options{Messages: n, Seed: uint64(b + 1), Group: true, Start: at})
		for i, m := range msgs {
			m.WaId = fmt.Sprintf("B%02dM%06d", b, i)
			if m.GetMediaSha256() != "" {
				mediaCounter++
				if mediaCounter%20 == 0 {
					m.MediaSha256 = shas[mediaRefs%nFiles]
					mediaRefs++
				}
			}
			if m.GetKind() == archivev1.Kind_KIND_REACTION && i > 0 {
				m.TargetWaId = msgs[i-1].GetWaId()
				m.Text = "👍"
			}
		}
		at = time.UnixMilli(msgs[len(msgs)-1].GetTsMs()).Add(time.Minute)
		stageBig(t, e, chat, msgs)
		total += n
		if total < nMessages { // the last batch stays staged
			if _, err := e.arch.SealChatNow(ctx, chat); err != nil {
				t.Fatal(err)
			}
		}
	}
	t.Logf("setup: %d messages (%d media refs), sealed except the last batch, %.1fs", total, mediaRefs, time.Since(start).Seconds())

	// The sealer keeps big zstd encoders in memory. Use a new archive service
	// for the export, as a server that was started later would.
	arch, err := archive.New(archive.Options{Pool: e.pool, Objects: e.store, KeyPrefix: e.prefix})
	if err != nil {
		t.Fatal(err)
	}
	e.arch = arch
	e.svc = New(Options{Pool: e.pool, Objects: e.store, Archive: arch, Queue: e.enq, KeyPrefix: e.prefix, TTL: time.Hour, ProgressInterval: time.Second})

	row, err := e.svc.Create(ctx, CreateParams{ChatIDs: []int64{chat}, Formats: allFormats(), ContentKinds: 255})
	if err != nil {
		t.Fatal(err)
	}

	// Free the test data and measure from a clean state.
	runtime.GC()
	debug.FreeOSMemory()
	var base runtime.MemStats
	runtime.ReadMemStats(&base)
	baseRSS := rssBytes()

	profDir := os.Getenv("WABKP_BIG_PROFILE") // a directory for heap profiles (debugging)
	writeProfile := func(name string) {
		if profDir == "" {
			return
		}
		if f, err := os.Create(profDir + "/" + name); err == nil {
			_ = pprof.Lookup("heap").WriteTo(f, 0)
			_ = f.Close()
		}
	}
	writeProfile("baseline.pb.gz")

	var peakInuse, peakAlloc, peakRSS atomic.Uint64
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		tk := time.NewTicker(50 * time.Millisecond)
		defer tk.Stop()
		for {
			select {
			case <-done:
				return
			case <-tk.C:
				var ms runtime.MemStats
				runtime.ReadMemStats(&ms)
				if inuse := ms.HeapInuse + ms.StackInuse; inuse > peakInuse.Load() && inuse > 300<<20 {
					writeProfile("peak.pb.gz")
				}
				bump(&peakInuse, ms.HeapInuse+ms.StackInuse)
				bump(&peakAlloc, ms.HeapAlloc)
				bump(&peakRSS, uint64(rssBytes()))
			}
		}
	}()

	start = time.Now()
	e.run(t, row.ID)
	elapsed := time.Since(start)
	close(done)
	wg.Wait()

	got := e.row(t, row.ID)
	if got.State != "done" {
		t.Fatalf("export state %q: %s", got.State, got.Error)
	}
	const mib = 1 << 20
	t.Logf("BIG EXPORT: %d messages, %d media files, ZIP %.1f MiB, %.1fs (%.1f MiB/s), GOMAXPROCS %d",
		got.MessagesWritten, got.MediaWritten, float64(got.Size)/mib, elapsed.Seconds(), float64(got.Size)/mib/elapsed.Seconds(), runtime.GOMAXPROCS(0))
	t.Logf("BIG EXPORT MEMORY: baseline heap in use %.1f MiB, baseline RSS %.1f MiB", float64(base.HeapInuse+base.StackInuse)/mib, float64(baseRSS)/mib)
	t.Logf("BIG EXPORT MEMORY: peak heap in use %.1f MiB, peak heap alloc %.1f MiB, peak RSS %.1f MiB",
		float64(peakInuse.Load())/mib, float64(peakAlloc.Load())/mib, float64(peakRSS.Load())/mib)
	if got.MessagesWritten == 0 || got.MediaWritten != int64(min(nFiles, mediaRefs)) {
		t.Errorf("messages %d, media %d (want %d)", got.MessagesWritten, got.MediaWritten, min(nFiles, mediaRefs))
	}
	if peak := peakInuse.Load(); peak > 200*mib {
		t.Errorf("peak heap in use %.1f MiB is over 200 MiB", float64(peak)/mib)
	}

	// The ZIP is readable, and the media is there.
	zr := openZipLocal(t, e, got.S3Key)
	n := 0
	for _, f := range zr.File {
		if strings.HasPrefix(f.Name, "media/") {
			n++
		}
	}
	if int64(n) != got.MediaWritten {
		t.Errorf("%d media entries, want %d", n, got.MediaWritten)
	}
}

func stageBig(t *testing.T, e *svcEnv, chat int64, msgs []*archivev1.ArchivedMessage) {
	t.Helper()
	rows := make([][]any, len(msgs))
	for i, m := range msgs {
		raw, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		rows[i] = []any{chat, m.WaId, time.UnixMilli(m.TsMs).UTC(), m.SenderJid, m.FromMe, int16(m.Kind), m.TargetWaId, raw}
	}
	_, err := e.pool.CopyFrom(context.Background(), pgx.Identifier{"app", "messages"},
		[]string{"chat_id", "wa_id", "ts", "sender_jid", "from_me", "kind", "target_wa_id", "raw"}, pgx.CopyFromRows(rows))
	if err != nil {
		t.Fatal(err)
	}
}

func bump(a *atomic.Uint64, v uint64) {
	for {
		cur := a.Load()
		if v <= cur || a.CompareAndSwap(cur, v) {
			return
		}
	}
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

// openZipLocal lists the entries of a stored ZIP without loading it all: it
// reads the central directory with range requests.
func openZipLocal(t *testing.T, e *svcEnv, key string) *zipLister {
	t.Helper()
	return newZipLister(t, e, key)
}
