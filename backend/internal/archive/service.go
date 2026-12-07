package archive

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
)

// Task kinds of the queue.
const (
	// TaskSeal seals staged rows. Payload: {"chat_id": N}. chat_id 0 means
	// all chats that the seal policy selects.
	TaskSeal = "archive.seal"
	// TaskCompact merges small segments.
	TaskCompact = "archive.compact"
	// TaskSweep deletes S3 objects that have no segment row.
	TaskSweep = "archive.sweep"
	// TaskTrainDict trains a new dictionary for an account. Payload:
	// {"account_id": N}. The seal task queues it; sealing does not wait.
	TaskTrainDict = "archive.train_dict"
)

// Schedule of the periodic tasks.
const (
	sealInterval    = 10 * time.Minute
	compactInterval = 24 * time.Hour
	sweepInterval   = 24 * time.Hour
	// firstDailyDelay is the wait before the first compaction and sweep after
	// the start. It keeps them away from the start-up work.
	firstDailyDelay = 15 * time.Minute

	// defaultOrphanMinAge protects objects of a seal that is still running.
	defaultOrphanMinAge = time.Hour
	// defaultCacheBytes is the size of the decoded segment cache.
	defaultCacheBytes = 64 << 20
)

// Objects is the object storage (S3). storage.Store does.
type Objects interface {
	Put(ctx context.Context, key string, body []byte, contentType string) error
	Get(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, key string) error
	List(ctx context.Context, prefix string, fn func(page []storage.Object) error) error
}

// Enqueuer adds tasks. queue.Queue does.
type Enqueuer interface {
	Enqueue(ctx context.Context, o queue.EnqueueOptions) (queue.Enqueued, error)
}

// Options configure the Service.
type Options struct {
	Pool    *pgxpool.Pool
	Objects Objects
	// Queue is used to schedule the periodic tasks. It can be nil in tests.
	Queue Enqueuer
	Log   *slog.Logger
	// KeyPrefix is put before all S3 keys. Tests use it. Empty in production.
	KeyPrefix string
	// Codec is the segment codec. Default: NewCodec().
	Codec *Codec
	// CacheBytes bounds the cache of decoded segments. Default 64 MiB.
	CacheBytes int64
	// OrphanMinAge is the minimum age of an object that the orphan sweep may
	// delete. Default 1 hour.
	OrphanMinAge time.Duration
	// Now gives the current time. Default time.Now. Tests set it.
	Now func() time.Time
}

// Service is the archive: sealer, compactor, sweep and reader.
type Service struct {
	pool    *pgxpool.Pool
	q       *sqlcgen.Queries
	objects Objects
	queue   Enqueuer
	log     *slog.Logger
	codec   *Codec
	cache   *segmentCache

	prefix       string
	orphanMinAge time.Duration
	now          func() time.Time

	chatLocks    sync.Map // chat ID -> *sync.Mutex
	accountLocks sync.Map // account ID -> *sync.Mutex

	// afterUpload runs between the S3 upload and the database transaction of a
	// seal or a merge. Tests use it to simulate a crash.
	afterUpload func() error
}

// New creates the service.
func New(o Options) (*Service, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Codec == nil {
		c, err := NewCodec()
		if err != nil {
			return nil, err
		}
		o.Codec = c
	}
	if o.CacheBytes <= 0 {
		o.CacheBytes = defaultCacheBytes
	}
	if o.OrphanMinAge <= 0 {
		o.OrphanMinAge = defaultOrphanMinAge
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Service{
		pool:         o.Pool,
		q:            sqlcgen.New(o.Pool),
		objects:      o.Objects,
		queue:        o.Queue,
		log:          o.Log,
		codec:        o.Codec,
		cache:        newSegmentCache(o.CacheBytes),
		prefix:       o.KeyPrefix,
		orphanMinAge: o.OrphanMinAge,
		now:          o.Now,
	}, nil
}

func (s *Service) chatLock(chatID int64) *sync.Mutex {
	m, _ := s.chatLocks.LoadOrStore(chatID, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func (s *Service) accountLock(accountID int64) *sync.Mutex {
	m, _ := s.accountLocks.LoadOrStore(accountID, &sync.Mutex{})
	return m.(*sync.Mutex)
}

func (s *Service) segmentKey(accountID, chatID, segmentID int64) string {
	return fmt.Sprintf("%sarchive/%d/%d/%d.wseg", s.prefix, accountID, chatID, segmentID)
}

func tsz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// RegisterTasks adds the handlers of the archive tasks to the queue.
func (s *Service) RegisterTasks(q *queue.Queue) {
	q.Handle(TaskSeal, 1, s.runSeal)
	q.Handle(TaskCompact, 1, func(ctx context.Context, _ queue.Task) error {
		_, err := s.Compact(ctx)
		return err
	})
	q.Handle(TaskTrainDict, 1, s.runTrainDict)
	q.Handle(TaskSweep, 1, func(ctx context.Context, _ queue.Task) error {
		_, err := s.SweepOrphans(ctx)
		return err
	})
}

// RunSchedule enqueues the periodic tasks until ctx ends: the seal task every
// 10 minutes, the compaction and the orphan sweep every day. The tasks have
// dedup keys, so a slow task is not queued twice.
func (s *Service) RunSchedule(ctx context.Context) {
	if s.queue == nil {
		return
	}
	enqueue := func(kind string, delay time.Duration) {
		_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
			Kind: kind, DedupKey: kind, RunAt: s.now().Add(delay), MaxAttempts: 3,
		})
		if err != nil && ctx.Err() == nil {
			s.log.Error("schedule archive task", "kind", kind, "error", err)
		}
	}
	enqueue(TaskSeal, time.Minute)
	enqueue(TaskCompact, firstDailyDelay)
	enqueue(TaskSweep, firstDailyDelay)

	seal := time.NewTicker(sealInterval)
	defer seal.Stop()
	compact := time.NewTicker(compactInterval)
	defer compact.Stop()
	sweep := time.NewTicker(sweepInterval)
	defer sweep.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-seal.C:
			enqueue(TaskSeal, 0)
		case <-compact.C:
			enqueue(TaskCompact, 0)
		case <-sweep.C:
			enqueue(TaskSweep, 0)
		}
	}
}

// EnqueueSealChat queues a seal of one chat (the seal policy does not apply).
// P5 uses it when a snapshot import has finished and the caller must not wait.
func (s *Service) EnqueueSealChat(ctx context.Context, chatID int64) error {
	if s.queue == nil {
		return fmt.Errorf("archive: no queue")
	}
	_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
		Kind: TaskSeal, Payload: sealPayload{ChatID: chatID}, DedupKey: fmt.Sprintf("%s:%d", TaskSeal, chatID),
	})
	return err
}
