// Package jobs runs the backup jobs. A job backs up one chat. This package
// owns the job state machine (plan section 5.3), the operations of the
// BackupService (create, update, pause, delete, ...) and the progress counters.
//
// States: created -> importing -> [deep_history] -> media -> live | done.
// A paused job keeps its state and does nothing until it is resumed.
package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.mau.fi/whatsmeow/types"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/history"
	"github.com/dusansimic/wabkp/backend/internal/ingest"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

// Task kinds of the queue. Payload: {"job_id": N}.
const (
	// TaskRun moves a job through importing and media (and starts the deep history step).
	TaskRun = "jobs.run"
	// TaskDeep runs the deep history step. It can take hours, so it has its own worker pool.
	TaskDeep = "jobs.deep"
)

// Modes and states as stored in the database.
const (
	ModeContinuous = "continuous"
	ModeSnapshot   = "snapshot"

	StateCreated     = "created"
	StateImporting   = "importing"
	StateDeepHistory = "deep_history"
	StateMedia       = "media"
	StateLive        = "live"
	StateDone        = "done"
	StateFailed      = "failed"
)

// Content kind bits of backup_jobs.content_kinds. The bit of a media message
// kind is (kind number - 1).
const (
	BitText      int16 = 1 << 0
	BitPhotos    int16 = 1 << 1
	BitVideos    int16 = 1 << 2
	BitVideoNote int16 = 1 << 3
	BitVoice     int16 = 1 << 4
	BitAudio     int16 = 1 << 5
	BitDocuments int16 = 1 << 6
	BitStickers  int16 = 1 << 7
	// DefaultKinds is the checklist default: everything except stickers.
	DefaultKinds = BitText | BitPhotos | BitVideos | BitVideoNote | BitVoice | BitAudio | BitDocuments
)

const (
	// mediaPageSize is the number of media rows queued in one step.
	mediaPageSize = 1000
	// waitForAccount is the delay of a step whose account cannot be used now.
	waitForAccount = 30 * time.Second
	// mediaCheckInterval is how often a snapshot job checks its media.
	mediaCheckInterval = 15 * time.Second
	// maxEmptyTries is the number of history requests without answer or progress before the job stops asking.
	maxEmptyTries = 3
)

// Errors of the service.
var (
	ErrJobNotFound   = errors.New("job not found")
	ErrChatNotFound  = errors.New("chat not found")
	ErrInvalidConfig = errors.New("invalid job config")
	// ErrWrongState means the operation does not fit the state of the job.
	ErrWrongState = errors.New("the job is in a state that does not allow this")
)

// AlreadyHasJobError says which chats have a job already.
type AlreadyHasJobError struct{ ChatIDs []int64 }

func (e *AlreadyHasJobError) Error() string {
	return fmt.Sprintf("chats already have a backup job: %v", e.ChatIDs)
}

// Config is the user configuration of a job.
type Config struct {
	Mode string
	// Kinds is the bit set of content kinds. The text bit is always added.
	Kinds          int16
	From, To       *time.Time
	FetchOlder     bool
	IncludeAvatars bool
}

func (c Config) validate() error {
	if c.Mode != ModeContinuous && c.Mode != ModeSnapshot {
		return fmt.Errorf("%w: unknown mode %q", ErrInvalidConfig, c.Mode)
	}
	if c.From != nil && c.To != nil && c.To.Before(*c.From) {
		return fmt.Errorf("%w: the end of the date range is before its start", ErrInvalidConfig)
	}
	if c.Kinds < 0 || c.Kinds >= 1<<8 {
		return fmt.Errorf("%w: unknown content kinds", ErrInvalidConfig)
	}
	return nil
}

func tz(t *time.Time) pgtype.Timestamptz {
	if t == nil {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: *t, Valid: true}
}

// Archive is the part of archive.Service that jobs use.
type Archive interface {
	SealChatNow(ctx context.Context, chatID int64) (archive.SealResult, error)
	DeleteChatSegments(ctx context.Context, chatID int64) error
}

// Importer is the part of ingest.Service that jobs use.
type Importer interface {
	ImportChatFromInbox(ctx context.Context, accountID int64, chatJID string, from, to time.Time) (ingest.ImportResult, error)
}

// Media is the part of media.Service that jobs use.
type Media interface {
	EnqueueDownload(ctx context.Context, mediaID int64) error
	EnqueueAvatars(ctx context.Context, jobID int64) error
}

// Fetcher is the part of history.Fetcher that jobs use.
type Fetcher interface {
	Request(ctx context.Context, accountID int64, cli wa.Client, chatJIDs []string, oldest types.MessageInfo) (history.Result, error)
}

// Objects is the object storage.
type Objects interface {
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

// Options are the dependencies of the Service.
type Options struct {
	Pool     *pgxpool.Pool
	Archive  Archive
	Importer Importer
	Media    Media
	Fetcher  Fetcher
	Objects  Objects
	Clients  Clients
	Accounts Accounts
	Queue    Enqueuer
	Log      *slog.Logger
	// MediaCheckInterval is how often a snapshot job checks its media.
	// Default 15 seconds. Tests set it low.
	MediaCheckInterval time.Duration
	// Now gives the current time. Default time.Now.
	Now func() time.Time
}

// Service runs backup jobs.
type Service struct {
	pool     *pgxpool.Pool
	q        *sqlcgen.Queries
	archive  Archive
	importer Importer
	media    Media
	fetcher  Fetcher
	objects  Objects
	clients  Clients
	accounts Accounts
	queue    Enqueuer
	log      *slog.Logger

	mediaCheck time.Duration
	now        func() time.Time
}

// New creates the service.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.MediaCheckInterval <= 0 {
		o.MediaCheckInterval = mediaCheckInterval
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return &Service{
		pool: o.Pool, q: sqlcgen.New(o.Pool), archive: o.Archive, importer: o.Importer, media: o.Media,
		fetcher: o.Fetcher, objects: o.Objects, clients: o.Clients, accounts: o.Accounts, queue: o.Queue,
		log: o.Log, mediaCheck: o.MediaCheckInterval, now: o.Now,
	}
}

// RegisterTasks adds the task handlers to the queue.
func (s *Service) RegisterTasks(q *queue.Queue) {
	q.Handle(TaskRun, 4, s.runTask(s.Run))
	q.Handle(TaskDeep, 8, s.runTask(s.Deep))
}

type taskPayload struct {
	JobID int64 `json:"job_id"`
}

// Enqueue queues a run of the job state machine.
func (s *Service) enqueue(ctx context.Context, kind string, jobID int64) error {
	_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
		Kind: kind, Payload: taskPayload{JobID: jobID}, DedupKey: fmt.Sprintf("%s:%d", kind, jobID),
	})
	return err
}

// Start queues a run for every job that was running when the process stopped.
func (s *Service) Start(ctx context.Context) error {
	jobs, err := s.q.ListRunnableJobs(ctx)
	if err != nil {
		return fmt.Errorf("list runnable jobs: %w", err)
	}
	for _, j := range jobs {
		if err := s.enqueue(ctx, TaskRun, j.ID); err != nil {
			return err
		}
	}
	return nil
}

// CreateJobs creates one job per chat with the same config. If a chat has a
// job already, nothing is created and the error says which chats.
func (s *Service) CreateJobs(ctx context.Context, chatIDs []int64, cfg Config) ([]sqlcgen.AppBackupJob, error) {
	cfg.Kinds |= BitText
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if len(chatIDs) == 0 {
		return nil, fmt.Errorf("%w: no chats", ErrInvalidConfig)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	q := s.q.WithTx(tx)

	existing, err := q.ListJobChatIDs(ctx, chatIDs)
	if err != nil {
		return nil, fmt.Errorf("check existing jobs: %w", err)
	}
	if len(existing) > 0 {
		return nil, &AlreadyHasJobError{ChatIDs: existing}
	}
	out := make([]sqlcgen.AppBackupJob, 0, len(chatIDs))
	seen := map[int64]bool{}
	for _, id := range chatIDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		if _, err := q.GetChat(ctx, id); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil, fmt.Errorf("%w: %d", ErrChatNotFound, id)
			}
			return nil, err
		}
		job, err := q.InsertBackupJob(ctx, sqlcgen.InsertBackupJobParams{
			ChatID: id, Mode: cfg.Mode, ContentKinds: cfg.Kinds, FromTs: tz(cfg.From), ToTs: tz(cfg.To),
			FetchOlder: cfg.FetchOlder, IncludeAvatars: cfg.IncludeAvatars,
		})
		if err != nil {
			if isUniqueViolation(err) {
				return nil, &AlreadyHasJobError{ChatIDs: []int64{id}}
			}
			return nil, fmt.Errorf("insert job: %w", err)
		}
		out = append(out, job)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	for _, j := range out {
		if err := s.enqueue(ctx, TaskRun, j.ID); err != nil {
			return out, err
		}
	}
	return out, nil
}

func (s *Service) getJob(ctx context.Context, id int64) (sqlcgen.AppBackupJob, error) {
	job, err := s.q.GetBackupJob(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return job, ErrJobNotFound
	}
	return job, err
}

// UpdateJob changes the config of a job and applies the change: media of newly
// checked kinds is queued, media of unchecked kinds is skipped, a changed date
// range or a newly enabled "fetch older" runs the import again, and a changed
// mode moves the job between live and done.
func (s *Service) UpdateJob(ctx context.Context, id int64, cfg Config) (sqlcgen.AppBackupJob, error) {
	cfg.Kinds |= BitText
	if err := cfg.validate(); err != nil {
		return sqlcgen.AppBackupJob{}, err
	}
	old, err := s.getJob(ctx, id)
	if err != nil {
		return old, err
	}
	job, err := s.q.UpdateBackupJobConfig(ctx, sqlcgen.UpdateBackupJobConfigParams{
		ID: id, Mode: cfg.Mode, ContentKinds: cfg.Kinds, FromTs: tz(cfg.From), ToTs: tz(cfg.To),
		FetchOlder: cfg.FetchOlder, IncludeAvatars: cfg.IncludeAvatars,
	})
	if err != nil {
		return job, err
	}

	rangeChanged := !sameTime(old.FromTs, job.FromTs) || !sameTime(old.ToTs, job.ToTs)
	fetchTurnedOn := !old.FetchOlder && job.FetchOlder
	switch {
	case rangeChanged || fetchTurnedOn:
		// New messages may be wanted. Import again, then the media step runs.
		if job.State == StateDone || job.State == StateLive || job.State == StateFailed {
			if err := s.q.SetBackupJobState(ctx, sqlcgen.SetBackupJobStateParams{ID: id, State: StateImporting}); err != nil {
				return job, err
			}
		}
	case old.Mode != job.Mode:
		switch {
		case job.Mode == ModeContinuous && job.State == StateDone:
			if err := s.q.SetBackupJobState(ctx, sqlcgen.SetBackupJobStateParams{ID: id, State: StateLive}); err != nil {
				return job, err
			}
		case job.Mode == ModeSnapshot && job.State == StateLive:
			// Wait for the media, seal, finish.
			if err := s.q.SetBackupJobState(ctx, sqlcgen.SetBackupJobStateParams{ID: id, State: StateMedia}); err != nil {
				return job, err
			}
		}
	}
	if old.ContentKinds != job.ContentKinds {
		if _, err := s.q.UnskipWantedMedia(ctx, id2chat(job)); err != nil {
			return job, fmt.Errorf("unskip media: %w", err)
		}
		if err := s.reconcileMedia(ctx, job, nil, true); err != nil {
			return job, err
		}
	}
	if !old.IncludeAvatars && job.IncludeAvatars {
		if err := s.media.EnqueueAvatars(ctx, job.ID); err != nil {
			return job, err
		}
	}
	if err := s.enqueue(ctx, TaskRun, id); err != nil {
		return job, err
	}
	return s.getJob(ctx, id)
}

func id2chat(j sqlcgen.AppBackupJob) int64 { return j.ChatID }

func sameTime(a, b pgtype.Timestamptz) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || a.Time.Equal(b.Time)
}

// Pause stops the job. The state is kept. Live capture and media downloads
// of the job stop too.
func (s *Service) Pause(ctx context.Context, id int64) (sqlcgen.AppBackupJob, error) {
	if _, err := s.getJob(ctx, id); err != nil {
		return sqlcgen.AppBackupJob{}, err
	}
	return s.q.SetBackupJobPaused(ctx, sqlcgen.SetBackupJobPausedParams{ID: id, Paused: true})
}

// Resume continues a paused job from its state.
func (s *Service) Resume(ctx context.Context, id int64) (sqlcgen.AppBackupJob, error) {
	if _, err := s.getJob(ctx, id); err != nil {
		return sqlcgen.AppBackupJob{}, err
	}
	job, err := s.q.SetBackupJobPaused(ctx, sqlcgen.SetBackupJobPausedParams{ID: id, Paused: false})
	if err != nil {
		return job, err
	}
	return job, s.enqueue(ctx, TaskRun, id)
}

// RunSnapshotAgain imports a snapshot job again: inbox, older history if
// enabled, media, seal. Messages that are stored are not added twice.
func (s *Service) RunSnapshotAgain(ctx context.Context, id int64) (sqlcgen.AppBackupJob, error) {
	job, err := s.getJob(ctx, id)
	if err != nil {
		return job, err
	}
	if job.Mode != ModeSnapshot {
		return job, fmt.Errorf("%w: only snapshot jobs can run again", ErrWrongState)
	}
	if job.State != StateDone && job.State != StateFailed {
		return job, fmt.Errorf("%w: the job is still running", ErrWrongState)
	}
	if err := s.q.SetBackupJobState(ctx, sqlcgen.SetBackupJobStateParams{ID: id, State: StateImporting}); err != nil {
		return job, err
	}
	if err := s.enqueue(ctx, TaskRun, id); err != nil {
		return job, err
	}
	return s.getJob(ctx, id)
}

// RetryFailedMedia queues the failed media files of the job again. It returns their number.
func (s *Service) RetryFailedMedia(ctx context.Context, id int64) (int, error) {
	job, err := s.getJob(ctx, id)
	if err != nil {
		return 0, err
	}
	ids, err := s.q.ResetFailedMedia(ctx, job.ChatID)
	if err != nil {
		return 0, fmt.Errorf("reset failed media: %w", err)
	}
	for _, mid := range ids {
		if err := s.media.EnqueueDownload(ctx, mid); err != nil {
			return len(ids), err
		}
	}
	return len(ids), nil
}

// DeleteJob deletes a job. With deleteData it also deletes the messages of the
// chat (staged rows, segments and their objects) and the media files that no
// message of another chat uses. The chat stays in the catalog.
func (s *Service) DeleteJob(ctx context.Context, id int64, deleteData bool) error {
	job, err := s.getJob(ctx, id)
	if err != nil {
		return err
	}
	if !deleteData {
		return s.q.DeleteBackupJob(ctx, id)
	}
	// Stop the runners and the live capture first.
	if _, err := s.q.SetBackupJobPaused(ctx, sqlcgen.SetBackupJobPausedParams{ID: id, Paused: true}); err != nil {
		return err
	}
	mediaIDs, err := s.q.ListChatMediaIDs(ctx, job.ChatID)
	if err != nil {
		return fmt.Errorf("list media of chat: %w", err)
	}
	ids := make([]int64, 0, len(mediaIDs))
	for _, m := range mediaIDs {
		if m.Valid {
			ids = append(ids, m.Int64)
		}
	}
	// Messages first: a seal that runs now fails its transaction and leaves
	// an orphan object that the sweep removes.
	if err := s.q.DeleteMessagesByChat(ctx, job.ChatID); err != nil {
		return fmt.Errorf("delete messages: %w", err)
	}
	if err := s.archive.DeleteChatSegments(ctx, job.ChatID); err != nil {
		return fmt.Errorf("delete segments: %w", err)
	}
	if err := s.q.DeleteBackupJob(ctx, id); err != nil {
		return err
	}
	// Media rows are deleted in pages, so the statement stays small.
	for start := 0; start < len(ids); start += 5000 {
		end := min(start+5000, len(ids))
		rows, err := s.q.DeleteUnreferencedMedia(ctx, ids[start:end])
		if err != nil {
			return fmt.Errorf("delete media rows: %w", err)
		}
		for _, r := range rows {
			if r.S3Key == "" {
				continue
			}
			if err := s.objects.Delete(ctx, r.S3Key); err != nil {
				s.log.Warn("media object not deleted", "key", r.S3Key, "error", err)
			}
		}
	}
	return nil
}

func isUniqueViolation(err error) bool {
	var pgErr interface{ SQLState() string }
	return errors.As(err, &pgErr) && pgErr.SQLState() == "23505"
}
