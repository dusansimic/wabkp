package ingest

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgtype"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// HandleMessage handles a live message. It keeps the chat catalog current: it
// creates unknown chats, moves last_msg_at and learns push names. If the chat
// has a continuous backup job that is not paused, it also stages the message
// (media downloads are queued by the staged hook). The handler only writes to
// Postgres. Errors are returned, so WhatsApp delivers the message again.
func (s *Service) HandleMessage(ctx context.Context, accountID int64, evt *events.Message) error {
	chatJID := evt.Info.Chat
	if !isTrackedChat(chatJID) {
		return nil
	}
	nm, _ := Normalize(evt)
	if nm.Silent {
		return nil
	}

	res := s.resolver(accountID)
	primary, alt := res.Canonical(ctx, chatJID)
	if alt.IsEmpty() {
		// The event can carry the phone JID of a LID chat.
		hint := evt.Info.SenderAlt
		if evt.Info.IsFromMe {
			hint = evt.Info.RecipientAlt
		}
		if isLID(primary) && isPhoneJID(hint) {
			primary, alt = hint.ToNonAD(), primary
		}
	}

	update := chatUpdate{AccountID: accountID, JID: primary, AltJID: alt, Kind: chatKind(primary, false)}
	// Reactions, edits and deletes are not new messages of the chat.
	switch nm.Kind {
	case archivev1.Kind_KIND_REACTION, archivev1.Kind_KIND_EDIT, archivev1.Kind_KIND_REVOKE:
	default:
		ts := evt.Info.Timestamp
		update.LastMsgAt = &ts
	}
	// The sender of a direct message names the chat.
	if update.Kind == ChatKindDM && !evt.Info.IsFromMe && evt.Info.PushName != "" {
		update.Name, update.NameRank = trimmed(evt.Info.PushName), rankPush
	}

	row, err := upsertChat(ctx, s.q, update)
	if err != nil {
		return err
	}
	if row.Inserted && update.Kind != ChatKindDM {
		// A new group has no name yet.
		s.requestNames(ctx, accountID, 5*time.Second)
	}

	res.ApplySender(ctx, &nm)
	if !evt.Info.IsFromMe && evt.Info.PushName != "" && nm.SenderJID != "" {
		if err := s.q.UpsertParticipants(ctx, sqlcgen.UpsertParticipantsParams{
			AccountID: accountID, Jids: []string{nm.SenderJID}, AltJids: []string{nm.SenderAltJID},
			DisplayNames: []string{""}, PushNames: []string{trimmed(evt.Info.PushName)},
		}); err != nil {
			return fmt.Errorf("save push name: %w", err)
		}
	}
	// A chat with a continuous backup job also stores the message.
	return s.stageLive(ctx, row.ID, nm)
}

func trimmed(s string) string { return strings.TrimSpace(s) }

// HandleConnected queues the first names refresh of an account after the first
// connection in this process.
func (s *Service) HandleConnected(ctx context.Context, accountID int64, _ *events.Connected) error {
	if _, loaded := s.namesRequested.LoadOrStore(accountID, struct{}{}); !loaded {
		s.requestNames(ctx, accountID, firstRefreshDelay)
	}
	return nil
}

// chatForEvent finds or creates the chat of an app state event, without
// changing anything else. The result is the chat row.
func (s *Service) chatForEvent(ctx context.Context, accountID int64, jid types.JID, update func(*chatUpdate)) (sqlcgen.UpsertChatRow, error) {
	if !isTrackedChat(jid) {
		return sqlcgen.UpsertChatRow{}, nil
	}
	primary, alt := s.resolver(accountID).Canonical(ctx, jid)
	u := chatUpdate{AccountID: accountID, JID: primary, AltJID: alt, Kind: chatKind(primary, false)}
	update(&u)
	return upsertChat(ctx, s.q, u)
}

// HandleArchive handles an archive or unarchive on the phone.
func (s *Service) HandleArchive(ctx context.Context, accountID int64, evt *events.Archive) error {
	if evt.Action == nil {
		return nil
	}
	_, err := s.chatForEvent(ctx, accountID, evt.JID, func(u *chatUpdate) { u.Archived = ptr(evt.Action.GetArchived()) })
	return err
}

// HandlePin handles a pin or unpin on the phone.
func (s *Service) HandlePin(ctx context.Context, accountID int64, evt *events.Pin) error {
	if evt.Action == nil {
		return nil
	}
	_, err := s.chatForEvent(ctx, accountID, evt.JID, func(u *chatUpdate) { u.Pinned = ptr(evt.Action.GetPinned()) })
	return err
}

// HandleMute handles a mute or unmute on the phone.
func (s *Service) HandleMute(ctx context.Context, accountID int64, evt *events.Mute) error {
	if evt.Action == nil || !isTrackedChat(evt.JID) {
		return nil
	}
	row, err := s.chatForEvent(ctx, accountID, evt.JID, func(*chatUpdate) {})
	if err != nil {
		return err
	}
	var until pgtype.Timestamptz
	if evt.Action.GetMuted() {
		end := evt.Action.GetMuteEndTimestamp()
		switch {
		case end <= 0: // -1 means forever
			until = pgtype.Timestamptz{Time: time.Date(9999, 12, 31, 23, 59, 59, 0, time.UTC), Valid: true}
		default:
			until = pgtype.Timestamptz{Time: time.Unix(end, 0), Valid: true}
		}
	}
	if err := s.q.SetChatMutedUntil(ctx, sqlcgen.SetChatMutedUntilParams{ID: row.ID, MutedUntil: until}); err != nil {
		return fmt.Errorf("save mute: %w", err)
	}
	return nil
}

// HandleContact handles a change of the address book on the phone. The name
// goes to the participant and to the direct chat with this person.
func (s *Service) HandleContact(ctx context.Context, accountID int64, evt *events.Contact) error {
	if evt.Action == nil {
		return nil
	}
	display := firstNonEmpty(evt.Action.GetFullName(), evt.Action.GetFirstName())
	if display == "" {
		return nil
	}
	return s.saveName(ctx, accountID, evt.JID, types.EmptyJID, display, "", rankContact)
}

// HandlePushName handles a new push name of a person.
func (s *Service) HandlePushName(ctx context.Context, accountID int64, evt *events.PushName) error {
	name := trimmed(evt.NewPushName)
	if name == "" {
		return nil
	}
	return s.saveName(ctx, accountID, evt.JID, evt.JIDAlt, "", name, rankPush)
}

// saveName stores a name for a person and gives it to the direct chat if the
// rank allows it.
func (s *Service) saveName(ctx context.Context, accountID int64, jid, jidAlt types.JID, display, push string, rank int16) error {
	if jid.IsEmpty() {
		return nil
	}
	primary, alt := s.resolver(accountID).Canonical(ctx, jid)
	if alt.IsEmpty() && !jidAlt.IsEmpty() && jidAlt.Server != primary.Server {
		if isLID(primary) && isPhoneJID(jidAlt) {
			primary, alt = jidAlt.ToNonAD(), primary
		} else {
			alt = jidAlt.ToNonAD()
		}
	}
	altStr := ""
	jids := []string{primary.String()}
	if !alt.IsEmpty() {
		altStr = alt.String()
		jids = append(jids, altStr)
	}
	if err := s.q.UpsertParticipants(ctx, sqlcgen.UpsertParticipantsParams{
		AccountID: accountID, Jids: []string{primary.String()}, AltJids: []string{altStr},
		DisplayNames: []string{display}, PushNames: []string{push},
	}); err != nil {
		return fmt.Errorf("save participant: %w", err)
	}
	if err := s.q.SetChatName(ctx, sqlcgen.SetChatNameParams{
		AccountID: accountID, Jids: jids, Name: firstNonEmpty(display, push), NameRank: rank,
	}); err != nil {
		return fmt.Errorf("save chat name: %w", err)
	}
	return nil
}
