// Package queue is a small job queue on Postgres.
//
// Tasks live in app.tasks. A worker takes a task with
// UPDATE ... FOR UPDATE SKIP LOCKED, so many workers (and processes) never
// take the same task. A running task has a lease (locked_until). The worker
// extends the lease with a heartbeat. If the worker dies, the lease runs out
// and the task goes back to the queue.
//
// A failed handler is retried with exponential backoff (1 minute, doubled each
// time, at most 6 hours). After max_attempts the task is "failed".
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
)

const (
	// DefaultMaxAttempts is used when EnqueueOptions.MaxAttempts is 0.
	DefaultMaxAttempts = 8

	defaultPollInterval        = 2 * time.Second
	defaultLease               = 2 * time.Minute
	defaultMaintenanceInterval = 30 * time.Second
	defaultCleanupInterval     = time.Hour
	defaultDoneRetention       = 7 * 24 * time.Hour

	minBackoff = time.Minute
	maxBackoff = 6 * time.Hour
)

// Task is a claimed task, as given to a handler.
type Task struct {
	ID          int64
	Kind        string
	Payload     json.RawMessage
	Attempts    int // including the current run
	MaxAttempts int
	DedupKey    string
}

// Decode reads the payload into v.
func (t Task) Decode(v any) error {
	if err := json.Unmarshal(t.Payload, v); err != nil {
		return Permanent(fmt.Errorf("decode payload of task %d: %w", t.ID, err))
	}
	return nil
}

// Handler runs a task. A nil result completes the task. An error retries it
// later. An error wrapped with Permanent fails it at once. ctx ends when the
// queue stops or when the lease is lost.
type Handler func(ctx context.Context, task Task) error

type permanentError struct{ err error }

func (e permanentError) Error() string { return e.err.Error() }
func (e permanentError) Unwrap() error { return e.err }

// Permanent marks an error as final: the task is not retried.
func Permanent(err error) error {
	if err == nil {
		return nil
	}
	return permanentError{err}
}

type postponeError struct {
	delay  time.Duration
	reason string
}

func (e postponeError) Error() string { return "postponed: " + e.reason }

// Postpone is a handler result that runs the task again after the delay,
// without counting an attempt. Use it when the task must wait for something
// (for example for an account that is banned or offline) and did not fail.
func Postpone(delay time.Duration, reason string) error {
	return postponeError{delay: delay, reason: reason}
}

// IsPostpone tells if the error is a result of Postpone.
func IsPostpone(err error) bool { return errors.As(err, new(postponeError)) }

// EnqueueOptions describe a new task.
type EnqueueOptions struct {
	Kind string
	// Payload is stored as JSON. Nil means an empty object.
	Payload any
	// RunAt is the earliest start time. Zero means now.
	RunAt time.Time
	// MaxAttempts is the number of tries. Zero means DefaultMaxAttempts.
	MaxAttempts int
	// DedupKey, if set, is unique among queued and running tasks.
	DedupKey string
}

// Enqueued is the result of Enqueue.
type Enqueued struct {
	// ID is the ID of the new task. It is 0 if the task was not created.
	ID int64
	// Created is false if a task with the same DedupKey is queued or running.
	Created bool
}

// Options configure a Queue. Zero values give the defaults.
type Options struct {
	Log *slog.Logger
	// PollInterval is how often an idle worker looks for tasks.
	PollInterval time.Duration
	// Lease is the time a running task is protected. The heartbeat runs at a
	// third of it.
	Lease time.Duration
	// MaintenanceInterval is how often stale leases are recovered.
	MaintenanceInterval time.Duration
	// CleanupInterval is how often old done tasks are deleted.
	CleanupInterval time.Duration
	// DoneRetention is how long done tasks stay. Default 7 days.
	DoneRetention time.Duration
	// Backoff gives the delay before the retry after the given failed attempt
	// (1 for the first). Default: 1 minute doubled each time, at most 6 hours.
	Backoff func(attempt int) time.Duration
}

// Queue enqueues tasks and runs the workers.
type Queue struct {
	pool *pgxpool.Pool
	q    *sqlcgen.Queries
	log  *slog.Logger
	opts Options

	mu       sync.Mutex
	handlers map[string]*kindHandler
	started  bool
	wg       sync.WaitGroup

	// stopCh is closed by Shutdown: the workers claim no new tasks. hardStop
	// cancels the context of the running handlers.
	stopCh   chan struct{}
	stopOnce sync.Once
	hardStop context.CancelFunc
}

type kindHandler struct {
	concurrency int
	fn          Handler
	// wake has room for one signal per worker.
	wake chan struct{}
}

// New returns a queue that uses the pool.
func New(pool *pgxpool.Pool, opts Options) *Queue {
	if opts.Log == nil {
		opts.Log = slog.New(slog.DiscardHandler)
	}
	if opts.PollInterval <= 0 {
		opts.PollInterval = defaultPollInterval
	}
	if opts.Lease <= 0 {
		opts.Lease = defaultLease
	}
	if opts.MaintenanceInterval <= 0 {
		opts.MaintenanceInterval = defaultMaintenanceInterval
	}
	if opts.CleanupInterval <= 0 {
		opts.CleanupInterval = defaultCleanupInterval
	}
	if opts.DoneRetention <= 0 {
		opts.DoneRetention = defaultDoneRetention
	}
	if opts.Backoff == nil {
		opts.Backoff = DefaultBackoff
	}
	return &Queue{
		pool:     pool,
		q:        sqlcgen.New(pool),
		log:      opts.Log,
		opts:     opts,
		handlers: make(map[string]*kindHandler),
		stopCh:   make(chan struct{}),
	}
}

// DefaultBackoff is 1 minute for the first failure, then doubled, at most 6 hours.
func DefaultBackoff(attempt int) time.Duration {
	d := minBackoff
	for i := 1; i < attempt; i++ {
		d *= 2
		if d >= maxBackoff {
			return maxBackoff
		}
	}
	return d
}

// Handle registers the handler of a kind with a worker pool of the given
// size. Call it before Start.
func (q *Queue) Handle(kind string, concurrency int, fn Handler) {
	if concurrency < 1 {
		concurrency = 1
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.started {
		panic("queue: Handle called after Start")
	}
	if _, ok := q.handlers[kind]; ok {
		panic("queue: handler registered twice for kind " + kind)
	}
	q.handlers[kind] = &kindHandler{concurrency: concurrency, fn: fn, wake: make(chan struct{}, concurrency)}
}

// Enqueue adds a task.
func (q *Queue) Enqueue(ctx context.Context, o EnqueueOptions) (Enqueued, error) {
	if o.Kind == "" {
		return Enqueued{}, errors.New("queue: task kind is empty")
	}
	payload := []byte("{}")
	if o.Payload != nil {
		b, err := json.Marshal(o.Payload)
		if err != nil {
			return Enqueued{}, fmt.Errorf("queue: encode payload: %w", err)
		}
		payload = b
	}
	runAt := o.RunAt
	if runAt.IsZero() {
		runAt = time.Now()
	}
	maxAttempts := o.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = DefaultMaxAttempts
	}
	var dedup pgtype.Text
	if o.DedupKey != "" {
		dedup = pgtype.Text{String: o.DedupKey, Valid: true}
	}
	row, err := q.q.EnqueueTask(ctx, sqlcgen.EnqueueTaskParams{
		Kind:        o.Kind,
		Payload:     payload,
		RunAt:       pgtype.Timestamptz{Time: runAt, Valid: true},
		MaxAttempts: int32(maxAttempts),
		DedupKey:    dedup,
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Enqueued{}, nil // a task with this key exists
	}
	if err != nil {
		return Enqueued{}, fmt.Errorf("enqueue task %q: %w", o.Kind, err)
	}
	q.wake(o.Kind)
	return Enqueued{ID: row.ID, Created: true}, nil
}

// wake tells an idle worker of the kind that a task may be ready.
func (q *Queue) wake(kind string) {
	q.mu.Lock()
	h := q.handlers[kind]
	q.mu.Unlock()
	if h == nil {
		return
	}
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

// Start runs the workers and the maintenance loop until ctx ends. It returns
// at once. Call Wait to wait until all running handlers have finished.
//
// When ctx ends, running handlers are interrupted at once (their tasks go back
// to the queue). For a calm stop use Shutdown instead.
func (q *Queue) Start(ctx context.Context) {
	q.mu.Lock()
	if q.started {
		q.mu.Unlock()
		return
	}
	q.started = true
	ctx, q.hardStop = context.WithCancel(ctx)
	handlers := make(map[string]*kindHandler, len(q.handlers))
	for k, h := range q.handlers {
		handlers[k] = h
	}
	q.mu.Unlock()

	for kind, h := range handlers {
		for range h.concurrency {
			q.wg.Go(func() { q.work(ctx, kind, h) })
		}
	}
	q.wg.Go(func() { q.maintain(ctx) })
}

// Wait blocks until all workers have stopped. They stop after the context
// of Start ends and the running handlers return.
func (q *Queue) Wait() { q.wg.Wait() }

// Shutdown stops the queue calmly. The workers claim no new tasks and the
// running tasks may finish. If they are not done when ctx ends, the handlers
// are interrupted: their tasks go back to the queue, without a failed
// attempt, and run again at the next start. Shutdown waits until all workers
// have returned. It returns ctx.Err() if it had to interrupt tasks.
func (q *Queue) Shutdown(ctx context.Context) error {
	q.stopOnce.Do(func() { close(q.stopCh) })
	done := make(chan struct{})
	go func() {
		q.wg.Wait()
		close(done)
	}()
	var err error
	select {
	case <-done:
	case <-ctx.Done():
		q.log.Warn("tasks are still running at the shutdown timeout, interrupting them")
		err = ctx.Err()
		if q.hardStop != nil {
			q.hardStop()
		}
		<-done
	}
	if q.hardStop != nil {
		q.hardStop()
	}
	return err
}

func (q *Queue) work(ctx context.Context, kind string, h *kindHandler) {
	for ctx.Err() == nil && !q.stopping() {
		task, ok, err := q.claim(ctx, kind)
		if err != nil {
			if ctx.Err() == nil {
				q.log.Error("claim task", "kind", kind, "error", err)
			}
		}
		if ok {
			q.run(ctx, task, h.fn)
			continue
		}
		timer := time.NewTimer(q.opts.PollInterval)
		select {
		case <-ctx.Done():
		case <-q.stopCh:
		case <-h.wake:
		case <-timer.C:
		}
		timer.Stop()
	}
}

func (q *Queue) stopping() bool {
	select {
	case <-q.stopCh:
		return true
	default:
		return false
	}
}

func (q *Queue) claim(ctx context.Context, kind string) (Task, bool, error) {
	rows, err := q.q.ClaimTasks(ctx, sqlcgen.ClaimTasksParams{
		Kind:         kind,
		BatchSize:    1,
		LeaseSeconds: q.opts.Lease.Seconds(),
	})
	if err != nil || len(rows) == 0 {
		return Task{}, false, err
	}
	r := rows[0]
	t := Task{
		ID:          r.ID,
		Kind:        r.Kind,
		Payload:     json.RawMessage(r.Payload),
		Attempts:    int(r.Attempts),
		MaxAttempts: int(r.MaxAttempts),
	}
	if r.DedupKey.Valid {
		t.DedupKey = r.DedupKey.String
	}
	return t, true, nil
}

// run executes one task with a heartbeat and stores the result.
func (q *Queue) run(ctx context.Context, task Task, fn Handler) {
	runCtx, cancel := context.WithCancel(ctx)
	hbDone := make(chan struct{})
	go func() {
		defer close(hbDone)
		q.heartbeat(runCtx, cancel, task.ID)
	}()

	err := call(runCtx, fn, task)

	cancel()
	<-hbDone

	// The result must be saved even if the queue is stopping.
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer saveCancel()
	q.finish(saveCtx, ctx.Err() != nil, task, err)
}

// call runs the handler and turns a panic into an error.
func call(ctx context.Context, fn Handler, task Task) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("handler panic: %v", r)
		}
	}()
	return fn(ctx, task)
}

func (q *Queue) heartbeat(ctx context.Context, lost context.CancelFunc, id int64) {
	ticker := time.NewTicker(q.opts.Lease / 3)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			n, err := q.q.ExtendTaskLease(ctx, sqlcgen.ExtendTaskLeaseParams{ID: id, LeaseSeconds: q.opts.Lease.Seconds()})
			if err != nil {
				// Keep trying. The lease lasts for three heartbeats.
				if ctx.Err() == nil {
					q.log.Warn("extend task lease", "task", id, "error", err)
				}
				continue
			}
			if n == 0 {
				q.log.Error("task lease was lost, stopping the handler", "task", id)
				lost()
				return
			}
		}
	}
}

func (q *Queue) finish(ctx context.Context, stopping bool, task Task, err error) {
	var perr error
	switch {
	case err == nil:
		perr = q.q.CompleteTask(ctx, task.ID)
	case stopping:
		// The queue is shutting down. Run the task again later, no failure.
		q.log.Info("task interrupted by shutdown, will run again", "task", task.ID, "kind", task.Kind)
		perr = q.q.ReleaseTask(ctx, task.ID)
	case errors.As(err, new(postponeError)):
		var pp postponeError
		errors.As(err, &pp)
		perr = q.q.PostponeTask(ctx, sqlcgen.PostponeTaskParams{
			ID:    task.ID,
			RunAt: pgtype.Timestamptz{Time: time.Now().Add(pp.delay), Valid: true},
		})
	default:
		var perm permanentError
		isPermanent := errors.As(err, &perm)
		if isPermanent || task.Attempts >= task.MaxAttempts {
			q.log.Error("task failed", "task", task.ID, "kind", task.Kind, "attempts", task.Attempts, "error", err)
			perr = q.q.FailTask(ctx, sqlcgen.FailTaskParams{ID: task.ID, LastError: err.Error()})
		} else {
			delay := q.opts.Backoff(task.Attempts)
			q.log.Warn("task failed, will retry", "task", task.ID, "kind", task.Kind, "attempt", task.Attempts, "retry_in", delay, "error", err)
			perr = q.q.RetryTask(ctx, sqlcgen.RetryTaskParams{
				ID:        task.ID,
				RunAt:     pgtype.Timestamptz{Time: time.Now().Add(delay), Valid: true},
				LastError: err.Error(),
			})
		}
	}
	if perr != nil {
		// The lease runs out and recovery handles the task.
		q.log.Error("save task result", "task", task.ID, "error", perr)
	}
}

func (q *Queue) maintain(ctx context.Context) {
	q.cleanup(ctx)
	maint := time.NewTicker(q.opts.MaintenanceInterval)
	defer maint.Stop()
	clean := time.NewTicker(q.opts.CleanupInterval)
	defer clean.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.stopCh:
			return
		case <-maint.C:
			if n, err := q.RecoverStale(ctx); err != nil {
				if ctx.Err() == nil {
					q.log.Error("recover stale tasks", "error", err)
				}
			} else if n > 0 {
				q.log.Warn("recovered tasks with an expired lease", "count", n)
			}
		case <-clean.C:
			q.cleanup(ctx)
		}
	}
}

func (q *Queue) cleanup(ctx context.Context) {
	if _, err := q.CleanupDone(ctx); err != nil && ctx.Err() == nil {
		q.log.Error("delete old tasks", "error", err)
	}
}

// RecoverStale puts running tasks with an expired lease back in the queue (or
// marks them failed if they are out of attempts). It returns the number of
// tasks. The maintenance loop calls it. It is exported for tests.
func (q *Queue) RecoverStale(ctx context.Context) (int64, error) {
	return q.q.RecoverStaleTasks(ctx)
}

// CleanupDone deletes done tasks older than the retention time.
func (q *Queue) CleanupDone(ctx context.Context) (int64, error) {
	return q.q.DeleteOldDoneTasks(ctx, pgtype.Timestamptz{Time: time.Now().Add(-q.opts.DoneRetention), Valid: true})
}
