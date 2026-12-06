package history

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

func newClient() *watest.FakeClient {
	jid := types.NewADJID("111", 0, 5)
	return watest.NewFakeClient(&store.Device{ID: &jid})
}

func onDemand(chat string, n int) *events.HistorySync {
	conv := &waHistorySync.Conversation{ID: proto.String(chat)}
	for range n {
		conv.Messages = append(conv.Messages, &waHistorySync.HistorySyncMsg{})
	}
	return &events.HistorySync{Data: &waHistorySync.HistorySync{
		SyncType: waHistorySync.HistorySync_ON_DEMAND.Enum(), Conversations: []*waHistorySync.Conversation{conv},
	}}
}

// answerWhenSent makes the fake client answer each peer message after a short time.
func answerWhenSent(f *Fetcher, cli *watest.FakeClient, chat string, n int) {
	cli.PeerFn = func(context.Context, *waE2E.Message) error {
		go func() {
			time.Sleep(5 * time.Millisecond)
			_ = f.HandleHistorySync(context.Background(), 1, onDemand(chat, n))
		}()
		return nil
	}
}

func TestRequestGetsTheAnswer(t *testing.T) {
	f := New(Options{Interval: time.Millisecond, Timeout: time.Second})
	cli := newClient()
	answerWhenSent(f, cli, "1@s.whatsapp.net", 50)

	res, err := f.Request(context.Background(), 1, cli, []string{"1@s.whatsapp.net"}, types.MessageInfo{ID: "OLD"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 50 || res.Empty() {
		t.Errorf("result = %+v", res)
	}
	reqs := cli.HistoryRequests()
	if len(reqs) != 1 || reqs[0].ID != "OLD" {
		t.Errorf("requests = %+v", reqs)
	}
}

func TestEmptyAnswerAndTimeout(t *testing.T) {
	f := New(Options{Interval: time.Millisecond, Timeout: 50 * time.Millisecond})
	cli := newClient()
	answerWhenSent(f, cli, "1@s.whatsapp.net", 0)
	res, err := f.Request(context.Background(), 1, cli, []string{"1@s.whatsapp.net"}, types.MessageInfo{ID: "OLD"})
	if err != nil || res.TimedOut || !res.Empty() {
		t.Fatalf("empty answer: %+v %v", res, err)
	}

	cli.PeerFn = nil // no answer
	res, err = f.Request(context.Background(), 1, cli, []string{"1@s.whatsapp.net"}, types.MessageInfo{ID: "OLD"})
	if err != nil || !res.TimedOut || !res.Empty() {
		t.Fatalf("timeout: %+v %v", res, err)
	}
}

func TestAnswerForOtherChatOrAccountIsIgnored(t *testing.T) {
	f := New(Options{Interval: time.Millisecond, Timeout: 100 * time.Millisecond})
	cli := newClient()
	cli.PeerFn = func(context.Context, *waE2E.Message) error {
		go func() {
			time.Sleep(5 * time.Millisecond)
			_ = f.HandleHistorySync(context.Background(), 1, onDemand("other@s.whatsapp.net", 10))
			_ = f.HandleHistorySync(context.Background(), 2, onDemand("1@s.whatsapp.net", 10))
		}()
		return nil
	}
	res, err := f.Request(context.Background(), 1, cli, []string{"1@s.whatsapp.net"}, types.MessageInfo{ID: "OLD"})
	if err != nil || !res.TimedOut {
		t.Fatalf("result = %+v %v, want a timeout", res, err)
	}
}

func TestRequestsAreThrottledAndOneAtATime(t *testing.T) {
	const interval = 100 * time.Millisecond
	// Rand 0.5 means no jitter.
	f := New(Options{Interval: interval, Timeout: time.Second, Rand: func() float64 { return 0.5 }})
	cli := newClient()
	answerWhenSent(f, cli, "1@s.whatsapp.net", 5)

	var mu sync.Mutex
	var sent []time.Time
	var running, maxRunning int
	base := cli.PeerFn
	cli.PeerFn = func(ctx context.Context, m *waE2E.Message) error {
		mu.Lock()
		sent = append(sent, time.Now())
		running++
		maxRunning = max(maxRunning, running)
		mu.Unlock()
		return base(ctx, m)
	}

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := f.Request(context.Background(), 1, cli, []string{"1@s.whatsapp.net"}, types.MessageInfo{ID: "OLD"}); err != nil {
				t.Error(err)
			}
			mu.Lock()
			running--
			mu.Unlock()
		})
	}
	wg.Wait()
	if len(sent) != 4 {
		t.Fatalf("%d requests sent", len(sent))
	}
	if maxRunning != 1 {
		t.Errorf("%d requests in flight at once", maxRunning)
	}
	for i := 1; i < len(sent); i++ {
		if d := sent[i].Sub(sent[i-1]); d < interval-5*time.Millisecond {
			t.Errorf("requests %d and %d are %v apart, want at least %v", i-1, i, d, interval)
		}
	}
}

func TestJitterStaysInRange(t *testing.T) {
	for _, r := range []float64{0, 0.25, 0.5, 0.99} {
		f := New(Options{Interval: 10 * time.Second, Rand: func() float64 { return r }})
		d := f.pause()
		if d < 7*time.Second || d > 13*time.Second {
			t.Errorf("rand %v: pause %v is outside +-30%%", r, d)
		}
	}
}

func TestCancelledWhileWaiting(t *testing.T) {
	f := New(Options{Interval: time.Hour, Timeout: time.Hour})
	cli := newClient()
	// The first request sets lastSent. The second waits an hour.
	cli.PeerFn = func(context.Context, *waE2E.Message) error { return nil }
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	go func() { _, _ = f.Request(context.Background(), 1, cli, []string{"x"}, types.MessageInfo{}) }()
	time.Sleep(20 * time.Millisecond)
	if _, err := f.Request(ctx, 1, cli, []string{"x"}, types.MessageInfo{}); err == nil {
		t.Error("want a context error")
	}
}
