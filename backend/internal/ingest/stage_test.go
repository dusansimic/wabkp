package ingest

import (
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

func (e *env) makeChat(jid types.JID, name string) sqlcgen.AppChat {
	e.t.Helper()
	row, err := upsertChat(e.ctx(), e.q, chatUpdate{AccountID: e.acct.ID, JID: jid, Kind: chatKind(jid, false), Name: name, NameRank: rankHistory})
	if err != nil {
		e.t.Fatal(err)
	}
	return e.chat(row.Jid)
}

func liveText(chat types.JID, id string, ts time.Time, text string) NormalizedMessage {
	evt := liveMsg(&waE2E.Message{Conversation: proto.String(text)})
	evt.Info.ID, evt.Info.Timestamp = id, ts
	evt.Info.Chat, evt.Info.Sender = chat, chat
	nm, _ := Normalize(evt)
	return nm
}

func liveImage(chat types.JID, id string, ts time.Time, sha byte) NormalizedMessage {
	evt := liveMsg(&waE2E.Message{ImageMessage: &waE2E.ImageMessage{
		Mimetype: proto.String("image/jpeg"), FileSHA256: []byte{sha}, FileEncSHA256: []byte{sha, 1}, MediaKey: []byte{sha, 2},
		FileLength: proto.Uint64(500), DirectPath: proto.String("/v/" + id),
	}})
	evt.Info.ID, evt.Info.Timestamp = id, ts
	evt.Info.Chat, evt.Info.Sender = chat, chat
	nm, _ := Normalize(evt)
	return nm
}

func TestStageMessagesDedup(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	peer := types.NewJID("222", types.DefaultUserServer)
	chat := e.makeChat(peer, "Mira")

	msgs := []NormalizedMessage{
		liveText(peer, "M1", ts0, "one"),
		liveText(peer, "M2", ts1, "two"),
		liveImage(peer, "M3", ts2, 7),
		liveText(peer, "M1", ts0, "one again in the same batch"),
		{Silent: true, WAID: "SILENT"},
		{WAID: ""},
	}
	res, err := e.svc.StageMessages(ctx, chat.ID, msgs)
	if err != nil {
		t.Fatal(err)
	}
	if res.Received != 6 || res.Inserted != 3 || res.Skipped != 3 {
		t.Errorf("first run: %+v", res)
	}

	// Same messages again: nothing new. A new message is added.
	res, err = e.svc.StageMessages(ctx, chat.ID, append(msgs[:3:3], liveText(peer, "M4", ts2, "four")))
	if err != nil {
		t.Fatal(err)
	}
	if res.Inserted != 1 {
		t.Errorf("second run inserted %d, want 1", res.Inserted)
	}
	if n := e.count("SELECT count(*) FROM app.messages WHERE chat_id = $1", chat.ID); n != 4 {
		t.Errorf("rows = %d", n)
	}

	// Stored row: columns and the raw archive record.
	var kind int16
	var raw []byte
	var sender string
	var mediaID *int64
	if err := e.pool.QueryRow(ctx, "SELECT kind, raw, sender_jid, media_id FROM app.messages WHERE chat_id = $1 AND wa_id = 'M3'", chat.ID).Scan(&kind, &raw, &sender, &mediaID); err != nil {
		t.Fatal(err)
	}
	if archivev1.Kind(kind) != archivev1.Kind_KIND_IMAGE || sender != peer.String() || mediaID == nil {
		t.Errorf("row M3: kind=%d sender=%s media=%v", kind, sender, mediaID)
	}
	var rec archivev1.ArchivedMessage
	if err := proto.Unmarshal(raw, &rec); err != nil {
		t.Fatal(err)
	}
	if rec.GetWaId() != "M3" || rec.GetTsMs() != ts2.UnixMilli() || rec.GetMediaSha256() != "07" || len(rec.GetE2EMessage()) == 0 {
		t.Errorf("raw record: %v", &rec)
	}
}

func TestStageMessagesMediaRows(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	a := e.makeChat(types.NewJID("222", types.DefaultUserServer), "A")
	b := e.makeChat(types.NewJID("333", types.DefaultUserServer), "B")
	pa, pb := types.NewJID("222", types.DefaultUserServer), types.NewJID("333", types.DefaultUserServer)

	// The same file (sha 9) is in two chats. A second file (sha 5) is only in A.
	if _, err := e.svc.StageMessages(ctx, a.ID, []NormalizedMessage{liveImage(pa, "A1", ts0, 9), liveImage(pa, "A2", ts1, 5), liveImage(pa, "A3", ts2, 9)}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.StageMessages(ctx, b.ID, []NormalizedMessage{liveImage(pb, "B1", ts0, 9)}); err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT count(*) FROM app.media"); n != 2 {
		t.Fatalf("media rows = %d, want 2 (one per file hash)", n)
	}
	if n := e.count("SELECT count(DISTINCT media_id) FROM app.messages WHERE media_id IS NOT NULL"); n != 2 {
		t.Errorf("distinct linked media = %d", n)
	}
	// All three messages with sha 9 point at one row.
	if n := e.count("SELECT count(DISTINCT m.media_id) FROM app.messages m JOIN app.media d ON d.id = m.media_id WHERE d.file_sha256 = '\\x09'::bytea"); n != 1 {
		t.Errorf("sha 9 media rows = %d", n)
	}

	var m sqlcgen.AppMedium
	row := e.pool.QueryRow(ctx, "SELECT id, account_id, file_sha256, kind, mimetype, file_length, s3_key, state, attempts, last_error, direct_path, media_key, enc_sha256, source_chat_id, source_wa_id, updated_at FROM app.media WHERE file_sha256 = '\\x09'::bytea")
	if err := row.Scan(&m.ID, &m.AccountID, &m.FileSha256, &m.Kind, &m.Mimetype, &m.FileLength, &m.S3Key, &m.State, &m.Attempts, &m.LastError, &m.DirectPath, &m.MediaKey, &m.EncSha256, &m.SourceChatID, &m.SourceWaID, &m.UpdatedAt); err != nil {
		t.Fatal(err)
	}
	if m.State != "pending" || m.Kind != int16(archivev1.Kind_KIND_IMAGE) || m.Mimetype != "image/jpeg" || m.FileLength != 500 ||
		m.DirectPath != "/v/A1" || string(m.MediaKey) != "\x09\x02" || string(m.EncSha256) != "\x09\x01" ||
		m.SourceWaID != "A1" || m.SourceChatID.Int64 != a.ID || m.AccountID != e.acct.ID {
		t.Errorf("media row: %+v", m)
	}
}

func TestStageFillsMissingDownloadFields(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	peer := types.NewJID("222", types.DefaultUserServer)
	chat := e.makeChat(peer, "A")

	bare := liveImage(peer, "X1", ts0, 3)
	bare.Media[0].DirectPath, bare.Media[0].MediaKey = "", nil
	if _, err := e.svc.StageMessages(ctx, chat.ID, []NormalizedMessage{bare}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.svc.StageMessages(ctx, chat.ID, []NormalizedMessage{liveImage(peer, "X2", ts1, 3)}); err != nil {
		t.Fatal(err)
	}
	var path string
	var key []byte
	if err := e.pool.QueryRow(ctx, "SELECT direct_path, media_key FROM app.media").Scan(&path, &key); err != nil {
		t.Fatal(err)
	}
	if path != "/v/X2" || len(key) == 0 {
		t.Errorf("download fields were not filled: %q %x", path, key)
	}
}

func TestStageMessagesUnknownChat(t *testing.T) {
	e := newEnv(t)
	if _, err := e.svc.StageMessages(e.ctx(), 424242, []NormalizedMessage{{WAID: "x"}}); err == nil {
		t.Fatal("expected error")
	}
}

// importFixture makes a chat with history for the import tests.
func (e *env) importFixture() (types.JID, *events.HistorySync) {
	e.t.Helper()
	peer := types.NewJID("222", types.DefaultUserServer)
	other := types.NewJID("333", types.DefaultUserServer)
	evt := historySync(waHistorySync.HistorySync_FULL, 1, 60,
		conv(peer.String(), nil,
			webText(peer, "H1", ts0, false, peer, "first"),
			webText(peer, "H2", ts1, true, peer, "second"),
			webImage(peer, "H3", ts2, 11),
			webImage(peer, "H4", ts2.Add(time.Minute), 11),
		),
		conv(other.String(), nil, webText(other, "O1", ts0, false, other, "not this chat")),
	)
	if err := e.svc.HandleHistorySync(e.ctx(), e.acct.ID, evt); err != nil {
		e.t.Fatal(err)
	}
	return peer, evt
}

func TestImportChatFromInbox(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	peer, _ := e.importFixture()
	chat := e.chat(peer.String())

	res, err := e.svc.ImportChatFromInbox(ctx, e.acct.ID, peer.String(), time.Time{}, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if res.Blobs != 1 || res.Messages != 4 || res.Inserted != 4 {
		t.Errorf("result: %+v", res)
	}
	if n := e.count("SELECT count(*) FROM app.messages WHERE chat_id = $1", chat.ID); n != 4 {
		t.Errorf("rows = %d", n)
	}
	if n := e.count("SELECT count(*) FROM app.messages m JOIN app.chats c ON c.id = m.chat_id WHERE c.jid <> $1", peer.String()); n != 0 {
		t.Errorf("messages of other chats were staged: %d", n)
	}
	if n := e.count("SELECT count(*) FROM app.media"); n != 1 {
		t.Errorf("media rows = %d, want 1 (both images are the same file)", n)
	}

	// From-me message gets the owner as sender.
	var sender string
	var fromMe bool
	if err := e.pool.QueryRow(ctx, "SELECT sender_jid, from_me FROM app.messages WHERE chat_id = $1 AND wa_id = 'H2'", chat.ID).Scan(&sender, &fromMe); err != nil {
		t.Fatal(err)
	}
	if !fromMe || sender != "111@s.whatsapp.net" {
		t.Errorf("own message: sender=%s fromMe=%v", sender, fromMe)
	}
	// The raw record keeps the web message.
	var raw []byte
	_ = e.pool.QueryRow(ctx, "SELECT raw FROM app.messages WHERE chat_id = $1 AND wa_id = 'H1'", chat.ID).Scan(&raw)
	var rec archivev1.ArchivedMessage
	if err := proto.Unmarshal(raw, &rec); err != nil || len(rec.GetWebMessageInfo()) == 0 || rec.GetText() != "first" {
		t.Errorf("raw record: %v %v", &rec, err)
	}
	// Push name of the sender went to participants.
	if _, err := e.q.GetParticipant(ctx, sqlcgen.GetParticipantParams{AccountID: e.acct.ID, Jid: "222@s.whatsapp.net"}); err != nil {
		t.Errorf("participant: %v", err)
	}

	// Run again: no new rows.
	res, err = e.svc.ImportChatFromInbox(ctx, e.acct.ID, peer.String(), time.Time{}, time.Time{})
	if err != nil || res.Inserted != 0 || res.Messages != 4 {
		t.Errorf("second run: %+v %v", res, err)
	}
	if n := e.count("SELECT count(*) FROM app.messages"); n != 4 {
		t.Errorf("rows after second run = %d", n)
	}
}

func TestImportChatFromInboxDateRange(t *testing.T) {
	e := newEnv(t)
	peer, _ := e.importFixture()
	// Only H2 (ts1) is in [ts0+1s, ts1+1s].
	res, err := e.svc.ImportChatFromInbox(e.ctx(), e.acct.ID, peer.String(), ts0.Add(time.Second), ts1.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if res.Messages != 1 || res.Inserted != 1 {
		t.Errorf("result: %+v", res)
	}
	// A range with no messages reads no blob.
	res, err = e.svc.ImportChatFromInbox(e.ctx(), e.acct.ID, peer.String(), ts2.Add(24*time.Hour), time.Time{})
	if err != nil || res.Blobs != 0 {
		t.Errorf("empty range: %+v %v", res, err)
	}
}

func TestImportChatFromInboxWithoutClient(t *testing.T) {
	// An unlinked account has no client. The import still works.
	e := newEnv(t)
	peer, _ := e.importFixture()
	delete(e.clients, e.acct.ID)
	res, err := e.svc.ImportChatFromInbox(e.ctx(), e.acct.ID, peer.String(), time.Time{}, time.Time{})
	if err != nil || res.Inserted != 4 {
		t.Fatalf("result: %+v %v", res, err)
	}
	var sender string
	if err := e.pool.QueryRow(e.ctx(), "SELECT sender_jid FROM app.messages WHERE wa_id = 'H2'").Scan(&sender); err != nil || sender != "111@s.whatsapp.net" {
		t.Errorf("own message sender = %q, %v", sender, err)
	}
}

func TestImportChatFromInboxByAltJIDAndSenderMapping(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	lid := types.NewJID("8888", types.HiddenUserServer)
	pn := types.NewJID("777", types.DefaultUserServer)
	grp := types.NewJID("55-66", types.GroupServer)

	evt := historySync(waHistorySync.HistorySync_FULL, 0, 100,
		conv(lid.String(), nil, webText(lid, "L1", ts0, false, lid, "hello from lid")),
		// In a group the sender is a LID that the store maps to a phone number.
		conv(grp.String(), nil, webText(grp, "G1", ts1, false, lid, "group msg")),
	)
	e.client.LIDs.Add(lid, pn)
	if err := e.svc.HandleHistorySync(ctx, e.acct.ID, evt); err != nil {
		t.Fatal(err)
	}
	// The chat is keyed by the phone JID. Import by the LID text works too.
	if _, err := e.q.GetChatByJID(ctx, sqlcgen.GetChatByJIDParams{AccountID: e.acct.ID, Jid: pn.String()}); err != nil {
		t.Fatal(err)
	}
	res, err := e.svc.ImportChatFromInbox(ctx, e.acct.ID, lid.String(), time.Time{}, time.Time{})
	if err != nil || res.Inserted != 1 {
		t.Fatalf("import by LID: %+v %v", res, err)
	}
	if _, err := e.svc.ImportChatFromInbox(ctx, e.acct.ID, grp.String(), time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}
	var sender string
	if err := e.pool.QueryRow(ctx, "SELECT sender_jid FROM app.messages WHERE wa_id = 'G1'").Scan(&sender); err != nil || sender != pn.String() {
		t.Errorf("group sender = %q (want %s), %v", sender, pn, err)
	}
	if _, err := e.svc.ImportChatFromInbox(ctx, e.acct.ID, "nobody@s.whatsapp.net", time.Time{}, time.Time{}); err == nil {
		t.Error("unknown chat must fail")
	}
}
