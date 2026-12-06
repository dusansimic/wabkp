package media

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/jackc/pgx/v5"
	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

const maxAvatarBytes = 10 << 20

type avatarPayload struct {
	JobID int64 `json:"job_id"`
}

// EnqueueAvatars queues the download of the profile pictures of a job: the
// picture of the chat and, for a group, of its members.
func (s *Service) EnqueueAvatars(ctx context.Context, jobID int64) error {
	_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
		Kind: TaskAvatars, Payload: avatarPayload{JobID: jobID},
		DedupKey: fmt.Sprintf("%s:%d", TaskAvatars, jobID), MaxAttempts: 3,
	})
	return err
}

// AvatarKey is the S3 key of a profile picture.
func (s *Service) AvatarKey(accountID int64, jid, pictureID string) string {
	return fmt.Sprintf("%savatars/%d/%s/%s.jpg", s.prefix, accountID, jid, pictureID)
}

func (s *Service) runAvatars(ctx context.Context, task queue.Task) error {
	var p avatarPayload
	if err := task.Decode(&p); err != nil {
		return err
	}
	return s.StoreAvatars(ctx, p.JobID)
}

// StoreAvatars stores the profile pictures of the chat of a job. A picture
// that is hidden or not set is skipped. Requests are spaced by the avatar
// interval, per account. A request that fails is logged and skipped.
func (s *Service) StoreAvatars(ctx context.Context, jobID int64) error {
	job, err := s.q.GetBackupJob(ctx, jobID)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	chat, err := s.q.GetChat(ctx, job.ChatID)
	if err != nil {
		return err
	}
	acct, err := s.accounts.Get(ctx, chat.AccountID)
	if errors.Is(err, wa.ErrAccountNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if ok, why := acct.Usable(s.now()); !ok {
		return queue.Postpone(waitForAccount, why)
	}
	cli, ok := s.clients.Client(chat.AccountID)
	if !ok {
		return queue.Postpone(waitForAccount, "no WhatsApp client for the account")
	}

	jids := []string{chat.Jid}
	if chatJID, err := types.ParseJID(chat.Jid); err == nil && chatJID.Server == types.GroupServer {
		if info, err := cli.GetGroupInfo(ctx, chatJID); err != nil {
			s.log.Warn("group info for profile pictures", "chat", chat.ID, "error", err)
		} else {
			for _, m := range info.Participants {
				jid := m.JID
				if jid.IsEmpty() {
					jid = m.PhoneNumber
				}
				if !jid.IsEmpty() {
					jids = append(jids, jid.ToNonAD().String())
				}
			}
		}
	}
	for _, jid := range jids {
		if err := s.storeAvatar(ctx, cli, chat.AccountID, jid); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			s.log.Warn("profile picture skipped", "chat", chat.ID, "jid", jid, "error", err)
		}
	}
	return nil
}

func (s *Service) storeAvatar(ctx context.Context, cli wa.Client, accountID int64, jidStr string) error {
	jid, err := types.ParseJID(jidStr)
	if err != nil {
		return err
	}
	if err := s.avatarSpacer.wait(ctx, accountID, s.avatarInterval); err != nil {
		return err
	}
	info, err := cli.GetProfilePictureInfo(ctx, jid, &whatsmeow.GetProfilePictureParams{})
	if wa.IsPictureHidden(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if info == nil || info.URL == "" || info.ID == "" {
		return nil
	}
	if _, err := s.q.GetAvatar(ctx, sqlcgen.GetAvatarParams{AccountID: accountID, Jid: jidStr, PictureID: info.ID}); err == nil {
		return nil // stored before
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, info.URL, nil)
	if err != nil {
		return err
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("download picture: HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAvatarBytes))
	if err != nil {
		return err
	}
	key := s.AvatarKey(accountID, jidStr, info.ID)
	if err := s.objects.Upload(ctx, key, bytes.NewReader(data), "image/jpeg"); err != nil {
		return err
	}
	return s.q.InsertAvatar(ctx, sqlcgen.InsertAvatarParams{AccountID: accountID, Jid: jidStr, PictureID: info.ID, S3Key: key})
}
