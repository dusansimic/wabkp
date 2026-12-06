// Package media downloads the media files of messages from WhatsApp to S3.
//
// A media row (app.media) is one file of one account, found by the plaintext
// SHA-256. The same file in many chats is one row and one S3 object. A task
// "media.download" takes a row through the states
//
//	pending -> downloading -> stored
//	                       -> retry_requested -> pending (phone sent a new path)
//	                       -> unavailable | failed
//
// See plan section 5.5.
package media

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

// Task kinds of the queue.
const (
	// TaskDownload downloads one media file. Payload: {"media_id": N}.
	TaskDownload = "media.download"
	// TaskSweep gives the open media retry requests without an answer a new try.
	TaskSweep = "media.sweep"
	// TaskAvatars stores the profile pictures of a job. Payload: {"job_id": N}.
	TaskAvatars = "media.avatars"
)

const (
	// MaxRetryCycles is the number of media retry requests for one file.
	MaxRetryCycles = 3
	// DefaultRetryTimeout is the time the phone has to answer a retry request.
	DefaultRetryTimeout = 10 * time.Minute
	// DefaultRetryInterval is the minimum time between two retry receipts of one account.
	DefaultRetryInterval = 3 * time.Second
	// DefaultAvatarInterval is the minimum time between two profile picture requests of one account.
	DefaultAvatarInterval = 2 * time.Second

	sweepInterval = time.Minute
	// waitForAccount is the delay of a task whose account cannot be used now.
	waitForAccount = time.Minute
)

// Objects is the object storage. storage.Store does.
type Objects interface {
	Upload(ctx context.Context, key string, body io.Reader, contentType string) error
	Delete(ctx context.Context, key string) error
}

// Clients gives the WhatsApp client of an account. wa.Manager does.
type Clients interface {
	Client(accountID int64) (wa.Client, bool)
}

// Accounts reads accounts. wa.AccountStore does.
type Accounts interface {
	Get(ctx context.Context, id int64) (wa.Account, error)
}

// Enqueuer adds tasks. queue.Queue does.
type Enqueuer interface {
	Enqueue(ctx context.Context, o queue.EnqueueOptions) (queue.Enqueued, error)
}

// Options configure the Service.
type Options struct {
	Pool     *pgxpool.Pool
	Objects  Objects
	Clients  Clients
	Accounts Accounts
	Queue    Enqueuer
	Log      *slog.Logger
	// KeyPrefix is put before all S3 keys. Tests use it. Empty in production.
	KeyPrefix string
	// TmpDir holds the files while they are downloaded. Default os.TempDir()/wabkp.
	TmpDir string
	// Concurrency is the number of parallel downloads. Default 3.
	Concurrency int
	// RetryInterval is the minimum time between two media retry receipts of
	// an account. Default 3 seconds.
	RetryInterval time.Duration
	// RetryTimeout is the time the phone has to answer a retry request.
	// Default 10 minutes.
	RetryTimeout time.Duration
	// AvatarInterval is the minimum time between two profile picture requests
	// of an account. Default 2 seconds.
	AvatarInterval time.Duration
	// HTTPClient downloads profile pictures. Default: a client with a 30 s timeout.
	HTTPClient *http.Client
	// Now gives the current time. Default time.Now.
	Now func() time.Time
}

// Service is the media worker.
type Service struct {
	pool     *pgxpool.Pool
	q        *sqlcgen.Queries
	objects  Objects
	clients  Clients
	accounts Accounts
	queue    Enqueuer
	log      *slog.Logger

	prefix         string
	tmpDir         string
	concurrency    int
	retryInterval  time.Duration
	retryTimeout   time.Duration
	avatarInterval time.Duration
	http           *http.Client
	now            func() time.Time

	retrySpacer  spacer
	avatarSpacer spacer
}

// New creates the service.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Concurrency < 1 {
		o.Concurrency = 3
	}
	if o.RetryInterval <= 0 {
		o.RetryInterval = DefaultRetryInterval
	}
	if o.RetryTimeout <= 0 {
		o.RetryTimeout = DefaultRetryTimeout
	}
	if o.AvatarInterval <= 0 {
		o.AvatarInterval = DefaultAvatarInterval
	}
	if o.HTTPClient == nil {
		o.HTTPClient = &http.Client{Timeout: 30 * time.Second}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Service{
		pool: o.Pool, q: sqlcgen.New(o.Pool), objects: o.Objects, clients: o.Clients,
		accounts: o.Accounts, queue: o.Queue, log: o.Log,
		prefix: o.KeyPrefix, tmpDir: o.TmpDir, concurrency: o.Concurrency,
		retryInterval: o.RetryInterval, retryTimeout: o.RetryTimeout, avatarInterval: o.AvatarInterval,
		http: o.HTTPClient, now: o.Now,
	}
}

// ObjectKey is the S3 key of a media file.
func (s *Service) ObjectKey(accountID int64, sha []byte) string {
	prefix := ""
	if len(sha) > 0 {
		prefix = fmt.Sprintf("%02x", sha[0])
	}
	return fmt.Sprintf("%smedia/%d/%s/%x", s.prefix, accountID, prefix, sha)
}

// Subscribe connects the service to the event router.
func (s *Service) Subscribe(r *wa.Router) {
	wa.Subscribe(r, s.HandleMediaRetry)
}

// RegisterTasks adds the task handlers to the queue.
func (s *Service) RegisterTasks(q *queue.Queue) {
	q.Handle(TaskDownload, s.concurrency, s.runDownload)
	q.Handle(TaskSweep, 1, func(ctx context.Context, _ queue.Task) error {
		_, err := s.SweepRetries(ctx)
		return err
	})
	q.Handle(TaskAvatars, 2, s.runAvatars)
}

// RunSchedule queues the sweep task every minute until ctx ends.
func (s *Service) RunSchedule(ctx context.Context) {
	if s.queue == nil {
		return
	}
	enqueue := func() {
		_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{Kind: TaskSweep, DedupKey: TaskSweep, MaxAttempts: 3})
		if err != nil && ctx.Err() == nil {
			s.log.Error("schedule media sweep", "error", err)
		}
	}
	enqueue()
	t := time.NewTicker(sweepInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			enqueue()
		}
	}
}

// EnqueueDownload queues the download of a media row. A file that is queued
// or running is not queued twice.
func (s *Service) EnqueueDownload(ctx context.Context, mediaID int64) error {
	_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
		Kind:     TaskDownload,
		Payload:  downloadPayload{MediaID: mediaID},
		DedupKey: fmt.Sprintf("%s:%d", TaskDownload, mediaID),
	})
	return err
}

type downloadPayload struct {
	MediaID int64 `json:"media_id"`
}

// spacer keeps a minimum time between events of one key (an account). It
// reserves slots, so many callers wait in line without holding a lock.
type spacer struct {
	mu   sync.Mutex
	next map[int64]time.Time
}

// wait blocks until the caller's slot. It returns the context error if ctx ends first.
func (sp *spacer) wait(ctx context.Context, key int64, interval time.Duration) error {
	sp.mu.Lock()
	if sp.next == nil {
		sp.next = make(map[int64]time.Time)
	}
	at := sp.next[key]
	if now := time.Now(); at.Before(now) {
		at = now
	}
	sp.next[key] = at.Add(interval)
	sp.mu.Unlock()

	d := time.Until(at)
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
