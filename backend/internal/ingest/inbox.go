package ingest

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/store"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

// historyDoneProgress is the progress of the last history chunk.
const historyDoneProgress = 100

// InboxKey is the S3 key of an inbox blob.
func (s *Service) InboxKey(accountID, blobID int64) string {
	return fmt.Sprintf("%sinbox/%d/%d.pb.zst", s.prefix, accountID, blobID)
}

// HandleHistorySync stores one chunk of the history sync.
//
// History arrives once after pairing and is not sent again, so the chunk must
// be safe before the handler returns: it is compressed and uploaded to S3
// inside the handler (bounded by the upload timeout, with retries), then the
// index rows and the chat catalog are written in one transaction. If anything
// fails, the error is returned. Whatsmeow does not re-deliver history chunks
// on its own, but the error is logged loudly.
//
// The same chunk delivered again (same content) does nothing.
func (s *Service) HandleHistorySync(ctx context.Context, accountID int64, evt *events.HistorySync) error {
	data := evt.Data
	if data == nil {
		return nil
	}
	log := s.log.With("account", accountID, "sync_type", data.GetSyncType().String(), "chunk", data.GetChunkOrder(), "progress", data.GetProgress())

	raw, err := proto.MarshalOptions{Deterministic: true}.Marshal(data)
	if err != nil {
		return fmt.Errorf("marshal history sync: %w", err)
	}
	sum := sha256.Sum256(raw)
	if _, err := s.q.FindHistoryBlobBySHA(ctx, sqlcgen.FindHistoryBlobBySHAParams{AccountID: accountID, ContentSha256: sum[:]}); err == nil {
		log.Info("history chunk was stored before, ignoring it")
		return nil
	}

	// The LID mappings must be known before chats are keyed. Whatsmeow saves
	// them in the background, so save them here too (it is idempotent).
	s.storeMappings(ctx, accountID, data)

	stored := s.enc.EncodeAll(raw, nil)
	blobID, err := s.q.ReserveHistoryBlobID(ctx)
	if err != nil {
		return fmt.Errorf("reserve blob id: %w", err)
	}
	key := s.InboxKey(accountID, blobID)
	if err := s.upload(ctx, key, stored); err != nil {
		log.Error("history chunk could not be saved to S3, the chunk is lost", "error", err)
		return err
	}

	created, err := s.indexHistory(ctx, accountID, blobID, key, sum[:], int64(len(raw)), int64(len(stored)), data)
	if err != nil {
		// Do not leave an object that no row points to.
		_ = s.objects.Delete(context.WithoutCancel(ctx), key)
		if isUniqueViolation(err) {
			log.Info("history chunk was stored by a parallel call, ignoring it")
			return nil
		}
		log.Error("history chunk could not be indexed, the chunk is lost", "error", err)
		return err
	}
	log.Info("history chunk stored", "blob", blobID, "raw_bytes", len(raw), "stored_bytes", len(stored), "chats", created)

	if data.GetProgress() >= historyDoneProgress {
		s.requestNames(ctx, accountID, 10*time.Second)
	}
	// Chats with a backup job take the messages now (answers to on-demand
	// requests too). The blob is safe, so a failure here is recoverable: the
	// import step of the job reads the inbox again.
	if err := s.stageHistoryForJobs(ctx, accountID, data); err != nil {
		log.Error("history chunk could not be staged for backup jobs", "error", err)
		return err
	}
	return nil
}

// upload puts the object to S3. It tries three times, in the time of the upload timeout.
func (s *Service) upload(ctx context.Context, key string, body []byte) error {
	ctx, cancel := context.WithTimeout(ctx, s.uploadTimeout)
	defer cancel()
	var err error
	for attempt, wait := range []time.Duration{0, 2 * time.Second, 5 * time.Second} {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return fmt.Errorf("upload history chunk: %w (last error: %w)", ctx.Err(), err)
			case <-time.After(wait):
			}
		}
		if err = s.objects.Put(ctx, key, body, "application/zstd"); err == nil {
			return nil
		}
		s.log.Warn("upload of history chunk failed", "key", key, "attempt", attempt+1, "error", err)
	}
	return fmt.Errorf("upload history chunk: %w", err)
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

// storeMappings saves the phone number to LID mappings of the chunk in the device store.
func (s *Service) storeMappings(ctx context.Context, accountID int64, data *waHistorySync.HistorySync) {
	list := data.GetPhoneNumberToLidMappings()
	cli := s.client(accountID)
	if len(list) == 0 || cli == nil || cli.Store() == nil || cli.Store().LIDs == nil {
		return
	}
	mappings := make([]store.LIDMapping, 0, len(list))
	for _, m := range list {
		lid, err1 := types.ParseJID(m.GetLidJID())
		pn, err2 := types.ParseJID(m.GetPnJID())
		if err1 != nil || err2 != nil || !isLID(lid) || !isPhoneJID(pn) {
			continue
		}
		mappings = append(mappings, store.LIDMapping{LID: lid, PN: pn})
	}
	if len(mappings) == 0 {
		return
	}
	if err := cli.Store().LIDs.PutManyLIDMappings(ctx, mappings); err != nil {
		s.log.Warn("save LID mappings of history sync", "account", accountID, "error", err)
	}
}

// indexHistory writes the blob row, the chat catalog and the push names in one
// transaction. It returns the number of conversations.
func (s *Service) indexHistory(ctx context.Context, accountID, blobID int64, key string, sum []byte, rawBytes, storedBytes int64, data *waHistorySync.HistorySync) (int, error) {
	res := s.resolver(accountID)
	cli := s.client(accountID)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, fmt.Errorf("begin: %w", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	q := s.q.WithTx(tx)

	if err := q.InsertHistoryBlob(ctx, sqlcgen.InsertHistoryBlobParams{
		ID: blobID, AccountID: accountID,
		SyncType:      int32(data.GetSyncType()),
		ChunkOrder:    int32(data.GetChunkOrder()),
		Progress:      int32(data.GetProgress()),
		S3Key:         key,
		RawBytes:      rawBytes,
		StoredBytes:   storedBytes,
		ContentSha256: sum,
	}); err != nil {
		return 0, fmt.Errorf("insert history blob: %w", err)
	}

	// Push names of this chunk give names to chats and to participants.
	pushNames := make(map[string]string)
	var pJIDs, pAlts, pNames []string
	for _, p := range data.GetPushnames() {
		name := p.GetPushname()
		if name == "" || p.GetID() == "" {
			continue
		}
		jid, alt := res.CanonicalString(ctx, p.GetID())
		if _, dup := pushNames[jid]; dup {
			continue
		}
		pushNames[jid] = name
		pJIDs, pAlts, pNames = append(pJIDs, jid), append(pAlts, alt), append(pNames, name)
	}

	stats := newBlobStats()
	for _, conv := range data.GetConversations() {
		jid, err := types.ParseJID(conv.GetID())
		if err != nil || !isTrackedChat(jid) {
			continue
		}
		stats.add(conv)
		update := s.chatFromConversation(ctx, accountID, res, cli, conv, jid, pushNames)
		if _, err := upsertChat(ctx, q, update); err != nil {
			return 0, err
		}
	}
	if len(stats.jids) > 0 {
		if err := q.InsertHistoryBlobChats(ctx, sqlcgen.InsertHistoryBlobChatsParams{
			BlobID: blobID, ChatJids: stats.jids, MsgCounts: stats.counts, OldestTs: stats.oldest, NewestTs: stats.newest,
		}); err != nil {
			return 0, fmt.Errorf("insert blob chats: %w", err)
		}
	}

	if len(pJIDs) > 0 {
		if err := q.UpsertParticipants(ctx, sqlcgen.UpsertParticipantsParams{
			AccountID: accountID, Jids: pJIDs, AltJids: pAlts,
			DisplayNames: make([]string, len(pJIDs)), PushNames: pNames,
		}); err != nil {
			return 0, fmt.Errorf("upsert participants: %w", err)
		}
		// A chat created by an earlier chunk gets its push name now.
		if _, err := q.ApplyParticipantPushNames(ctx, accountID); err != nil {
			return 0, fmt.Errorf("apply push names: %w", err)
		}
	}
	if p := data.Progress; p != nil && isInitialSync(data.GetSyncType()) {
		if err := q.RaiseWAAccountHistoryProgress(ctx, sqlcgen.RaiseWAAccountHistoryProgressParams{ID: accountID, Progress: int32(min(*p, 100))}); err != nil {
			return 0, fmt.Errorf("save history progress: %w", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return len(stats.jids), nil
}

// isInitialSync tells if the sync type belongs to the sync that follows pairing.
// On-demand answers have their own progress that does not mean the account sync.
func isInitialSync(t waHistorySync.HistorySync_HistorySyncType) bool {
	switch t {
	case waHistorySync.HistorySync_INITIAL_BOOTSTRAP, waHistorySync.HistorySync_FULL,
		waHistorySync.HistorySync_RECENT, waHistorySync.HistorySync_PUSH_NAME,
		waHistorySync.HistorySync_NON_BLOCKING_DATA:
		return true
	}
	return false
}

// chatFromConversation builds the chat data of a conversation.
func (s *Service) chatFromConversation(ctx context.Context, accountID int64, res *Resolver, cli wa.Client, conv *waHistorySync.Conversation, jid types.JID, pushNames map[string]string) chatUpdate {
	primary, alt := res.Canonical(ctx, jid)
	// The conversation can name the other form itself.
	if alt.IsEmpty() {
		if hint, err := types.ParseJID(firstNonEmpty(conv.GetPnJID(), conv.GetLidJID())); err == nil && !hint.IsEmpty() && hint.Server != primary.Server {
			alt = hint.ToNonAD()
			if isLID(primary) && isPhoneJID(alt) {
				primary, alt = alt, primary
			}
		}
	}
	u := chatUpdate{
		AccountID: accountID,
		JID:       primary,
		AltJID:    alt,
		Kind:      chatKind(primary, conv.GetIsParentGroup()),
	}
	if conv.Archived != nil {
		u.Archived = ptr(conv.GetArchived())
	}
	if conv.Pinned != nil {
		u.Pinned = ptr(conv.GetPinned() > 0)
	}
	if conv.EphemeralExpiration != nil {
		u.EphemeralSeconds = ptr(int32(conv.GetEphemeralExpiration()))
	}
	if conv.EndOfHistoryTransferType != nil {
		u.HistoryEndType = ptr(int16(conv.GetEndOfHistoryTransferType()))
	}
	if ts := lastMessageTime(conv); !ts.IsZero() {
		u.LastMsgAt = &ts
	}

	switch u.Kind {
	case ChatKindDM:
		u.Name, u.NameRank = s.dmName(ctx, cli, primary, alt, conv, pushNames)
	default:
		// The conversation name of a group is its subject.
		u.Name = firstNonEmpty(conv.GetName(), conv.GetDisplayName())
		u.NameRank = rankContact
	}
	return u
}

// lastMessageTime gives the time of the last message of a conversation.
func lastMessageTime(conv *waHistorySync.Conversation) time.Time {
	var ts uint64
	for _, v := range []uint64{conv.GetConversationTimestamp(), conv.GetLastMsgTimestamp()} {
		ts = max(ts, v)
	}
	for _, m := range conv.GetMessages() {
		ts = max(ts, m.GetMessage().GetMessageTimestamp())
	}
	if ts == 0 {
		return time.Time{}
	}
	return time.Unix(int64(ts), 0)
}

// blobStats collects the message counts per conversation of one chunk.
type blobStats struct {
	idx    map[string]int
	jids   []string
	counts []int32
	oldest []pgtype.Timestamptz
	newest []pgtype.Timestamptz
}

func newBlobStats() *blobStats { return &blobStats{idx: make(map[string]int)} }

func (b *blobStats) add(conv *waHistorySync.Conversation) {
	i, ok := b.idx[conv.GetID()]
	if !ok {
		i = len(b.jids)
		b.idx[conv.GetID()] = i
		b.jids = append(b.jids, conv.GetID())
		b.counts = append(b.counts, 0)
		b.oldest = append(b.oldest, pgtype.Timestamptz{})
		b.newest = append(b.newest, pgtype.Timestamptz{})
	}
	for _, m := range conv.GetMessages() {
		wm := m.GetMessage()
		if wm == nil {
			continue
		}
		b.counts[i]++
		ts := time.Unix(int64(wm.GetMessageTimestamp()), 0)
		if !b.oldest[i].Valid || ts.Before(b.oldest[i].Time) {
			b.oldest[i] = pgtype.Timestamptz{Time: ts, Valid: true}
		}
		if !b.newest[i].Valid || ts.After(b.newest[i].Time) {
			b.newest[i] = pgtype.Timestamptz{Time: ts, Valid: true}
		}
	}
}

// ImportResult is the outcome of ImportChatFromInbox.
type ImportResult struct {
	// Blobs is the number of inbox blobs that were read.
	Blobs int
	// Messages is the number of messages that were found in the range.
	Messages int
	// Inserted is the number of new staging rows.
	Inserted int
	// Skipped is the number of messages that could not be read or that are
	// not stored (silent protocol messages).
	Skipped int
}

// ImportChatFromInbox reads the inbox blobs that have messages of the chat,
// normalizes the messages and stages them. from and to limit the time of the
// messages. A zero time means no limit. It is safe to run again: messages that
// are staged already are not added twice.
func (s *Service) ImportChatFromInbox(ctx context.Context, accountID int64, chatJID string, from, to time.Time) (ImportResult, error) {
	var res ImportResult
	chat, err := s.findChat(ctx, accountID, chatJID)
	if err != nil {
		return res, err
	}
	jids := map[string]bool{chat.Jid: true, chatJID: true}
	if chat.AltJid != "" {
		jids[chat.AltJid] = true
	}
	jidList := make([]string, 0, len(jids))
	for j := range jids {
		jidList = append(jidList, j)
	}

	params := sqlcgen.ListBlobsForChatParams{AccountID: accountID, Jids: jidList}
	if !from.IsZero() {
		params.FromTs = pgtype.Timestamptz{Time: from, Valid: true}
	}
	if !to.IsZero() {
		params.ToTs = pgtype.Timestamptz{Time: to, Valid: true}
	}
	rows, err := s.q.ListBlobsForChat(ctx, params)
	if err != nil {
		return res, fmt.Errorf("list inbox blobs: %w", err)
	}

	parser, err := s.webParser(ctx, accountID)
	if err != nil {
		return res, err
	}
	resolver := s.resolver(accountID)

	sp := stageParams{accountID: accountID, chat: chat, from: from, to: to, parser: parser, resolver: resolver}
	done := make(map[int64]bool)
	pushNames := make(map[string]string)
	for _, row := range rows {
		if done[row.ID] {
			continue
		}
		done[row.ID] = true
		res.Blobs++

		blob, err := s.readBlob(ctx, row.S3Key)
		if err != nil {
			return res, fmt.Errorf("read inbox blob %d: %w", row.ID, err)
		}
		for _, conv := range blob.GetConversations() {
			if !jids[conv.GetID()] {
				continue
			}
			convJID, err := types.ParseJID(conv.GetID())
			if err != nil {
				continue
			}
			if err := s.stageConversation(ctx, sp, convJID, conv.GetMessages(), &res, pushNames); err != nil {
				return res, err
			}
		}
	}

	if len(pushNames) > 0 {
		p := sqlcgen.UpsertParticipantsParams{AccountID: accountID}
		for jid, name := range pushNames {
			j, a := resolver.CanonicalString(ctx, jid)
			p.Jids, p.AltJids, p.DisplayNames, p.PushNames = append(p.Jids, j), append(p.AltJids, a), append(p.DisplayNames, ""), append(p.PushNames, name)
		}
		if err := s.q.UpsertParticipants(ctx, p); err != nil {
			return res, fmt.Errorf("upsert participants: %w", err)
		}
	}
	return res, nil
}

// stageParams are the fixed arguments of stageConversation.
type stageParams struct {
	accountID int64
	chat      sqlcgen.AppChat
	// from and to limit the time of the messages. A zero time means no limit.
	from, to time.Time
	parser   wa.WebMessageParser
	resolver *Resolver
}

// stageConversation parses the history messages of one conversation of the
// chat, normalizes them and stages them in batches. Counters go to res. Push
// names of senders are collected in pushNames.
func (s *Service) stageConversation(ctx context.Context, p stageParams, convJID types.JID, msgs []*waHistorySync.HistorySyncMsg, res *ImportResult, pushNames map[string]string) error {
	var batch []NormalizedMessage
	flush := func() error {
		if len(batch) == 0 {
			return nil
		}
		sr, err := s.StageMessages(ctx, p.chat.ID, batch)
		res.Inserted += sr.Inserted
		res.Skipped += sr.Skipped
		batch = batch[:0]
		return err
	}
	for _, hm := range msgs {
		wm := hm.GetMessage()
		if wm == nil {
			continue
		}
		ts := time.Unix(int64(wm.GetMessageTimestamp()), 0)
		if (!p.from.IsZero() && ts.Before(p.from)) || (!p.to.IsZero() && ts.After(p.to)) {
			continue
		}
		evt, err := p.parser.ParseWebMessage(convJID, wm)
		if err != nil {
			s.log.Debug("history message cannot be parsed", "account", p.accountID, "chat", p.chat.Jid, "error", err)
			res.Skipped++
			continue
		}
		nm, _ := Normalize(evt)
		p.resolver.ApplySender(ctx, &nm)
		res.Messages++
		if !nm.FromMe && nm.PushName != "" && nm.SenderJID != "" {
			pushNames[nm.SenderJID] = nm.PushName
		}
		batch = append(batch, nm)
		if len(batch) >= stageBatchSize {
			if err := flush(); err != nil {
				return err
			}
		}
	}
	return flush()
}

// findChat finds a chat of the account by any form of its JID.
func (s *Service) findChat(ctx context.Context, accountID int64, jid string) (sqlcgen.AppChat, error) {
	chat, err := s.q.FindChatByJIDs(ctx, sqlcgen.FindChatByJIDsParams{AccountID: accountID, Jids: []string{jid}, Jid: jid})
	if err != nil {
		return sqlcgen.AppChat{}, fmt.Errorf("%w: %s", ErrChatNotFound, jid)
	}
	return chat, nil
}

// readBlob downloads and decodes an inbox blob.
func (s *Service) readBlob(ctx context.Context, key string) (*waHistorySync.HistorySync, error) {
	stored, err := s.objects.Get(ctx, key)
	if err != nil {
		return nil, err
	}
	raw, err := s.dec.DecodeAll(stored, nil)
	if err != nil {
		return nil, fmt.Errorf("decompress: %w", err)
	}
	var out waHistorySync.HistorySync
	if err := proto.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("unmarshal: %w", err)
	}
	return &out, nil
}
