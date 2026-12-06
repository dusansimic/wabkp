package ingest

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

const (
	// TaskRefreshChatNames is the queue task that reloads the names of the chats
	// of one account (groups, address book).
	TaskRefreshChatNames = "chat_names.refresh"

	// firstRefreshDelay is the wait between the first connection and the first
	// names refresh. It gives the app state sync time to bring the contacts.
	firstRefreshDelay = 30 * time.Second
	// maxGroupInfoCalls limits the group info calls of one refresh. They are for
	// groups that the joined groups list does not have.
	maxGroupInfoCalls = 25
)

type refreshPayload struct {
	AccountID int64 `json:"account_id"`
}

// requestNames queues a names refresh and logs a failure. Event handlers use it.
func (s *Service) requestNames(ctx context.Context, accountID int64, delay time.Duration) {
	if err := s.EnqueueRefreshNames(ctx, accountID, delay); err != nil {
		s.log.Error("queue chat names refresh", "account", accountID, "error", err)
	}
}

// EnqueueRefreshNames queues a names refresh for the account. If one is
// queued or running, nothing happens.
func (s *Service) EnqueueRefreshNames(ctx context.Context, accountID int64, delay time.Duration) error {
	if s.queue == nil {
		return nil
	}
	_, err := s.queue.Enqueue(ctx, queue.EnqueueOptions{
		Kind:        TaskRefreshChatNames,
		Payload:     refreshPayload{AccountID: accountID},
		RunAt:       time.Now().Add(delay),
		MaxAttempts: 5,
		DedupKey:    "chat_names:" + strconv.FormatInt(accountID, 10),
	})
	return err
}

// contactName picks the best name from a contact entry of the device store.
func contactName(c types.ContactInfo) (string, int16) {
	switch {
	case c.FullName != "":
		return c.FullName, rankContact
	case c.FirstName != "":
		return c.FirstName, rankContact
	case c.BusinessName != "":
		return c.BusinessName, rankHistory
	case c.PushName != "":
		return c.PushName, rankPush
	}
	return "", rankNone
}

// dmName gives the best known name of a direct chat: the address book of the
// device store, the push names of the same history chunk, then the name in
// the conversation.
func (s *Service) dmName(ctx context.Context, cli wa.Client, primary, alt types.JID, conv *waHistorySync.Conversation, pushNames map[string]string) (string, int16) {
	if cli != nil && cli.Store() != nil && cli.Store().Contacts != nil {
		for _, jid := range []types.JID{primary, alt} {
			if jid.IsEmpty() {
				continue
			}
			if info, err := cli.Store().Contacts.GetContact(ctx, jid); err == nil {
				if name, rank := contactName(info); rank >= rankContact {
					return name, rank
				}
			}
		}
	}
	if name := firstNonEmpty(conv.GetName(), conv.GetDisplayName(), conv.GetUsername()); name != "" {
		return name, rankHistory
	}
	if name := pushNames[primary.String()]; name != "" {
		return name, rankPush
	}
	return "", rankNone
}

// runRefreshChatNames is the handler of the names refresh task.
func (s *Service) runRefreshChatNames(ctx context.Context, task queue.Task) error {
	var p refreshPayload
	if err := task.Decode(&p); err != nil {
		return err
	}
	return s.RefreshChatNames(ctx, p.AccountID)
}

// RefreshChatNames reloads names from the device store and from WhatsApp:
// the address book gives names to direct chats, the joined groups give the
// subjects of groups. The calls to WhatsApp are few and throttled.
func (s *Service) RefreshChatNames(ctx context.Context, accountID int64) error {
	cli := s.client(accountID)
	if cli == nil {
		return queue.Permanent(errors.New("account has no client (unlinked)"))
	}
	res := s.resolver(accountID)

	if dev := cli.Store(); dev != nil && dev.Contacts != nil {
		contacts, err := dev.Contacts.GetAllContacts(ctx)
		if err != nil {
			return fmt.Errorf("load contacts: %w", err)
		}
		p := sqlcgen.UpsertParticipantsParams{AccountID: accountID}
		for jid, info := range contacts {
			display := firstNonEmpty(info.FullName, info.FirstName)
			if display == "" && info.PushName == "" {
				continue
			}
			primary, alt := res.CanonicalString(ctx, jid.String())
			p.Jids, p.AltJids = append(p.Jids, primary), append(p.AltJids, alt)
			p.DisplayNames, p.PushNames = append(p.DisplayNames, display), append(p.PushNames, info.PushName)
		}
		if len(p.Jids) > 0 {
			if err := s.q.UpsertParticipants(ctx, p); err != nil {
				return fmt.Errorf("save contacts: %w", err)
			}
		}
		if _, err := s.q.ApplyParticipantPushNames(ctx, accountID); err != nil {
			return fmt.Errorf("apply push names: %w", err)
		}
		if _, err := s.q.ApplyParticipantDisplayNames(ctx, accountID); err != nil {
			return fmt.Errorf("apply contact names: %w", err)
		}
	}

	groups, err := cli.GetJoinedGroups(ctx)
	if err != nil {
		return fmt.Errorf("get joined groups: %w", err)
	}
	known := make(map[string]bool, len(groups))
	for _, g := range groups {
		known[g.JID.String()] = true
		if err := s.applyGroup(ctx, accountID, g); err != nil {
			return err
		}
	}

	// Groups without a name that are not in the list (for example groups that the
	// owner left). Ask for them one by one, slowly.
	unnamed, err := s.q.ListChatsWithoutName(ctx, accountID)
	if err != nil {
		return fmt.Errorf("list unnamed chats: %w", err)
	}
	calls := 0
	for _, c := range unnamed {
		if c.Kind != ChatKindGroup && c.Kind != ChatKindCommunity {
			continue
		}
		if known[c.Jid] || calls >= maxGroupInfoCalls {
			continue
		}
		jid, err := types.ParseJID(c.Jid)
		if err != nil {
			continue
		}
		if calls > 0 && s.groupInfoDelay > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(s.groupInfoDelay):
			}
		}
		calls++
		info, err := cli.GetGroupInfo(ctx, jid)
		if err != nil {
			s.log.Debug("group info not available", "account", accountID, "group", c.Jid, "error", err)
			continue
		}
		if err := s.applyGroup(ctx, accountID, info); err != nil {
			return err
		}
	}
	return nil
}

// applyGroup saves the subject and the kind of a group to the chat, if the chat exists.
func (s *Service) applyGroup(ctx context.Context, accountID int64, g *types.GroupInfo) error {
	jids := []string{g.JID.String()}
	if g.Name != "" {
		if err := s.q.SetChatName(ctx, sqlcgen.SetChatNameParams{
			AccountID: accountID, Jids: jids, Name: g.Name, NameRank: rankContact,
		}); err != nil {
			return fmt.Errorf("save group name: %w", err)
		}
	}
	if g.IsParent {
		if err := s.q.SetChatKind(ctx, sqlcgen.SetChatKindParams{AccountID: accountID, Jids: jids, Kind: ChatKindCommunity}); err != nil {
			return fmt.Errorf("save group kind: %w", err)
		}
	}
	return nil
}

// webParser returns the parser for history messages of an account. A connected
// client is used if there is one. Without a client (unlinked account) a parser
// that knows only the JID of the owner is used.
func (s *Service) webParser(ctx context.Context, accountID int64) (wa.WebMessageParser, error) {
	if c := s.client(accountID); c != nil {
		return c, nil
	}
	acct, err := s.q.GetWAAccount(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("load account: %w", err)
	}
	jid, _ := types.ParseJID(acct.Jid)
	lid, _ := types.ParseJID(acct.Lid)
	return wa.NewOfflineParser(jid, lid), nil
}
