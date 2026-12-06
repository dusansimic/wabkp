package media

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

func (s *Service) runDownload(ctx context.Context, task queue.Task) error {
	var p downloadPayload
	if err := task.Decode(&p); err != nil {
		return err
	}
	return s.Download(ctx, p.MediaID, task.Attempts >= task.MaxAttempts)
}

// downloadable builds the whatsmeow message that describes the file of a media row.
func downloadable(row sqlcgen.AppMedium) whatsmeow.DownloadableMessage {
	path, key := proto.String(row.DirectPath), row.MediaKey
	length, mime := proto.Uint64(uint64(max(row.FileLength, 0))), proto.String(row.Mimetype)
	switch archivev1.Kind(row.Kind) {
	case archivev1.Kind_KIND_VIDEO, archivev1.Kind_KIND_PTV:
		return &waE2E.VideoMessage{DirectPath: path, MediaKey: key, FileSHA256: row.FileSha256, FileEncSHA256: row.EncSha256, FileLength: length, Mimetype: mime}
	case archivev1.Kind_KIND_VOICE, archivev1.Kind_KIND_AUDIO:
		return &waE2E.AudioMessage{DirectPath: path, MediaKey: key, FileSHA256: row.FileSha256, FileEncSHA256: row.EncSha256, FileLength: length, Mimetype: mime}
	case archivev1.Kind_KIND_DOCUMENT:
		return &waE2E.DocumentMessage{DirectPath: path, MediaKey: key, FileSHA256: row.FileSha256, FileEncSHA256: row.EncSha256, FileLength: length, Mimetype: mime}
	case archivev1.Kind_KIND_STICKER:
		return &waE2E.StickerMessage{DirectPath: path, MediaKey: key, FileSHA256: row.FileSha256, FileEncSHA256: row.EncSha256, FileLength: length, Mimetype: mime}
	default:
		return &waE2E.ImageMessage{DirectPath: path, MediaKey: key, FileSHA256: row.FileSha256, FileEncSHA256: row.EncSha256, FileLength: length, Mimetype: mime}
	}
}

func tsz(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// Download runs one download step of a media row. lastAttempt is true if the
// task has no retries left: a failure then ends in the state "failed".
//
// A result of nil means the row is in a state that needs no more work from
// this task: stored, unavailable, failed, or retry_requested (the answer of
// the phone continues the flow). An error makes the queue run the task again
// with backoff. queue.Postpone waits for an account that cannot be used now.
func (s *Service) Download(ctx context.Context, mediaID int64, lastAttempt bool) error {
	row, err := s.q.GetMedia(ctx, mediaID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // deleted with its job
	}
	if err != nil {
		return err
	}
	if row.State != "pending" && row.State != "downloading" {
		return nil // stored, skipped, waiting for the phone or final
	}

	acct, err := s.accounts.Get(ctx, row.AccountID)
	if errors.Is(err, wa.ErrAccountNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if ok, why := acct.Usable(s.now()); !ok {
		return queue.Postpone(waitForAccount, why)
	}
	cli, ok := s.clients.Client(row.AccountID)
	if !ok {
		return queue.Postpone(waitForAccount, "no WhatsApp client for the account")
	}

	// Files that only paused jobs want wait until a job is resumed.
	if act, err := s.q.MediaJobActivity(ctx, pgtype.Int8{Int64: mediaID, Valid: true}); err != nil {
		return err
	} else if act.Wanted && !act.Active {
		return queue.Postpone(waitForAccount, "the jobs of the file are paused")
	}

	row, err = s.q.StartMediaDownload(ctx, mediaID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.DirectPath == "" || len(row.MediaKey) == 0 {
		return s.setFinal(ctx, row.ID, "unavailable", "the message has no download information")
	}

	err = s.fetchAndStore(ctx, cli, row)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case wa.IsMediaExpired(err):
		return s.requestRetry(ctx, cli, row)
	case wa.IsNoURL(err):
		return s.setFinal(ctx, row.ID, "unavailable", "the message has no download path")
	default:
		return s.failOrRetry(ctx, row, lastAttempt, err)
	}
}

// fetchAndStore downloads the file to a temp file and uploads it to S3.
func (s *Service) fetchAndStore(ctx context.Context, cli wa.Client, row sqlcgen.AppMedium) error {
	dir := s.tmpDir
	if dir == "" {
		dir = os.TempDir() + "/wabkp"
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	f, err := os.CreateTemp(dir, "media-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	defer func() {
		_ = f.Close()
		_ = os.Remove(f.Name())
	}()

	if err := cli.DownloadToFile(ctx, downloadable(row), f); err != nil {
		return err
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err != nil {
		return fmt.Errorf("measure download: %w", err)
	}
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return fmt.Errorf("rewind download: %w", err)
	}
	key := s.ObjectKey(row.AccountID, row.FileSha256)
	contentType := row.Mimetype
	if contentType == "" {
		contentType = "application/octet-stream"
	}
	if err := s.objects.Upload(ctx, key, f, contentType); err != nil {
		return err
	}
	if err := s.q.SetMediaStored(ctx, sqlcgen.SetMediaStoredParams{ID: row.ID, S3Key: key, FileLength: size}); err != nil {
		return fmt.Errorf("mark media stored: %w", err)
	}
	return nil
}

func (s *Service) setFinal(ctx context.Context, id int64, state, detail string) error {
	if err := s.q.SetMediaState(ctx, sqlcgen.SetMediaStateParams{ID: id, State: state, LastError: detail}); err != nil {
		return fmt.Errorf("set media state: %w", err)
	}
	return nil
}

// failOrRetry records a download error. The queue retries with backoff until
// the attempts are used up, then the file is "failed".
func (s *Service) failOrRetry(ctx context.Context, row sqlcgen.AppMedium, lastAttempt bool, cause error) error {
	if lastAttempt {
		if err := s.setFinal(ctx, row.ID, "failed", cause.Error()); err != nil {
			return err
		}
		return queue.Permanent(cause)
	}
	next := s.now().Add(queue.DefaultBackoff(int(row.Attempts)))
	if err := s.q.SetMediaState(ctx, sqlcgen.SetMediaStateParams{
		ID: row.ID, State: "pending", LastError: cause.Error(), NextAttemptAt: tsz(next),
	}); err != nil {
		return fmt.Errorf("set media state: %w", err)
	}
	return cause
}

// requestRetry asks the phone to upload an expired file again.
func (s *Service) requestRetry(ctx context.Context, cli wa.Client, row sqlcgen.AppMedium) error {
	if row.RetryCycles >= MaxRetryCycles {
		return s.setFinal(ctx, row.ID, "failed", "the download link expired and the phone gave no new one")
	}
	info, err := s.messageInfo(ctx, row)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return s.setFinal(ctx, row.ID, "unavailable", "the download link expired and the source message is gone")
		}
		return err
	}
	// Old chats can have thousands of expired files: one receipt per interval.
	if err := s.retrySpacer.wait(ctx, row.AccountID, s.retryInterval); err != nil {
		return err
	}
	if err := cli.SendMediaRetryReceipt(ctx, &info, row.MediaKey); err != nil {
		_ = s.q.SetMediaState(context.WithoutCancel(ctx), sqlcgen.SetMediaStateParams{
			ID: row.ID, State: "pending", LastError: "media retry receipt: " + err.Error(),
		})
		return fmt.Errorf("send media retry receipt: %w", err)
	}
	if err := s.q.SetMediaRetryRequested(ctx, row.ID); err != nil {
		return fmt.Errorf("set media retry requested: %w", err)
	}
	return nil
}

// messageInfo builds the message info that a media retry receipt needs from
// the first message that has the file.
func (s *Service) messageInfo(ctx context.Context, row sqlcgen.AppMedium) (types.MessageInfo, error) {
	if !row.SourceChatID.Valid || row.SourceWaID == "" {
		return types.MessageInfo{}, pgx.ErrNoRows
	}
	chat, err := s.q.GetChat(ctx, row.SourceChatID.Int64)
	if err != nil {
		return types.MessageInfo{}, err
	}
	msg, err := s.q.GetMessageSender(ctx, sqlcgen.GetMessageSenderParams{ChatID: chat.ID, WaID: row.SourceWaID})
	if err != nil {
		return types.MessageInfo{}, err
	}
	chatJID, err := types.ParseJID(chat.Jid)
	if err != nil {
		return types.MessageInfo{}, fmt.Errorf("chat JID %q: %w", chat.Jid, err)
	}
	info := types.MessageInfo{ID: row.SourceWaID}
	info.Chat = chatJID
	info.IsFromMe = msg.FromMe
	info.IsGroup = chatJID.Server == types.GroupServer
	if sender, err := types.ParseJID(msg.SenderJid); err == nil {
		info.Sender = sender
	}
	return info, nil
}

// HandleMediaRetry handles the answer of the phone to a media retry request.
// It only writes to Postgres and the queue. A database error is returned, so
// WhatsApp delivers the answer again.
func (s *Service) HandleMediaRetry(ctx context.Context, accountID int64, evt *events.MediaRetry) error {
	row, err := s.q.FindMediaForRetry(ctx, sqlcgen.FindMediaForRetryParams{AccountID: accountID, SourceWaID: string(evt.MessageID)})
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // not ours, or answered before
	}
	if err != nil {
		return err
	}
	out, err := wa.DecryptMediaRetry(evt, row.MediaKey)
	switch {
	case err != nil:
		s.log.Warn("media retry answer cannot be read", "media", row.ID, "error", err)
		return s.setFinal(ctx, row.ID, "failed", "media retry answer: "+err.Error())
	case out.NotFound:
		return s.setFinal(ctx, row.ID, "unavailable", "the phone does not have the file any more")
	case !out.Success:
		return s.setFinal(ctx, row.ID, "failed", out.Detail)
	}
	if err := s.q.SetMediaDirectPath(ctx, sqlcgen.SetMediaDirectPathParams{ID: row.ID, DirectPath: out.DirectPath}); err != nil {
		return fmt.Errorf("save new media path: %w", err)
	}
	return s.EnqueueDownload(ctx, row.ID)
}

// SweepRetries gives open retry requests that the phone did not answer in time
// a new try, or ends them as failed after the last cycle. It returns the
// number of rows that changed.
func (s *Service) SweepRetries(ctx context.Context) (int, error) {
	rows, err := s.q.ExpireMediaRetries(ctx, sqlcgen.ExpireMediaRetriesParams{
		MaxCycles: MaxRetryCycles, OlderThan: tsz(s.now().Add(-s.retryTimeout)),
	})
	if err != nil {
		return 0, fmt.Errorf("expire media retries: %w", err)
	}
	for _, r := range rows {
		if r.State != "pending" {
			continue
		}
		if err := s.EnqueueDownload(ctx, r.ID); err != nil {
			return len(rows), err
		}
	}
	return len(rows), nil
}
