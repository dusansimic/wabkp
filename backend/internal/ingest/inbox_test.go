package ingest

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

var (
	ts0 = time.Unix(1_700_000_000, 0)
	ts1 = ts0.Add(time.Hour)
	ts2 = ts0.Add(2 * time.Hour)
)

// firstChunk is a realistic chunk: a direct chat, a group, a LID chat with a
// known phone number, and push names.
func firstChunk() *events.HistorySync {
	dm := types.NewJID("222", types.DefaultUserServer)
	grp := types.NewJID("123-456", types.GroupServer)
	lidChat := types.NewJID("9999", types.HiddenUserServer)
	evt := historySync(waHistorySync.HistorySync_INITIAL_BOOTSTRAP, 0, 40,
		conv(dm.String(), func(c *waHistorySync.Conversation) {
			c.Name = proto.String("Mira")
			c.EphemeralExpiration = proto.Uint32(604800)
			c.EndOfHistoryTransferType = waHistorySync.Conversation_COMPLETE_BUT_MORE_MESSAGES_REMAIN_ON_PRIMARY.Enum()
		},
			webText(dm, "D1", ts0, false, dm, "hi"),
			webText(dm, "D2", ts1, true, dm, "hello"),
		),
		conv(grp.String(), func(c *waHistorySync.Conversation) {
			c.Name = proto.String("Family")
			c.Archived = proto.Bool(true)
			c.Pinned = proto.Uint32(3)
			c.ConversationTimestamp = proto.Uint64(uint64(ts2.Unix()))
			c.EndOfHistoryTransferType = waHistorySync.Conversation_COMPLETE_AND_NO_MORE_MESSAGE_REMAIN_ON_PRIMARY.Enum()
		},
			webText(grp, "G1", ts0, false, dm, "morning"),
		),
		conv(lidChat.String(), nil, webText(lidChat, "L1", ts1, false, lidChat, "from lid")),
	)
	evt.Data.Pushnames = []*waHistorySync.Pushname{
		{ID: proto.String(dm.String()), Pushname: proto.String("Mira P")},
		{ID: proto.String("333@s.whatsapp.net"), Pushname: proto.String("Stranger")},
	}
	evt.Data.PhoneNumberToLidMappings = []*waHistorySync.PhoneNumberToLIDMapping{
		{PnJID: proto.String("444@s.whatsapp.net"), LidJID: proto.String(lidChat.String())},
	}
	return evt
}

func TestHistorySyncInboxRoundTrip(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	chunk := firstChunk()

	if err := e.svc.HandleHistorySync(ctx, e.acct.ID, chunk); err != nil {
		t.Fatal(err)
	}

	// S3 object: zstd of the marshaled payload.
	blobs, err := e.q.ListHistoryBlobs(ctx, e.acct.ID)
	if err != nil || len(blobs) != 1 {
		t.Fatalf("blobs: %v %v", blobs, err)
	}
	b := blobs[0]
	wantKey := e.prefix + "inbox/" + itoa(e.acct.ID) + "/" + itoa(b.ID) + ".pb.zst"
	if b.S3Key != wantKey {
		t.Errorf("key = %q, want %q", b.S3Key, wantKey)
	}
	if keys := storagetest.Keys(t, e.store, e.prefix); len(keys) != 1 || keys[0] != wantKey {
		t.Errorf("S3 keys = %v", keys)
	}
	back, err := e.svc.readBlob(ctx, b.S3Key)
	if err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(back, chunk.Data) {
		t.Error("blob does not round-trip")
	}
	if b.SyncType != int32(waHistorySync.HistorySync_INITIAL_BOOTSTRAP) || b.ChunkOrder != 0 || b.Progress != 40 {
		t.Errorf("blob row: %+v", b)
	}
	if b.RawBytes <= 0 || b.StoredBytes <= 0 {
		t.Errorf("sizes: %d / %d", b.RawBytes, b.StoredBytes)
	}

	// Chats.
	dm := e.chat("222@s.whatsapp.net")
	if dm.Kind != "dm" || dm.Name != "Mira" || dm.EphemeralSeconds != 604800 || !dm.HistoryEndType.Valid || dm.HistoryEndType.Int16 != 0 {
		t.Errorf("dm: %+v", dm)
	}
	if !dm.LastMsgAt.Time.Equal(ts1) {
		t.Errorf("dm last_msg_at = %v, want %v", dm.LastMsgAt.Time, ts1)
	}
	grp := e.chat("123-456@g.us")
	if grp.Kind != "group" || grp.Name != "Family" || !grp.Archived || !grp.Pinned || !grp.LastMsgAt.Time.Equal(ts2) || grp.HistoryEndType.Int16 != 1 {
		t.Errorf("group: %+v", grp)
	}
	// The LID chat has no mapping in the device store yet when the chunk
	// arrives, but the chunk carries the mapping itself.
	lid := e.chat("444@s.whatsapp.net")
	if lid.AltJid != "9999@lid" || lid.Kind != "dm" {
		t.Errorf("lid chat: %+v", lid)
	}

	// Inbox counts per conversation.
	var counts = map[string]int32{}
	rows, _ := e.pool.Query(ctx, "SELECT chat_jid, msg_count FROM app.history_blob_chats")
	for rows.Next() {
		var j string
		var n int32
		_ = rows.Scan(&j, &n)
		counts[j] = n
	}
	rows.Close()
	if counts["222@s.whatsapp.net"] != 2 || counts["123-456@g.us"] != 1 || counts["9999@lid"] != 1 || len(counts) != 3 {
		t.Errorf("blob chats: %v", counts)
	}
	var oldest, newest time.Time
	_ = e.pool.QueryRow(ctx, "SELECT oldest_ts, newest_ts FROM app.history_blob_chats WHERE chat_jid = '222@s.whatsapp.net'").Scan(&oldest, &newest)
	if !oldest.Equal(ts0) || !newest.Equal(ts1) {
		t.Errorf("range: %v - %v", oldest, newest)
	}

	// Participants and progress.
	p, err := e.q.GetParticipant(ctx, sqlcgen.GetParticipantParams{AccountID: e.acct.ID, Jid: "222@s.whatsapp.net"})
	if err != nil || p.PushName != "Mira P" {
		t.Errorf("participant: %+v %v", p, err)
	}
	if _, err := e.q.GetParticipant(ctx, sqlcgen.GetParticipantParams{AccountID: e.acct.ID, Jid: "333@s.whatsapp.net"}); err != nil {
		t.Errorf("stranger: %v", err)
	}
	acct, _ := e.q.GetWAAccount(ctx, e.acct.ID)
	if acct.HistoryProgress != 40 {
		t.Errorf("progress = %d", acct.HistoryProgress)
	}
}

func TestHistorySyncRedeliveryAddsNothing(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	chunk := firstChunk()
	if err := e.svc.HandleHistorySync(ctx, e.acct.ID, chunk); err != nil {
		t.Fatal(err)
	}
	snap := func() [5]int {
		return [5]int{
			e.count("SELECT count(*) FROM app.history_blobs"),
			e.count("SELECT count(*) FROM app.history_blob_chats"),
			e.count("SELECT coalesce(sum(msg_count),0) FROM app.history_blob_chats"),
			e.count("SELECT count(*) FROM app.chats"),
			len(storagetest.Keys(t, e.store, e.prefix)),
		}
	}
	before := snap()
	// WhatsApp delivers an equal chunk again (a new object with the same content).
	if err := e.svc.HandleHistorySync(ctx, e.acct.ID, cloneHistory(chunk)); err != nil {
		t.Fatal(err)
	}
	if after := snap(); after != before {
		t.Errorf("redelivery changed the data: %v -> %v", before, after)
	}
}

func TestHistorySyncSecondChunkAddsToChat(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	dm := types.NewJID("222", types.DefaultUserServer)
	if err := e.svc.HandleHistorySync(ctx, e.acct.ID, firstChunk()); err != nil {
		t.Fatal(err)
	}
	second := historySync(waHistorySync.HistorySync_ON_DEMAND, 1, 0,
		conv(dm.String(), func(c *waHistorySync.Conversation) {
			c.EndOfHistoryTransferType = waHistorySync.Conversation_COMPLETE_ON_DEMAND_SYNC_BUT_MORE_MSG_REMAIN_ON_PRIMARY.Enum()
		}, webText(dm, "D0", ts0.Add(-time.Hour), false, dm, "older")),
	)
	if err := e.svc.HandleHistorySync(ctx, e.acct.ID, second); err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT count(*) FROM app.history_blobs"); n != 2 {
		t.Errorf("blobs = %d", n)
	}
	c := e.chat("222@s.whatsapp.net")
	if c.HistoryEndType.Int16 != 2 || c.Name != "Mira" {
		t.Errorf("chat after on-demand chunk: %+v", c)
	}
	if !c.LastMsgAt.Time.Equal(ts1) {
		t.Errorf("last_msg_at moved back: %v", c.LastMsgAt.Time)
	}
	n, err := e.q.CountInboxMessages(ctx, sqlcgen.CountInboxMessagesParams{AccountID: e.acct.ID, Jids: []string{c.Jid}})
	if err != nil || n != 3 {
		t.Errorf("inbox count = %d, %v", n, err)
	}
	// On-demand progress must not move the account progress.
	acct, _ := e.q.GetWAAccount(ctx, e.acct.ID)
	if acct.HistoryProgress != 40 {
		t.Errorf("progress = %d", acct.HistoryProgress)
	}
}

func TestHistoryProgressNeverGoesDownAndQueuesNames(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	dm := types.NewJID("222", types.DefaultUserServer)
	mk := func(chunk, progress uint32) *events.HistorySync {
		return historySync(waHistorySync.HistorySync_RECENT, chunk, progress, conv(dm.String(), nil, webText(dm, itoa(int64(chunk)), ts0, false, dm, "x")))
	}
	for _, step := range []struct{ chunk, progress uint32 }{{0, 50}, {1, 30}, {2, 100}} {
		if err := e.svc.HandleHistorySync(ctx, e.acct.ID, mk(step.chunk, step.progress)); err != nil {
			t.Fatal(err)
		}
		acct, _ := e.q.GetWAAccount(ctx, e.acct.ID)
		want := int32(max(50, step.progress))
		if acct.HistoryProgress != want {
			t.Errorf("after progress %d: %d, want %d", step.progress, acct.HistoryProgress, want)
		}
	}
	// 100 % queues one names refresh.
	if n := e.count("SELECT count(*) FROM app.tasks WHERE kind = $1 AND state = 'queued'", TaskRefreshChatNames); n != 1 {
		t.Errorf("refresh tasks = %d", n)
	}
}

type failingObjects struct{ Objects }

func (failingObjects) Put(context.Context, string, []byte, string) error {
	return errors.New("s3 down")
}

func TestHistorySyncUploadFailureLeavesNothing(t *testing.T) {
	e := newEnv(t)
	e.svc.objects = failingObjects{e.svc.objects}
	e.svc.uploadTimeout = 300 * time.Millisecond
	err := e.svc.HandleHistorySync(e.ctx(), e.acct.ID, firstChunk())
	if err == nil {
		t.Fatal("expected an error")
	}
	if n := e.count("SELECT count(*) FROM app.history_blobs") + e.count("SELECT count(*) FROM app.chats"); n != 0 {
		t.Errorf("rows were written: %d", n)
	}
	// The same chunk can be handled when S3 is back.
	e.svc.objects = e.svc.objects.(failingObjects).Objects
	if err := e.svc.HandleHistorySync(e.ctx(), e.acct.ID, firstChunk()); err != nil {
		t.Fatal(err)
	}
}

func TestChatFirstSeenAsLIDJoinsPhoneChatLater(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	lid := types.NewJID("5555", types.HiddenUserServer)
	pn := types.NewJID("666", types.DefaultUserServer)

	// The mapping is unknown: the chat is keyed by the LID.
	first := historySync(waHistorySync.HistorySync_RECENT, 0, 10, conv(lid.String(), nil, webText(lid, "A", ts0, false, lid, "x")))
	if err := e.svc.HandleHistorySync(ctx, e.acct.ID, first); err != nil {
		t.Fatal(err)
	}
	if c := e.chat(lid.String()); c.AltJid != "" {
		t.Fatalf("setup: %+v", c)
	}

	// Later the phone number is known, and the chat comes again.
	e.client.LIDs.Add(lid, pn)
	second := historySync(waHistorySync.HistorySync_RECENT, 1, 20, conv(lid.String(), nil, webText(lid, "B", ts1, false, lid, "y")))
	if err := e.svc.HandleHistorySync(ctx, e.acct.ID, second); err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT count(*) FROM app.chats"); n != 1 {
		t.Fatalf("chats = %d, want 1 (the LID chat must be renamed)", n)
	}
	c := e.chat(pn.String())
	if c.AltJid != lid.String() {
		t.Errorf("chat: %+v", c)
	}
	// Both blobs are found through the chat.
	n, _ := e.q.CountInboxMessages(ctx, sqlcgen.CountInboxMessagesParams{AccountID: e.acct.ID, Jids: []string{c.Jid, c.AltJid}})
	if n != 2 {
		t.Errorf("inbox count = %d", n)
	}
}
