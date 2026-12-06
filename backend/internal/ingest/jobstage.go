package ingest

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
)

// StagedHook is called after messages of a chat with a backup job were staged
// by an event (a live message or a history answer). The jobs service uses it
// to queue the media downloads. live is true for one live message (msgs has
// it). For history chunks msgs is empty and the hook checks the whole chat.
// An error makes the event not acknowledged, so WhatsApp sends it again.
type StagedHook func(ctx context.Context, chatID int64, live bool, msgs []NormalizedMessage) error

// SetStagedHook sets the hook. Call it before the clients connect.
func (s *Service) SetStagedHook(h StagedHook) { s.stagedHook = h }

func timeOrZero(v time.Time, valid bool) time.Time {
	if !valid {
		return time.Time{}
	}
	return v
}

// stageLive stages a live message of a chat if the chat has a continuous job
// that is not paused. Snapshot jobs and chats without a job ignore it.
func (s *Service) stageLive(ctx context.Context, chatID int64, nm NormalizedMessage) error {
	job, err := s.q.GetLiveJobByChat(ctx, chatID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return fmt.Errorf("get job of chat: %w", err)
	}
	if job.FromTs.Valid && nm.Timestamp.Before(job.FromTs.Time) {
		return nil
	}
	if job.ToTs.Valid && nm.Timestamp.After(job.ToTs.Time) {
		return nil
	}
	if _, err := s.StageMessages(ctx, chatID, []NormalizedMessage{nm}); err != nil {
		return fmt.Errorf("stage live message: %w", err)
	}
	if s.stagedHook != nil {
		return s.stagedHook(ctx, chatID, true, []NormalizedMessage{nm})
	}
	return nil
}

// stageHistoryForJobs stages the messages of a history chunk for the chats of
// the account that have a backup job (plan 5.2). The chunk is in the inbox
// already. Answers to on-demand requests arrive here too.
func (s *Service) stageHistoryForJobs(ctx context.Context, accountID int64, data *waHistorySync.HistorySync) error {
	jobs, err := s.q.ListJobsForAccount(ctx, accountID)
	if err != nil {
		return fmt.Errorf("list jobs: %w", err)
	}
	if len(jobs) == 0 {
		return nil
	}
	byJID := make(map[string]sqlcgen.ListJobsForAccountRow, 2*len(jobs))
	for _, j := range jobs {
		byJID[j.ChatJid] = j
		if j.ChatAltJid != "" {
			byJID[j.ChatAltJid] = j
		}
	}
	parser, err := s.webParser(ctx, accountID)
	if err != nil {
		return err
	}
	resolver := s.resolver(accountID)
	touched := map[int64]bool{}
	pushNames := make(map[string]string)
	for _, conv := range data.GetConversations() {
		job, ok := byJID[conv.GetID()]
		if !ok {
			// The conversation can use the other form of the JID.
			if jid, err := types.ParseJID(conv.GetID()); err == nil {
				p, a := resolver.Canonical(ctx, jid)
				if job, ok = byJID[p.String()]; !ok && !a.IsEmpty() {
					job, ok = byJID[a.String()]
				}
			}
			if !ok {
				continue
			}
		}
		convJID, err := types.ParseJID(conv.GetID())
		if err != nil {
			continue
		}
		chat, err := s.q.GetChat(ctx, job.ChatID)
		if err != nil {
			return fmt.Errorf("get chat: %w", err)
		}
		var res ImportResult
		sp := stageParams{
			accountID: accountID, chat: chat, parser: parser, resolver: resolver,
			from: timeOrZero(job.FromTs.Time, job.FromTs.Valid),
			to:   timeOrZero(job.ToTs.Time, job.ToTs.Valid),
		}
		if err := s.stageConversation(ctx, sp, convJID, conv.GetMessages(), &res, pushNames); err != nil {
			return err
		}
		touched[chat.ID] = true
	}
	if s.stagedHook != nil {
		for id := range touched {
			if err := s.stagedHook(ctx, id, false, nil); err != nil {
				return err
			}
		}
	}
	return nil
}
