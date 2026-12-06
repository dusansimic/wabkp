// Package history asks the phone for older messages of a chat (on-demand
// history sync) without sending requests too fast.
//
// One request is in flight in the whole process. Between two requests there is
// a pause (WABKP_HISTORY_REQUEST_INTERVAL, with jitter). The answer arrives as
// an events.HistorySync of type ON_DEMAND. The ingest stores and stages it.
// This package only tells the waiting job that the answer came.
package history

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"

	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/dusansimic/wabkp/backend/internal/wa"
)

const (
	// DefaultInterval is the pause between two requests.
	DefaultInterval = 15 * time.Second
	// DefaultTimeout is the time the phone has to answer one request.
	DefaultTimeout = 2 * time.Minute
	// DefaultJitter is the random part of the interval (0.3 means +-30 %).
	DefaultJitter = 0.3
	// RequestCount is the number of messages that one request asks for.
	RequestCount = 50
)

// Options configure the Fetcher.
type Options struct {
	Interval time.Duration
	Timeout  time.Duration
	// Jitter is a fraction of Interval. Negative means none. Zero means the default.
	Jitter float64
	// Rand gives a number in [0, 1). Default: math/rand/v2. Tests set it.
	Rand func() float64
}

// Result is the outcome of one request.
type Result struct {
	// Messages is the number of messages in the answer for the chat.
	Messages int
	// TimedOut is true if no answer came in time.
	TimedOut bool
}

// Empty tells if the request brought nothing: no messages, or no answer.
func (r Result) Empty() bool { return r.TimedOut || r.Messages == 0 }

type request struct {
	accountID int64
	jids      map[string]bool
	answer    chan Result
}

// Fetcher sends history requests one at a time.
type Fetcher struct {
	interval time.Duration
	timeout  time.Duration
	jitter   float64
	rand     func() float64

	// slot is a semaphore with one place: one request in flight globally.
	slot chan struct{}

	mu       sync.Mutex
	lastSent time.Time
	inflight *request
}

// New creates a fetcher.
func New(o Options) *Fetcher {
	if o.Interval <= 0 {
		o.Interval = DefaultInterval
	}
	if o.Timeout <= 0 {
		o.Timeout = DefaultTimeout
	}
	switch {
	case o.Jitter == 0:
		o.Jitter = DefaultJitter
	case o.Jitter < 0:
		o.Jitter = 0
	}
	if o.Rand == nil {
		o.Rand = rand.Float64
	}
	return &Fetcher{interval: o.Interval, timeout: o.Timeout, jitter: o.Jitter, rand: o.Rand, slot: make(chan struct{}, 1)}
}

// Subscribe connects the fetcher to the event router. Subscribe after the
// ingest, so the answer is stored before the waiting job continues.
func (f *Fetcher) Subscribe(r *wa.Router) {
	wa.Subscribe(r, f.HandleHistorySync)
}

// pause is the time between two requests: the interval with jitter.
func (f *Fetcher) pause() time.Duration {
	factor := 1 + f.jitter*(2*f.rand()-1)
	return time.Duration(float64(f.interval) * factor)
}

// Request asks the phone for the messages before oldest and waits for the
// answer. chatJIDs are all forms of the JID of the chat (the answer can use
// any of them). It blocks while another request is in flight and until the
// pause after the last request is over.
func (f *Fetcher) Request(ctx context.Context, accountID int64, cli wa.Client, chatJIDs []string, oldest types.MessageInfo) (Result, error) {
	select {
	case f.slot <- struct{}{}:
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
	defer func() { <-f.slot }()

	f.mu.Lock()
	wait := time.Until(f.lastSent.Add(f.pause()))
	f.mu.Unlock()
	if wait > 0 {
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return Result{}, ctx.Err()
		case <-t.C:
		}
	}

	req := &request{accountID: accountID, jids: make(map[string]bool, len(chatJIDs)), answer: make(chan Result, 1)}
	for _, j := range chatJIDs {
		req.jids[j] = true
	}
	f.mu.Lock()
	f.inflight = req
	f.mu.Unlock()
	defer func() {
		f.mu.Lock()
		f.inflight = nil
		f.mu.Unlock()
	}()

	msg := cli.BuildHistorySyncRequest(&oldest, RequestCount)
	_, err := cli.SendPeerMessage(ctx, msg)
	f.mu.Lock()
	f.lastSent = time.Now()
	f.mu.Unlock()
	if err != nil {
		return Result{}, fmt.Errorf("send history request: %w", err)
	}

	timer := time.NewTimer(f.timeout)
	defer timer.Stop()
	select {
	case res := <-req.answer:
		return res, nil
	case <-timer.C:
		return Result{TimedOut: true}, nil
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}
}

// HandleHistorySync passes an ON_DEMAND answer to the request that waits for it.
func (f *Fetcher) HandleHistorySync(_ context.Context, accountID int64, evt *events.HistorySync) error {
	data := evt.Data
	if data == nil || data.GetSyncType() != waHistorySync.HistorySync_ON_DEMAND {
		return nil
	}
	f.mu.Lock()
	req := f.inflight
	f.mu.Unlock()
	if req == nil || req.accountID != accountID {
		return nil
	}
	convs := data.GetConversations()
	count, matched := 0, false
	for _, c := range convs {
		if req.jids[c.GetID()] {
			matched = true
			count += len(c.GetMessages())
		}
	}
	// An answer for another chat (a late answer of an earlier request) is ignored.
	if !matched && len(convs) > 0 {
		return nil
	}
	select {
	case req.answer <- Result{Messages: count}:
	default:
	}
	return nil
}

// ErrNoAnchor means the chat has no message that a request can start from.
var ErrNoAnchor = errors.New("history: chat has no message to start from")
