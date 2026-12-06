// Package ingest takes data from WhatsApp into Postgres and S3: the history
// inbox, the chat catalog, names, normalized messages and the staging table.
package ingest

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/klauspost/compress/zstd"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

const (
	defaultUploadTimeout  = 2 * time.Minute
	defaultGroupInfoDelay = time.Second
	// stageBatchSize is the number of messages for one StageMessages call
	// when a chat is imported from the inbox.
	stageBatchSize = 5000
)

// Objects is the object storage (S3) that the ingest uses.
type Objects interface {
	Put(ctx context.Context, key string, body []byte, contentType string) error
	Get(ctx context.Context, key string) ([]byte, error)
	Delete(ctx context.Context, key string) error
}

// Clients gives the WhatsApp client of an account. wa.Manager does.
type Clients interface {
	Client(accountID int64) (wa.Client, bool)
}

// Enqueuer adds tasks. queue.Queue does.
type Enqueuer interface {
	Enqueue(ctx context.Context, o queue.EnqueueOptions) (queue.Enqueued, error)
}

// Options configure the Service.
type Options struct {
	Pool    *pgxpool.Pool
	Objects Objects
	Clients Clients
	Queue   Enqueuer
	Log     *slog.Logger
	// KeyPrefix is put before all S3 keys. Tests use it. Empty in production.
	KeyPrefix string
	// UploadTimeout bounds the S3 upload of one history chunk. Default 2 minutes.
	UploadTimeout time.Duration
	// GroupInfoDelay is the pause between two group info calls of a names
	// refresh. Default 1 second.
	GroupInfoDelay time.Duration
}

// Service is the ingest. Create it with New, then call Subscribe and RegisterTasks.
type Service struct {
	pool    *pgxpool.Pool
	q       *sqlcgen.Queries
	objects Objects
	clients Clients
	queue   Enqueuer
	log     *slog.Logger

	prefix         string
	uploadTimeout  time.Duration
	groupInfoDelay time.Duration

	enc *zstd.Encoder
	dec *zstd.Decoder

	// stagedHook is set by the jobs service.
	stagedHook StagedHook

	// namesRequested has the accounts for which the first names refresh
	// was queued in this process.
	namesRequested sync.Map
}

// New creates the service.
func New(o Options) (*Service, error) {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.UploadTimeout <= 0 {
		o.UploadTimeout = defaultUploadTimeout
	}
	if o.GroupInfoDelay < 0 {
		o.GroupInfoDelay = 0
	} else if o.GroupInfoDelay == 0 {
		o.GroupInfoDelay = defaultGroupInfoDelay
	}
	enc, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBetterCompression))
	if err != nil {
		return nil, fmt.Errorf("zstd encoder: %w", err)
	}
	dec, err := zstd.NewReader(nil)
	if err != nil {
		return nil, fmt.Errorf("zstd decoder: %w", err)
	}
	return &Service{
		pool:           o.Pool,
		q:              sqlcgen.New(o.Pool),
		objects:        o.Objects,
		clients:        o.Clients,
		queue:          o.Queue,
		log:            o.Log,
		prefix:         o.KeyPrefix,
		uploadTimeout:  o.UploadTimeout,
		groupInfoDelay: o.GroupInfoDelay,
		enc:            enc,
		dec:            dec,
	}, nil
}

// Close frees the compression state.
func (s *Service) Close() {
	_ = s.enc.Close()
	s.dec.Close()
}

// Subscribe connects the service to the event router. Call it before the
// manager connects the clients.
func (s *Service) Subscribe(r *wa.Router) {
	wa.Subscribe(r, s.HandleHistorySync)
	wa.Subscribe(r, s.HandleMessage)
	wa.Subscribe(r, s.HandleConnected)
	wa.Subscribe(r, s.HandleArchive)
	wa.Subscribe(r, s.HandlePin)
	wa.Subscribe(r, s.HandleMute)
	wa.Subscribe(r, s.HandleContact)
	wa.Subscribe(r, s.HandlePushName)
}

// RegisterTasks adds the handlers of the ingest tasks to the queue.
func (s *Service) RegisterTasks(q *queue.Queue) {
	q.Handle(TaskRefreshChatNames, 1, s.runRefreshChatNames)
}

// client returns the WhatsApp client of an account, if there is one.
func (s *Service) client(accountID int64) wa.Client {
	if s.clients == nil {
		return nil
	}
	c, ok := s.clients.Client(accountID)
	if !ok {
		return nil
	}
	return c
}

// resolver returns a resolver for the LID store of the account.
func (s *Service) resolver(accountID int64) *Resolver {
	if c := s.client(accountID); c != nil {
		if dev := c.Store(); dev != nil && dev.LIDs != nil {
			return NewResolver(dev.LIDs)
		}
	}
	return NewResolver(nil)
}

// OnAccountDelete is the delete hook of the account manager. It removes the
// ingested data of the account (chats, messages, participants, media rows,
// inbox objects) if deleteData is true.
func (s *Service) OnAccountDelete(ctx context.Context, accountID int64, deleteData bool) error {
	if !deleteData {
		return nil
	}
	keys, err := s.q.ListHistoryBlobKeysByAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("list inbox objects: %w", err)
	}
	// Media files and profile pictures of the account.
	mediaKeys, err := s.q.ListMediaKeysByAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("list media objects: %w", err)
	}
	avatarKeys, err := s.q.ListAvatarKeysByAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("list avatar objects: %w", err)
	}
	keys = append(append(keys, mediaKeys...), avatarKeys...)
	for _, key := range keys {
		if err := s.objects.Delete(ctx, key); err != nil {
			return fmt.Errorf("delete object: %w", err)
		}
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	q := s.q.WithTx(tx)
	// Messages go with the chats (cascade). Media rows are referenced by messages.
	for _, step := range []func(context.Context, int64) error{
		q.DeleteChatsByAccount, q.DeleteMediaByAccount, q.DeleteAvatarsByAccount, q.DeleteParticipantsByAccount, q.DeleteHistoryBlobsByAccount,
	} {
		if err := step(ctx, accountID); err != nil {
			return fmt.Errorf("delete account data: %w", err)
		}
	}
	return tx.Commit(ctx)
}
