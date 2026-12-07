package queue

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
)

func fastOpts() Options {
	return Options{
		PollInterval:        20 * time.Millisecond,
		Lease:               time.Second,
		MaintenanceInterval: 50 * time.Millisecond,
		Backoff:             func(int) time.Duration { return 30 * time.Millisecond },
	}
}

// start runs the queue until the test ends.
func start(t *testing.T, q *Queue) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	q.Start(ctx)
	t.Cleanup(func() {
		cancel()
		q.Wait()
	})
}

func getTask(t *testing.T, pool *pgxpool.Pool, id int64) sqlcgen.AppTask {
	t.Helper()
	row, err := sqlcgen.New(pool).GetTask(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func TestBackoff(t *testing.T) {
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute}
	for i, w := range want {
		if got := DefaultBackoff(i + 1); got != w {
			t.Errorf("attempt %d: got %v, want %v", i+1, got, w)
		}
	}
	if got := DefaultBackoff(30); got != 6*time.Hour {
		t.Errorf("cap: got %v", got)
	}
}

func TestEnqueueRunsHandlerWithPayload(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	got := make(chan map[string]int, 1)
	q.Handle("sum", 1, func(_ context.Context, task Task) error {
		var p map[string]int
		if err := task.Decode(&p); err != nil {
			return err
		}
		got <- p
		return nil
	})
	start(t, q)

	res, err := q.Enqueue(context.Background(), EnqueueOptions{Kind: "sum", Payload: map[string]int{"a": 2}})
	if err != nil || !res.Created {
		t.Fatalf("enqueue: %+v %v", res, err)
	}
	select {
	case p := <-got:
		if p["a"] != 2 {
			t.Errorf("payload %v", p)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("handler did not run")
	}
	waitFor(t, "done", func() bool { return getTask(t, pool, res.ID).State == "done" })
	if row := getTask(t, pool, res.ID); row.Attempts != 1 || row.FinishedAt.Valid == false {
		t.Errorf("row: %+v", row)
	}
}

func TestDedupKey(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts()) // no workers: tasks stay queued
	ctx := context.Background()

	a, err := q.Enqueue(ctx, EnqueueOptions{Kind: "k", DedupKey: "same"})
	if err != nil || !a.Created {
		t.Fatalf("first: %+v %v", a, err)
	}
	b, err := q.Enqueue(ctx, EnqueueOptions{Kind: "k", DedupKey: "same"})
	if err != nil || b.Created {
		t.Fatalf("second must be skipped: %+v %v", b, err)
	}
	other, err := q.Enqueue(ctx, EnqueueOptions{Kind: "k", DedupKey: "other"})
	if err != nil || !other.Created {
		t.Fatalf("other key: %+v %v", other, err)
	}
	nokey1, _ := q.Enqueue(ctx, EnqueueOptions{Kind: "k"})
	nokey2, _ := q.Enqueue(ctx, EnqueueOptions{Kind: "k"})
	if !nokey1.Created || !nokey2.Created {
		t.Error("tasks without key must not dedup")
	}

	// After the task is done, the key is free again.
	if _, err := pool.Exec(ctx, "UPDATE app.tasks SET state = 'done', finished_at = now() WHERE id = $1", a.ID); err != nil {
		t.Fatal(err)
	}
	c, err := q.Enqueue(ctx, EnqueueOptions{Kind: "k", DedupKey: "same"})
	if err != nil || !c.Created {
		t.Fatalf("after done: %+v %v", c, err)
	}
}

func TestRetryWithBackoffThenSuccess(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	var calls atomic.Int32
	q.Handle("flaky", 1, func(context.Context, Task) error {
		if calls.Add(1) < 3 {
			return errors.New("boom")
		}
		return nil
	})
	start(t, q)
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "flaky", MaxAttempts: 5})
	waitFor(t, "done", func() bool { return getTask(t, pool, res.ID).State == "done" })
	if n := calls.Load(); n != 3 {
		t.Errorf("calls = %d", n)
	}
}

func TestRetryDelayIsApplied(t *testing.T) {
	pool := dbtest.Pool(t)
	opts := fastOpts()
	opts.Backoff = func(int) time.Duration { return time.Hour }
	q := New(pool, opts)
	q.Handle("slow", 1, func(context.Context, Task) error { return errors.New("boom") })
	start(t, q)
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "slow"})
	waitFor(t, "requeued", func() bool {
		row := getTask(t, pool, res.ID)
		return row.State == "queued" && row.Attempts == 1
	})
	row := getTask(t, pool, res.ID)
	if time.Until(row.RunAt.Time) < 50*time.Minute {
		t.Errorf("run_at = %v, want about 1h ahead", row.RunAt.Time)
	}
	if row.LastError != "boom" {
		t.Errorf("last_error = %q", row.LastError)
	}
}

func TestFailsAfterMaxAttempts(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	var calls atomic.Int32
	q.Handle("bad", 1, func(context.Context, Task) error {
		calls.Add(1)
		return errors.New("always")
	})
	start(t, q)
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "bad", MaxAttempts: 3})
	waitFor(t, "failed", func() bool { return getTask(t, pool, res.ID).State == "failed" })
	row := getTask(t, pool, res.ID)
	if row.Attempts != 3 || calls.Load() != 3 || row.LastError != "always" {
		t.Errorf("attempts=%d calls=%d err=%q", row.Attempts, calls.Load(), row.LastError)
	}
}

func TestPermanentErrorFailsAtOnce(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	q.Handle("perm", 1, func(context.Context, Task) error { return Permanent(errors.New("final")) })
	start(t, q)
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "perm", MaxAttempts: 5})
	waitFor(t, "failed", func() bool { return getTask(t, pool, res.ID).State == "failed" })
	if row := getTask(t, pool, res.ID); row.Attempts != 1 {
		t.Errorf("attempts = %d", row.Attempts)
	}
}

func TestPanicIsRetried(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	var calls atomic.Int32
	q.Handle("panic", 1, func(context.Context, Task) error {
		if calls.Add(1) == 1 {
			panic("oops")
		}
		return nil
	})
	start(t, q)
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "panic"})
	waitFor(t, "done", func() bool { return getTask(t, pool, res.ID).State == "done" })
}

func TestRunAtInFutureWaits(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	var calls atomic.Int32
	q.Handle("later", 1, func(context.Context, Task) error { calls.Add(1); return nil })
	start(t, q)
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "later", RunAt: time.Now().Add(time.Hour)})
	time.Sleep(200 * time.Millisecond)
	if calls.Load() != 0 || getTask(t, pool, res.ID).State != "queued" {
		t.Fatal("task ran too early")
	}
}

func TestConcurrencyLimit(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	var running, peak, finished atomic.Int32
	q.Handle("work", 3, func(context.Context, Task) error {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		time.Sleep(60 * time.Millisecond)
		running.Add(-1)
		finished.Add(1)
		return nil
	})
	start(t, q)
	for range 12 {
		if _, err := q.Enqueue(context.Background(), EnqueueOptions{Kind: "work"}); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "all done", func() bool { return finished.Load() == 12 })
	if p := peak.Load(); p > 3 || p < 2 {
		t.Errorf("peak concurrency = %d, want 2..3", p)
	}
}

func TestTwoQueuesNeverShareATask(t *testing.T) {
	pool := dbtest.Pool(t)
	var mu sync.Mutex
	seen := map[int64]int{}
	handler := func(_ context.Context, task Task) error {
		mu.Lock()
		seen[task.ID]++
		mu.Unlock()
		time.Sleep(5 * time.Millisecond)
		return nil
	}
	q1, q2 := New(pool, fastOpts()), New(pool, fastOpts())
	q1.Handle("shared", 4, handler)
	q2.Handle("shared", 4, handler)
	for range 40 {
		if _, err := q1.Enqueue(context.Background(), EnqueueOptions{Kind: "shared"}); err != nil {
			t.Fatal(err)
		}
	}
	start(t, q1)
	start(t, q2)
	waitFor(t, "all handled", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return len(seen) == 40
	})
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	for id, n := range seen {
		if n != 1 {
			t.Errorf("task %d ran %d times", id, n)
		}
	}
}

func TestHeartbeatKeepsLeaseAlive(t *testing.T) {
	pool := dbtest.Pool(t)
	opts := fastOpts()
	opts.Lease = 300 * time.Millisecond
	opts.MaintenanceInterval = 30 * time.Millisecond
	q := New(pool, opts)
	var calls atomic.Int32
	q.Handle("long", 1, func(ctx context.Context, _ Task) error {
		calls.Add(1)
		select {
		case <-time.After(1200 * time.Millisecond): // 4 times the lease
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	start(t, q)
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "long"})
	waitFor(t, "done", func() bool { return getTask(t, pool, res.ID).State == "done" })
	if calls.Load() != 1 {
		t.Errorf("handler ran %d times, the lease was not extended", calls.Load())
	}
}

func TestRecoverStaleLease(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	ctx := context.Background()
	mk := func(attempts, maxAttempts int) int64 {
		var id int64
		err := pool.QueryRow(ctx, `INSERT INTO app.tasks (kind, state, attempts, max_attempts, locked_until)
			VALUES ('x', 'running', $1, $2, now() - interval '1 minute') RETURNING id`, attempts, maxAttempts).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	retry, exhausted := mk(1, 3), mk(3, 3)
	var alive int64
	if err := pool.QueryRow(ctx, `INSERT INTO app.tasks (kind, state, attempts, locked_until)
		VALUES ('x', 'running', 1, now() + interval '1 hour') RETURNING id`).Scan(&alive); err != nil {
		t.Fatal(err)
	}

	n, err := q.RecoverStale(ctx)
	if err != nil || n != 2 {
		t.Fatalf("recovered %d, %v", n, err)
	}
	if s := getTask(t, pool, retry).State; s != "queued" {
		t.Errorf("retry task: %s", s)
	}
	if s := getTask(t, pool, exhausted).State; s != "failed" {
		t.Errorf("exhausted task: %s", s)
	}
	if s := getTask(t, pool, alive).State; s != "running" {
		t.Errorf("task with valid lease: %s", s)
	}
}

func TestCleanupDeletesOldDoneTasks(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	ctx := context.Background()
	insert := func(state, age string) int64 {
		var id int64
		err := pool.QueryRow(ctx, `INSERT INTO app.tasks (kind, state, finished_at)
			VALUES ('x', $1, now() - $2::interval) RETURNING id`, state, age).Scan(&id)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldID, newID, failedID := insert("done", "8 days"), insert("done", "1 day"), insert("failed", "30 days")

	n, err := q.CleanupDone(ctx)
	if err != nil || n != 1 {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if _, err := sqlcgen.New(pool).GetTask(ctx, oldID); err == nil {
		t.Error("old done task still exists")
	}
	for _, id := range []int64{newID, failedID} {
		if _, err := sqlcgen.New(pool).GetTask(ctx, id); err != nil {
			t.Errorf("task %d was deleted: %v", id, err)
		}
	}
}

func TestShutdownReleasesRunningTask(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	started := make(chan struct{})
	q.Handle("block", 1, func(ctx context.Context, _ Task) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	ctx, cancel := context.WithCancel(context.Background())
	q.Start(ctx)
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "block"})
	<-started
	cancel()
	done := make(chan struct{})
	go func() { q.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Wait did not return after shutdown")
	}
	row := getTask(t, pool, res.ID)
	if row.State != "queued" || row.Attempts != 0 {
		t.Errorf("task after shutdown: state=%s attempts=%d", row.State, row.Attempts)
	}
}

func TestEnqueueWithoutKindFails(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	if _, err := q.Enqueue(context.Background(), EnqueueOptions{}); err == nil {
		t.Fatal("expected error")
	}
}

func TestPostponeRunsLaterWithoutCountingTheAttempt(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	var runs atomic.Int32
	q.Handle("wait", 1, func(_ context.Context, task Task) error {
		if runs.Add(1) < 3 {
			return Postpone(30*time.Millisecond, "account is banned")
		}
		if task.Attempts != 1 {
			t.Errorf("attempts = %d, a postponed run must not count", task.Attempts)
		}
		return nil
	})
	res, err := q.Enqueue(context.Background(), EnqueueOptions{Kind: "wait", MaxAttempts: 1})
	if err != nil {
		t.Fatal(err)
	}
	start(t, q)
	waitFor(t, "task done", func() bool { return getTask(t, pool, res.ID).State == "done" })
	if runs.Load() != 3 {
		t.Errorf("%d runs, want 3", runs.Load())
	}
	if !IsPostpone(Postpone(time.Second, "x")) || IsPostpone(errors.New("x")) {
		t.Error("IsPostpone is wrong")
	}
}

// Shutdown lets a running task finish, claims nothing new and returns nil.
func TestGracefulShutdownLetsRunningTaskFinish(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	started := make(chan struct{})
	release := make(chan struct{})
	var runs atomic.Int32
	q.Handle("slow", 1, func(_ context.Context, _ Task) error {
		if runs.Add(1) == 1 {
			close(started)
		}
		<-release // does not look at the context: it finishes by itself
		return nil
	})
	q.Start(context.Background())
	first, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "slow"})
	<-started
	second, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "slow"})

	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		done <- q.Shutdown(ctx)
	}()
	select {
	case err := <-done:
		t.Fatalf("Shutdown returned while a task was running: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Shutdown = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Shutdown did not return")
	}
	if row := getTask(t, pool, first.ID); row.State != "done" {
		t.Errorf("running task state = %s, want done", row.State)
	}
	if row := getTask(t, pool, second.ID); row.State != "queued" || runs.Load() != 1 {
		t.Errorf("second task: state=%s, runs=%d: a stopping queue must claim nothing", row.State, runs.Load())
	}
}

// When the timeout ends first, Shutdown interrupts the handler. The task goes
// back to the queue and no attempt is lost.
func TestShutdownTimeoutReleasesTask(t *testing.T) {
	pool := dbtest.Pool(t)
	q := New(pool, fastOpts())
	started := make(chan struct{})
	q.Handle("block", 1, func(ctx context.Context, _ Task) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	q.Start(context.Background())
	res, _ := q.Enqueue(context.Background(), EnqueueOptions{Kind: "block"})
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	begin := time.Now()
	if err := q.Shutdown(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Shutdown = %v, want the deadline error", err)
	}
	if time.Since(begin) > 3*time.Second {
		t.Error("Shutdown took too long")
	}
	row := getTask(t, pool, res.ID)
	if row.State != "queued" || row.Attempts != 0 {
		t.Errorf("task after shutdown: state=%s attempts=%d", row.State, row.Attempts)
	}
}
