package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/queue"
)

type order struct {
	mu     sync.Mutex
	events []string
}

func (o *order) add(e string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, e)
}

func (o *order) get() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events)
}

// The shutdown ends the streams and stops accepting requests first, then it
// lets the running task finish, then it disconnects WhatsApp.
func TestShutdownOrder(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	var ord order

	// HTTP: a stream that runs until the shutdown ends it.
	streamsDone := make(chan struct{})
	streamStarted := make(chan struct{})
	mux := http.NewServeMux()
	mux.HandleFunc("/stream", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		close(streamStarted)
		<-streamsDone
		ord.add("stream ended")
	})
	srv := &http.Server{Handler: mux}
	srv.RegisterOnShutdown(func() { close(streamsDone) })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = srv.Serve(ln) }()
	resp, err := http.Get("http://" + ln.Addr().String() + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	go func() { _, _ = io.Copy(io.Discard, resp.Body) }()
	<-streamStarted

	// Queue: a task that is running and ends by itself after 300 ms.
	q := queue.New(dbtest.Pool(t), queue.Options{Log: log, PollInterval: 20 * time.Millisecond})
	taskStarted := make(chan struct{})
	q.Handle("slow", 1, func(context.Context, queue.Task) error {
		close(taskStarted)
		time.Sleep(300 * time.Millisecond)
		ord.add("task finished")
		return nil
	})
	q.Start(context.Background())
	if _, err := q.Enqueue(context.Background(), queue.EnqueueOptions{Kind: "slow"}); err != nil {
		t.Fatal(err)
	}
	<-taskStarted

	shutdown(log, 10*time.Second, srv, func() { ord.add("loops stopped") }, q, func() { ord.add("whatsapp closed") })

	want := []string{"stream ended", "loops stopped", "task finished", "whatsapp closed"}
	if got := ord.get(); !slices.Equal(got, want) {
		t.Errorf("order = %v, want %v", got, want)
	}
	if _, err := net.DialTimeout("tcp", ln.Addr().String(), time.Second); err == nil {
		t.Error("the server still accepts connections")
	}
}

// With a short budget the running task is interrupted, not waited for.
func TestShutdownTimeoutInterruptsTasks(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	srv := &http.Server{Handler: http.NewServeMux()}
	q := queue.New(dbtest.Pool(t), queue.Options{Log: log, PollInterval: 20 * time.Millisecond})
	started := make(chan struct{})
	interrupted := make(chan struct{})
	q.Handle("block", 1, func(ctx context.Context, _ queue.Task) error {
		close(started)
		<-ctx.Done()
		close(interrupted)
		return ctx.Err()
	})
	q.Start(context.Background())
	if _, err := q.Enqueue(context.Background(), queue.EnqueueOptions{Kind: "block"}); err != nil {
		t.Fatal(err)
	}
	<-started
	begin := time.Now()
	closed := false
	shutdown(log, 500*time.Millisecond, srv, func() {}, q, func() { closed = true })
	select {
	case <-interrupted:
	default:
		t.Error("the task was not interrupted")
	}
	if !closed || time.Since(begin) > 5*time.Second {
		t.Errorf("closed=%v after %v", closed, time.Since(begin))
	}
}
