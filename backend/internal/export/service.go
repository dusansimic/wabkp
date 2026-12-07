package export

import (
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage"
)

// Task kinds of the queue.
const (
	// TaskBuild builds one export. Payload: {"export_id": N}.
	TaskBuild = "export.build"
	// TaskCleanup deletes expired exports and orphan ZIP objects.
	TaskCleanup = "export.cleanup"
)

const (
	cleanupInterval = time.Hour
	// orphanMinAge protects the object of an export that is being made.
	orphanMinAge = 24 * time.Hour
)

// ArchiveStreamer streams the messages of a chat. archive.Service does.
type ArchiveStreamer interface {
	StreamChat(ctx context.Context, chatID int64, r archive.StreamRange, fn func(*archivev1.ArchivedMessage) error) error
}

// DBStore is the Store of the application: archive and database.
type DBStore struct {
	Queries *sqlcgen.Queries
	Archive ArchiveStreamer
}

var _ Store = DBStore{}

// ListParticipantNames reads the names of participants.
func (s DBStore) ListParticipantNames(ctx context.Context, arg sqlcgen.ListParticipantNamesParams) ([]sqlcgen.ListParticipantNamesRow, error) {
	return s.Queries.ListParticipantNames(ctx, arg)
}

// StreamChat streams the messages of a chat.
func (s DBStore) StreamChat(ctx context.Context, chatID int64, r archive.StreamRange, fn func(*archivev1.ArchivedMessage) error) error {
	return s.Archive.StreamChat(ctx, chatID, r, fn)
}

// MediaFiles reads media rows by the hex of their hash.
func (s DBStore) MediaFiles(ctx context.Context, accountID int64, shas []string) (map[string]MediaRow, error) {
	hashes := make([][]byte, 0, len(shas))
	for _, h := range shas {
		if b, err := hex.DecodeString(h); err == nil {
			hashes = append(hashes, b)
		}
	}
	rows, err := s.Queries.ListMediaForExport(ctx, sqlcgen.ListMediaForExportParams{AccountID: accountID, Hashes: hashes})
	if err != nil {
		return nil, err
	}
	out := make(map[string]MediaRow, len(rows))
	for _, r := range rows {
		out[hex.EncodeToString(r.FileSha256)] = MediaRow{Mimetype: r.Mimetype, FileLength: r.FileLength, S3Key: r.S3Key, State: r.State}
	}
	return out, nil
}

// ServiceObjects is the object storage of the service. storage.Store does.
type ServiceObjects interface {
	Objects
	UploadStream(ctx context.Context, key string, body io.Reader, contentType string) error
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
	Objects ServiceObjects
	Archive ArchiveStreamer
	Queue   Enqueuer
	Log     *slog.Logger
	// TTL is the lifetime of an export. 0 means exports never expire.
	TTL time.Duration
	// KeyPrefix is put before all S3 keys. Tests use it. Empty in production.
	KeyPrefix string
	// Now gives the current time. Default time.Now.
	Now func() time.Time
	// ProgressInterval is the time between two progress writes. Default 2 seconds.
	ProgressInterval time.Duration
}

// Service creates exports and runs the tasks.
type Service struct {
	pool    *pgxpool.Pool
	q       *sqlcgen.Queries
	objects ServiceObjects
	store   Store
	queue   Enqueuer
	log     *slog.Logger
	ttl     time.Duration
	prefix  string
	now     func() time.Time
	tick    time.Duration
}

// New creates the service.
func New(o Options) *Service {
	if o.Log == nil {
		o.Log = slog.New(slog.DiscardHandler)
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	q := sqlcgen.New(o.Pool)
	return &Service{
		pool: o.Pool, q: q, objects: o.Objects, queue: o.Queue, log: o.Log, ttl: o.TTL, prefix: o.KeyPrefix,
		now: o.Now, tick: o.ProgressInterval,
		store: DBStore{Queries: q, Archive: o.Archive},
	}
}

// CreateParams describe a new export.
type CreateParams struct {
	ChatIDs      []int64
	Formats      []Format
	ContentKinds int
	From, To     time.Time
	// TimeZone is an IANA zone name. Empty means UTC. The caller checks it
	// with LoadZone.
	TimeZone string
}

// LoadZone returns the location for an IANA zone name. An empty name means
// UTC. "Local" is not accepted, because it depends on the server.
func LoadZone(name string) (*time.Location, error) {
	if name == "" || name == "UTC" {
		return time.UTC, nil
	}
	if name == "Local" || len(name) > 64 {
		return nil, fmt.Errorf("unknown time zone %q", name)
	}
	loc, err := time.LoadLocation(name)
	if err != nil {
		return nil, fmt.Errorf("unknown time zone %q", name)
	}
	return loc, nil
}

func tsz(t time.Time) pgtype.Timestamptz {
	if t.IsZero() {
		return pgtype.Timestamptz{}
	}
	return pgtype.Timestamptz{Time: t, Valid: true}
}

func (s *Service) expiry() pgtype.Timestamptz {
	if s.ttl <= 0 {
		return pgtype.Timestamptz{}
	}
	return tsz(s.now().Add(s.ttl))
}

// Create stores a new export and queues its task.
func (s *Service) Create(ctx context.Context, p CreateParams) (sqlcgen.AppExport, error) {
	formats := make([]string, len(p.Formats))
	for i, f := range p.Formats {
		formats[i] = string(f)
	}
	row, err := s.q.InsertExport(ctx, sqlcgen.InsertExportParams{
		ChatIds: p.ChatIDs, Formats: formats, ContentKinds: int16(p.ContentKinds),
		FromTs: tsz(p.From), ToTs: tsz(p.To), TimeZone: cmp.Or(p.TimeZone, "UTC"), ExpiresAt: s.expiry(),
	})
	if err != nil {
		return sqlcgen.AppExport{}, fmt.Errorf("insert export: %w", err)
	}
	// One attempt: a failure is shown to the user in the export row.
	if _, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
		Kind: TaskBuild, Payload: buildPayload{ExportID: row.ID}, DedupKey: fmt.Sprintf("%s:%d", TaskBuild, row.ID), MaxAttempts: 3,
	}); err != nil {
		_, _ = s.q.DeleteExport(ctx, row.ID)
		return sqlcgen.AppExport{}, err
	}
	return row, nil
}

// Delete removes an export and its ZIP. A running export stops at its next
// progress update.
func (s *Service) Delete(ctx context.Context, id int64) error {
	row, err := s.q.DeleteExport(ctx, id)
	if err != nil {
		return err // pgx.ErrNoRows if it does not exist
	}
	if row.S3Key != "" {
		if err := s.objects.Delete(ctx, row.S3Key); err != nil {
			s.log.Warn("delete export object", "export", id, "error", err)
		}
	}
	return nil
}

func (s *Service) key(id int64) string { return fmt.Sprintf("%sexports/%d.zip", s.prefix, id) }

type buildPayload struct {
	ExportID int64 `json:"export_id"`
}

// RegisterTasks adds the task handlers to the queue. One export runs at a
// time, because each one reads a lot of data.
func (s *Service) RegisterTasks(q *queue.Queue) {
	q.Handle(TaskBuild, 1, s.runBuild)
	q.Handle(TaskCleanup, 1, func(ctx context.Context, _ queue.Task) error { return s.Cleanup(ctx) })
}

// RunSchedule queues the cleanup task every hour until ctx ends.
func (s *Service) RunSchedule(ctx context.Context) {
	enqueue := func(delay time.Duration) {
		_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
			Kind: TaskCleanup, DedupKey: TaskCleanup, RunAt: s.now().Add(delay), MaxAttempts: 3,
		})
		if err != nil && ctx.Err() == nil {
			s.log.Error("schedule export cleanup", "error", err)
		}
	}
	enqueue(time.Minute)
	t := time.NewTicker(cleanupInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			enqueue(0)
		}
	}
}

// errDeleted means the export row is gone: the user deleted the export.
var errDeleted = errors.New("export was deleted")

// Formats converts the stored names to Format values.
func Formats(names []string) []Format {
	out := make([]Format, len(names))
	for i, n := range names {
		out[i] = Format(n)
	}
	return out
}

func (s *Service) runBuild(ctx context.Context, t queue.Task) error {
	var pl buildPayload
	if err := t.Decode(&pl); err != nil {
		return err
	}
	key := s.key(pl.ExportID)
	row, err := s.q.StartExport(ctx, sqlcgen.StartExportParams{ID: pl.ExportID, S3Key: key})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // deleted, or finished already
	}
	if err != nil {
		return err
	}

	err = s.build(ctx, row, key)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, errDeleted):
		// Nobody wants the file. The upload may have finished, so delete it.
		_ = s.objects.Delete(context.WithoutCancel(ctx), key)
		return nil
	case ctx.Err() != nil:
		return ctx.Err() // shutdown: the queue runs the task again
	}
	s.log.Error("export failed", "export", row.ID, "error", err)
	msg := err.Error()
	if len(msg) > 2000 {
		msg = msg[:2000]
	}
	if _, ferr := s.q.FailExport(context.WithoutCancel(ctx), sqlcgen.FailExportParams{ID: row.ID, Error: msg}); ferr != nil {
		return ferr
	}
	_ = s.objects.Delete(context.WithoutCancel(ctx), key)
	return nil
}

func (s *Service) build(ctx context.Context, row sqlcgen.AppExport, key string) error {
	chats, err := s.chatsOf(ctx, row.ChatIds)
	if err != nil {
		return err
	}
	if len(chats) == 0 {
		return errors.New("the chats of the export do not exist any more")
	}
	params := Params{
		Chats: chats, Formats: Formats(row.Formats), ContentKinds: int(row.ContentKinds),
		From: row.FromTs.Time, To: row.ToTs.Time,
	}
	if params.Location, err = LoadZone(row.TimeZone); err != nil {
		// The zone was valid when the export was created. Fall back to UTC.
		s.log.Warn("export time zone is not available, using UTC", "export", row.ID, "zone", row.TimeZone)
		params.Location = time.UTC
	}
	builder := &Builder{
		Store: s.store, Objects: s.objects, Log: s.log, Now: s.now, ProgressInterval: s.tick,
		OnProgress: func(p Progress) error {
			n, err := s.q.UpdateExportProgress(ctx, sqlcgen.UpdateExportProgressParams{
				ID: row.ID, ChatsDone: int32(p.ChatsDone), MessagesWritten: p.Messages, MediaWritten: p.Media, Bytes: p.Bytes,
			})
			if err != nil {
				return err
			}
			if n == 0 {
				return errDeleted
			}
			return nil
		},
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	pr, pw := io.Pipe()
	type result struct {
		prog Progress
		err  error
	}
	built := make(chan result, 1)
	go func() {
		prog, err := builder.Build(ctx, params, pw)
		// The reader sees the error, and the upload fails and is aborted.
		_ = pw.CloseWithError(err)
		built <- result{prog, err}
	}()
	uerr := s.objects.UploadStream(ctx, key, pr, "application/zip")
	if uerr != nil {
		cancel()
		_ = pr.CloseWithError(uerr) // unblocks the builder
	}
	res := <-built
	if res.err != nil {
		return res.err
	}
	if uerr != nil {
		return uerr
	}
	n, err := s.q.FinishExport(ctx, sqlcgen.FinishExportParams{
		ID: row.ID, Size: res.prog.Bytes, ChatsDone: int32(res.prog.ChatsDone),
		MessagesWritten: res.prog.Messages, MediaWritten: res.prog.Media, Bytes: res.prog.Bytes, ExpiresAt: s.expiry(),
	})
	if err != nil {
		return err
	}
	if n == 0 {
		return errDeleted
	}
	return nil
}

// chatsOf reads the chats in the order of the export. A deleted chat is skipped.
func (s *Service) chatsOf(ctx context.Context, ids []int64) ([]Chat, error) {
	rows, err := s.q.ListChatsByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[int64]sqlcgen.AppChat, len(rows))
	for _, r := range rows {
		byID[r.ID] = r
	}
	var out []Chat
	for _, id := range ids {
		if r, ok := byID[id]; ok {
			out = append(out, Chat{ID: r.ID, AccountID: r.AccountID, JID: r.Jid, Name: r.Name, Kind: r.Kind})
		}
	}
	return out, nil
}

// Cleanup deletes expired exports (rows and ZIP objects) and ZIP objects
// that no row knows. A failed upload and a delete race can leave such objects.
func (s *Service) Cleanup(ctx context.Context) error {
	for {
		rows, err := s.q.ListExpiredExports(ctx, sqlcgen.ListExpiredExportsParams{Now: tsz(s.now()), RowLimit: 100})
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			break
		}
		for _, r := range rows {
			if r.S3Key != "" {
				if err := s.objects.Delete(ctx, r.S3Key); err != nil {
					return err
				}
			}
			if _, err := s.q.DeleteExport(ctx, r.ID); err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			s.log.Info("expired export deleted", "export", r.ID)
		}
	}
	return s.sweepOrphans(ctx)
}

func (s *Service) sweepOrphans(ctx context.Context) error {
	keys, err := s.q.ListExportKeys(ctx)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(keys))
	for _, k := range keys {
		known[k] = true
	}
	cutoff := s.now().Add(-orphanMinAge)
	var orphans []string
	err = s.objects.List(ctx, s.prefix+"exports/", func(page []storage.Object) error {
		for _, o := range page {
			if !known[o.Key] && o.LastModified.Before(cutoff) {
				orphans = append(orphans, o.Key)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	// Rows are listed before objects. A new export has its row before its object.
	slices.Sort(orphans)
	for _, k := range orphans {
		s.log.Info("orphan export object deleted", "key", k)
		if err := s.objects.Delete(ctx, k); err != nil {
			return err
		}
	}
	return nil
}
