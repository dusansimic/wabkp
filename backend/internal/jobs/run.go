package jobs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mau.fi/whatsmeow/types"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

// runTask wraps a step function as a queue handler. If the step fails for good
// (permanent error or last attempt), the job is marked failed with the error.
func (s *Service) runTask(step func(ctx context.Context, jobID int64) error) queue.Handler {
	return func(ctx context.Context, task queue.Task) error {
		var p taskPayload
		if err := task.Decode(&p); err != nil {
			return err
		}
		err := step(ctx, p.JobID)
		if err == nil || ctx.Err() != nil {
			return err
		}
		if queue.IsPostpone(err) {
			return err
		}
		if task.Attempts >= task.MaxAttempts || errors.Is(err, errFatal) {
			s.fail(ctx, p.JobID, err)
			return queue.Permanent(err)
		}
		return err
	}
}

// errFatal marks an error that ends the job at once.
var errFatal = errors.New("fatal job error")

func (s *Service) fail(ctx context.Context, jobID int64, cause error) {
	s.log.Error("backup job failed", "job", jobID, "error", cause)
	err := s.q.SetBackupJobState(context.WithoutCancel(ctx), sqlcgen.SetBackupJobStateParams{
		ID: jobID, State: StateFailed, StateDetail: cause.Error(),
	})
	if err != nil {
		s.log.Error("save failed job", "job", jobID, "error", err)
	}
}

func (s *Service) setState(ctx context.Context, jobID int64, state, detail string) error {
	if err := s.q.SetBackupJobState(ctx, sqlcgen.SetBackupJobStateParams{ID: jobID, State: state, StateDetail: detail}); err != nil {
		return fmt.Errorf("set job state: %w", err)
	}
	return nil
}

func (s *Service) setDetail(ctx context.Context, jobID int64, detail string) {
	if err := s.q.SetBackupJobDetail(ctx, sqlcgen.SetBackupJobDetailParams{ID: jobID, StateDetail: detail}); err != nil && ctx.Err() == nil {
		s.log.Warn("save job detail", "job", jobID, "error", err)
	}
}

// moreOnPhone tells if the phone may have older messages of the chat. An
// unknown end type counts as "maybe": the request stops by itself if empty.
func moreOnPhone(chat sqlcgen.AppChat) bool {
	if !chat.HistoryEndType.Valid {
		return true
	}
	switch chat.HistoryEndType.Int16 {
	case 0, 2: // more messages remain on the phone
		return true
	}
	return false
}

// Run moves a job through the states that need no phone round trips:
// created, importing and media. The deep history step has its own task.
func (s *Service) Run(ctx context.Context, jobID int64) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		job, err := s.q.GetBackupJob(ctx, jobID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // deleted
		}
		if err != nil {
			return err
		}
		if job.Paused {
			return nil // Resume queues the task again
		}
		switch job.State {
		case StateCreated:
			if err := s.setState(ctx, jobID, StateImporting, ""); err != nil {
				return err
			}
		case StateImporting:
			next, err := s.stepImport(ctx, job)
			if err != nil {
				return err
			}
			if err := s.setState(ctx, jobID, next, ""); err != nil {
				return err
			}
			if next == StateMedia {
				if err := s.enterMedia(ctx, job); err != nil {
					return err
				}
			}
		case StateDeepHistory:
			return s.enqueue(ctx, TaskDeep, jobID)
		case StateMedia:
			done, err := s.stepMedia(ctx, job)
			if err != nil || !done {
				return err
			}
		default: // live, done, failed
			return nil
		}
	}
}

// stepImport reads the chat from the inbox and stages it. It returns the next state.
func (s *Service) stepImport(ctx context.Context, job sqlcgen.AppBackupJob) (string, error) {
	chat, err := s.q.GetChat(ctx, job.ChatID)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", fmt.Errorf("%w: chat is gone", errFatal)
	}
	if err != nil {
		return "", err
	}
	s.setDetail(ctx, job.ID, "importing messages from the history inbox")
	var from, to time.Time
	if job.FromTs.Valid {
		from = job.FromTs.Time
	}
	if job.ToTs.Valid {
		to = job.ToTs.Time
	}
	res, err := s.importer.ImportChatFromInbox(ctx, chat.AccountID, chat.Jid, from, to)
	if err != nil {
		return "", fmt.Errorf("import from inbox: %w", err)
	}
	s.log.Info("job imported from inbox", "job", job.ID, "chat", chat.ID, "blobs", res.Blobs,
		"messages", res.Messages, "inserted", res.Inserted)
	if _, err := s.q.SkipUnwantedMedia(ctx, sqlcgen.SkipUnwantedMediaParams{ChatID: chat.ID}); err != nil {
		return "", fmt.Errorf("skip unwanted media: %w", err)
	}
	if job.FetchOlder && moreOnPhone(chat) {
		return StateDeepHistory, nil
	}
	return StateMedia, nil
}

// reconcileMedia skips media that no job wants and queues the wanted pending
// media of the chat. ids limits the work to some media rows (nil: all). With
// enqueue false only the skipping is done.
func (s *Service) reconcileMedia(ctx context.Context, job sqlcgen.AppBackupJob, ids []int64, enqueue bool) error {
	if _, err := s.q.SkipUnwantedMedia(ctx, sqlcgen.SkipUnwantedMediaParams{ChatID: job.ChatID, Ids: ids}); err != nil {
		return fmt.Errorf("skip unwanted media: %w", err)
	}
	if !enqueue {
		return nil
	}
	var after int64
	for {
		page, err := s.q.ListWantedPendingMedia(ctx, sqlcgen.ListWantedPendingMediaParams{
			ChatID: job.ChatID, AfterID: after, Ids: ids, RowLimit: mediaPageSize,
		})
		if err != nil {
			return fmt.Errorf("list pending media: %w", err)
		}
		for _, id := range page {
			if err := s.media.EnqueueDownload(ctx, id); err != nil {
				return fmt.Errorf("queue media download: %w", err)
			}
			after = id
		}
		if len(page) < mediaPageSize {
			return nil
		}
	}
}

// enterMedia queues the downloads of the wanted media and the profile pictures.
func (s *Service) enterMedia(ctx context.Context, job sqlcgen.AppBackupJob) error {
	// The job row may have changed (kinds), so read it again.
	fresh, err := s.q.GetBackupJob(ctx, job.ID)
	if err != nil {
		return err
	}
	if err := s.reconcileMedia(ctx, fresh, nil, true); err != nil {
		return err
	}
	if fresh.IncludeAvatars {
		return s.media.EnqueueAvatars(ctx, fresh.ID)
	}
	return nil
}

// stepMedia ends the media state. A continuous job goes live at once (media
// downloads go on in the background). A snapshot job waits until its media is
// final, seals the messages and is done. The result false (without error)
// means the task was postponed.
func (s *Service) stepMedia(ctx context.Context, job sqlcgen.AppBackupJob) (bool, error) {
	if job.Mode == ModeContinuous {
		return true, s.setState(ctx, job.ID, StateLive, "")
	}
	open, err := s.q.CountOpenWantedMedia(ctx, job.ChatID)
	if err != nil {
		return false, err
	}
	if open > 0 {
		detail := fmt.Sprintf("downloading media: %d files left", open)
		if chat, err := s.q.GetChat(ctx, job.ChatID); err == nil && s.accounts != nil {
			if acct, err := s.accounts.Get(ctx, chat.AccountID); err == nil {
				if ok, why := acct.Usable(s.now()); !ok {
					detail = fmt.Sprintf("media downloads wait: %s (%d files left)", why, open)
				}
			}
		}
		s.setDetail(ctx, job.ID, detail)
		return false, queue.Postpone(s.mediaCheck, "waiting for media")
	}
	s.setDetail(ctx, job.ID, "sealing messages")
	if _, err := s.archive.SealChatNow(ctx, job.ChatID); err != nil {
		return false, fmt.Errorf("seal chat: %w", err)
	}
	return true, s.setState(ctx, job.ID, StateDone, "")
}

// Deep asks the phone for older messages of the chat of a job, one request at
// a time through the global fetcher. It stops when the phone answers with no
// messages, after three requests without an answer or without progress, when
// the date range start is reached, or when the phone has no more messages.
func (s *Service) Deep(ctx context.Context, jobID int64) error {
	timeouts, stuck := 0, 0
	var lastAnchor string
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		job, err := s.q.GetBackupJob(ctx, jobID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if job.Paused || job.State != StateDeepHistory {
			return nil
		}
		chat, err := s.q.GetChat(ctx, job.ChatID)
		if err != nil {
			return err
		}
		if !moreOnPhone(chat) {
			return s.finishDeep(ctx, job, "")
		}

		acct, err := s.accounts.Get(ctx, chat.AccountID)
		if errors.Is(err, wa.ErrAccountNotFound) {
			return fmt.Errorf("%w: account is gone", errFatal)
		}
		if err != nil {
			return err
		}
		if ok, why := acct.Usable(s.now()); !ok {
			s.setDetail(ctx, jobID, "older history waits: "+why)
			return queue.Postpone(waitForAccount, why)
		}
		cli, ok := s.clients.Client(chat.AccountID)
		if !ok {
			s.setDetail(ctx, jobID, "older history waits: no connection")
			return queue.Postpone(waitForAccount, "no client")
		}

		anchor, err := s.q.GetOldestAnchorMessage(ctx, chat.ID)
		if errors.Is(err, pgx.ErrNoRows) {
			return s.finishDeep(ctx, job, "no message to start asking from")
		}
		if err != nil {
			return err
		}
		if job.FromTs.Valid && !anchor.Ts.Time.After(job.FromTs.Time) {
			return s.finishDeep(ctx, job, "")
		}
		if anchor.WaID == lastAnchor {
			stuck++
			if stuck >= maxEmptyTries {
				return s.finishDeep(ctx, job, "the phone sent nothing new")
			}
		} else {
			stuck, lastAnchor = 0, anchor.WaID
		}

		s.setDetail(ctx, jobID, fmt.Sprintf("asking the phone for messages before %s", anchor.Ts.Time.Format("2006-01-02")))
		info := types.MessageInfo{ID: anchor.WaID}
		if jid, err := types.ParseJID(chat.Jid); err == nil {
			info.Chat = jid
		}
		info.IsFromMe = anchor.FromMe
		info.Timestamp = anchor.Ts.Time
		jids := []string{chat.Jid}
		if chat.AltJid != "" {
			jids = append(jids, chat.AltJid)
		}
		res, err := s.fetcher.Request(ctx, chat.AccountID, cli, jids, info)
		if err != nil {
			return err
		}
		switch {
		case res.TimedOut:
			timeouts++
			if timeouts >= maxEmptyTries {
				return s.finishDeep(ctx, job, "the phone did not answer")
			}
		case res.Messages == 0:
			// The phone has nothing older.
			return s.finishDeep(ctx, job, "")
		default:
			timeouts = 0
		}
	}
}

// finishDeep ends the deep history step. It imports the inbox once more (the
// answers are there, in case staging an answer failed), skips unwanted media
// and moves on to the media state.
func (s *Service) finishDeep(ctx context.Context, job sqlcgen.AppBackupJob, detail string) error {
	chat, err := s.q.GetChat(ctx, job.ChatID)
	if err != nil {
		return err
	}
	var from, to time.Time
	if job.FromTs.Valid {
		from = job.FromTs.Time
	}
	if job.ToTs.Valid {
		to = job.ToTs.Time
	}
	if _, err := s.importer.ImportChatFromInbox(ctx, chat.AccountID, chat.Jid, from, to); err != nil {
		return fmt.Errorf("import after history requests: %w", err)
	}
	if err := s.setState(ctx, job.ID, StateMedia, detail); err != nil {
		return err
	}
	if err := s.enterMedia(ctx, job); err != nil {
		return err
	}
	return s.enqueue(ctx, TaskRun, job.ID)
}
