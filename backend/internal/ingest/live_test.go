package ingest

import (
	"slices"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/proto/waCommon"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/proto/waHistorySync"
	"go.mau.fi/whatsmeow/proto/waSyncAction"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
)

func liveEvent(chat, sender types.JID, id string, ts time.Time, push string, m *waE2E.Message) *events.Message {
	return &events.Message{
		Info: types.MessageInfo{
			MessageSource: types.MessageSource{Chat: chat, Sender: sender, IsGroup: chat.Server == types.GroupServer},
			ID:            id, Timestamp: ts, PushName: push,
		},
		RawMessage: m, Message: m,
	}
}

func TestLiveMessageUpdatesChatMetadataOnly(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	peer := types.NewJID("222", types.DefaultUserServer)

	// A message from an unknown person creates the chat. The push name names it.
	evt := liveEvent(peer, peer, "N1", ts0, "Mira", &waE2E.Message{Conversation: proto.String("hi")})
	if err := e.svc.HandleMessage(ctx, e.acct.ID, evt); err != nil {
		t.Fatal(err)
	}
	c := e.chat(peer.String())
	if c.Kind != "dm" || c.Name != "Mira" || c.NameRank != int16(rankPush) || !c.LastMsgAt.Time.Equal(ts0) {
		t.Errorf("new chat: %+v", c)
	}
	if p, err := e.q.GetParticipant(ctx, sqlcgen.GetParticipantParams{AccountID: e.acct.ID, Jid: peer.String()}); err != nil || p.PushName != "Mira" {
		t.Errorf("participant: %+v %v", p, err)
	}

	// A newer message moves last_msg_at. An older one does not move it back.
	_ = e.svc.HandleMessage(ctx, e.acct.ID, liveEvent(peer, peer, "N2", ts2, "Mira", &waE2E.Message{Conversation: proto.String("later")}))
	_ = e.svc.HandleMessage(ctx, e.acct.ID, liveEvent(peer, peer, "N0", ts1, "Mira", &waE2E.Message{Conversation: proto.String("older")}))
	if got := e.chat(peer.String()).LastMsgAt.Time; !got.Equal(ts2) {
		t.Errorf("last_msg_at = %v", got)
	}

	// Reactions, edits and deletes are not new messages.
	react := &waE2E.Message{ReactionMessage: &waE2E.ReactionMessage{Key: &waCommon.MessageKey{ID: proto.String("N1")}, Text: proto.String("👍")}}
	_ = e.svc.HandleMessage(ctx, e.acct.ID, liveEvent(peer, peer, "R1", ts2.Add(time.Hour), "Mira", react))
	if got := e.chat(peer.String()).LastMsgAt.Time; !got.Equal(ts2) {
		t.Errorf("reaction moved last_msg_at to %v", got)
	}

	// A better name is not replaced by a push name.
	if _, err := e.pool.Exec(ctx, "UPDATE app.chats SET name = 'Mira Contact', name_rank = 3"); err != nil {
		t.Fatal(err)
	}
	_ = e.svc.HandleMessage(ctx, e.acct.ID, liveEvent(peer, peer, "N3", ts2, "Other Push", &waE2E.Message{Conversation: proto.String("x")}))
	if got := e.chat(peer.String()).Name; got != "Mira Contact" {
		t.Errorf("name = %q", got)
	}

	// No content is stored in this phase.
	if n := e.count("SELECT count(*) FROM app.messages"); n != 0 {
		t.Errorf("live messages must not be staged yet, got %d rows", n)
	}
}

func TestLiveMessageIgnoredCases(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	// Status updates are not chats.
	status := liveEvent(types.StatusBroadcastJID, types.NewJID("222", types.DefaultUserServer), "S1", ts0, "x", &waE2E.Message{Conversation: proto.String("status")})
	if err := e.svc.HandleMessage(ctx, e.acct.ID, status); err != nil {
		t.Fatal(err)
	}
	// Protocol notices are not messages.
	peer := types.NewJID("222", types.DefaultUserServer)
	notice := liveEvent(peer, peer, "P1", ts0, "", &waE2E.Message{ProtocolMessage: &waE2E.ProtocolMessage{Type: waE2E.ProtocolMessage_HISTORY_SYNC_NOTIFICATION.Enum()}})
	if err := e.svc.HandleMessage(ctx, e.acct.ID, notice); err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT count(*) FROM app.chats"); n != 0 {
		t.Errorf("chats = %d", n)
	}
}

func TestLiveGroupMessageQueuesNamesRefreshOnce(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	grp := types.NewJID("77-88", types.GroupServer)
	sender := types.NewJID("222", types.DefaultUserServer)
	for _, id := range []string{"G1", "G2"} {
		if err := e.svc.HandleMessage(ctx, e.acct.ID, liveEvent(grp, sender, id, ts0, "Mira", &waE2E.Message{Conversation: proto.String("x")})); err != nil {
			t.Fatal(err)
		}
	}
	c := e.chat(grp.String())
	if c.Kind != "group" || c.Name != "" {
		t.Errorf("group: %+v", c)
	}
	if n := e.count("SELECT count(*) FROM app.tasks WHERE kind = $1", TaskRefreshChatNames); n != 1 {
		t.Errorf("refresh tasks = %d, want 1", n)
	}
	// The sender push name is saved, but a group is not named after it.
	if p, err := e.q.GetParticipant(ctx, sqlcgen.GetParticipantParams{AccountID: e.acct.ID, Jid: sender.String()}); err != nil || p.PushName != "Mira" {
		t.Errorf("participant: %+v %v", p, err)
	}
}

func TestLiveLIDChatUsesPhoneJID(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	lid := types.NewJID("4444", types.HiddenUserServer)
	pn := types.NewJID("555", types.DefaultUserServer)

	// The store does not know the mapping, but the event carries the phone JID.
	evt := liveEvent(lid, lid, "A1", ts0, "Zed", &waE2E.Message{Conversation: proto.String("x")})
	evt.Info.SenderAlt = pn
	if err := e.svc.HandleMessage(ctx, e.acct.ID, evt); err != nil {
		t.Fatal(err)
	}
	c := e.chat(pn.String())
	if c.AltJid != lid.String() {
		t.Errorf("chat: %+v", c)
	}
	// Next message without the hint finds the same chat through the store.
	e.client.LIDs.Add(lid, pn)
	if err := e.svc.HandleMessage(ctx, e.acct.ID, liveEvent(lid, lid, "A2", ts1, "Zed", &waE2E.Message{Conversation: proto.String("y")})); err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT count(*) FROM app.chats"); n != 1 {
		t.Errorf("chats = %d", n)
	}
}

func TestAppStateEvents(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	grp := types.NewJID("11-22", types.GroupServer)
	peer := types.NewJID("222", types.DefaultUserServer)

	// Archive and pin create the chat if it is not known yet.
	if err := e.svc.HandleArchive(ctx, e.acct.ID, &events.Archive{JID: grp, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(true)}}); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.HandlePin(ctx, e.acct.ID, &events.Pin{JID: grp, Action: &waSyncAction.PinAction{Pinned: proto.Bool(true)}}); err != nil {
		t.Fatal(err)
	}
	c := e.chat(grp.String())
	if c.Kind != "group" || !c.Archived || !c.Pinned {
		t.Errorf("after archive and pin: %+v", c)
	}
	_ = e.svc.HandleArchive(ctx, e.acct.ID, &events.Archive{JID: grp, Action: &waSyncAction.ArchiveChatAction{Archived: proto.Bool(false)}})
	_ = e.svc.HandlePin(ctx, e.acct.ID, &events.Pin{JID: grp, Action: &waSyncAction.PinAction{Pinned: proto.Bool(false)}})
	if c := e.chat(grp.String()); c.Archived || c.Pinned {
		t.Errorf("after undo: %+v", c)
	}

	// Mute: until a time, then forever, then unmuted.
	until := ts2.Unix()
	_ = e.svc.HandleMute(ctx, e.acct.ID, &events.Mute{JID: grp, Action: &waSyncAction.MuteAction{Muted: proto.Bool(true), MuteEndTimestamp: proto.Int64(until)}})
	if got := e.chat(grp.String()).MutedUntil; !got.Valid || got.Time.Unix() != until {
		t.Errorf("muted_until = %v", got)
	}
	_ = e.svc.HandleMute(ctx, e.acct.ID, &events.Mute{JID: grp, Action: &waSyncAction.MuteAction{Muted: proto.Bool(true), MuteEndTimestamp: proto.Int64(-1)}})
	if got := e.chat(grp.String()).MutedUntil; !got.Valid || got.Time.UTC().Year() != 9999 {
		t.Errorf("muted forever = %v", got)
	}
	_ = e.svc.HandleMute(ctx, e.acct.ID, &events.Mute{JID: grp, Action: &waSyncAction.MuteAction{Muted: proto.Bool(false)}})
	if got := e.chat(grp.String()).MutedUntil; got.Valid {
		t.Errorf("unmuted = %v", got)
	}

	// Push name, then contact name (better) for an existing direct chat.
	e.makeChat(peer, "")
	_ = e.svc.HandlePushName(ctx, e.acct.ID, &events.PushName{JID: peer, NewPushName: "Mira Push"})
	if got := e.chat(peer.String()).Name; got != "Mira Push" {
		t.Errorf("name after push name = %q", got)
	}
	_ = e.svc.HandleContact(ctx, e.acct.ID, &events.Contact{JID: peer, Action: &waSyncAction.ContactAction{FullName: proto.String("Mira Full"), FirstName: proto.String("Mira")}})
	if got := e.chat(peer.String()).Name; got != "Mira Full" {
		t.Errorf("name after contact = %q", got)
	}
	_ = e.svc.HandlePushName(ctx, e.acct.ID, &events.PushName{JID: peer, NewPushName: "Changed Push"})
	if got := e.chat(peer.String()).Name; got != "Mira Full" {
		t.Errorf("push name replaced the contact name: %q", got)
	}
	p, err := e.q.GetParticipant(ctx, sqlcgen.GetParticipantParams{AccountID: e.acct.ID, Jid: peer.String()})
	if err != nil || p.DisplayName != "Mira Full" || p.PushName != "Changed Push" {
		t.Errorf("participant: %+v %v", p, err)
	}
}

func TestConnectedQueuesFirstRefreshOnce(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	for range 3 {
		if err := e.svc.HandleConnected(ctx, e.acct.ID, &events.Connected{}); err != nil {
			t.Fatal(err)
		}
	}
	if n := e.count("SELECT count(*) FROM app.tasks WHERE kind = $1", TaskRefreshChatNames); n != 1 {
		t.Errorf("tasks = %d", n)
	}
	var runAt time.Time
	_ = e.pool.QueryRow(ctx, "SELECT run_at FROM app.tasks").Scan(&runAt)
	if time.Until(runAt) < 20*time.Second {
		t.Errorf("first refresh must wait for the app state sync, run_at in %v", time.Until(runAt))
	}
}

func TestRefreshChatNames(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	peer := types.NewJID("222", types.DefaultUserServer)
	pushOnly := types.NewJID("333", types.DefaultUserServer)
	grpKnown := types.NewJID("1-1", types.GroupServer)
	grpOld := types.NewJID("2-2", types.GroupServer)
	community := types.NewJID("3-3", types.GroupServer)
	grpGone := types.NewJID("4-4", types.GroupServer)

	for _, c := range []types.JID{peer, pushOnly, grpKnown, grpOld, community, grpGone} {
		e.makeChat(c, "")
	}
	e.client.Contacts.Set(peer, types.ContactInfo{FullName: "Mira Full", PushName: "mira"})
	e.client.Contacts.Set(pushOnly, types.ContactInfo{PushName: "Pushy"})
	e.client.Groups = []*types.GroupInfo{
		{JID: grpKnown, GroupName: types.GroupName{Name: "Family"}},
		{JID: community, GroupName: types.GroupName{Name: "Neighbours"}, GroupParent: types.GroupParent{IsParent: true}},
	}
	e.client.GroupInfos = map[types.JID]*types.GroupInfo{grpOld: {JID: grpOld, GroupName: types.GroupName{Name: "Old group"}}}

	if err := e.svc.RefreshChatNames(ctx, e.acct.ID); err != nil {
		t.Fatal(err)
	}
	want := map[types.JID]string{
		peer: "Mira Full", pushOnly: "Pushy", grpKnown: "Family", community: "Neighbours", grpOld: "Old group", grpGone: "",
	}
	for jid, name := range want {
		if got := e.chat(jid.String()).Name; got != name {
			t.Errorf("%s: name = %q, want %q", jid, got, name)
		}
	}
	if got := e.chat(community.String()).Kind; got != "community" {
		t.Errorf("community kind = %q", got)
	}
	// Group info is asked only for groups that are not in the joined list.
	calls := 0
	for _, c := range e.client.Calls() {
		if c == "GetGroupInfo" {
			calls++
		}
	}
	if calls != 2 { // grpOld and grpGone
		t.Errorf("GetGroupInfo calls = %d, want 2", calls)
	}
	// A contact name from the store is better than the history name.
	if p, err := e.q.GetParticipant(ctx, sqlcgen.GetParticipantParams{AccountID: e.acct.ID, Jid: peer.String()}); err != nil || p.DisplayName != "Mira Full" {
		t.Errorf("participant: %+v %v", p, err)
	}
}

func TestRefreshChatNamesWithoutClientIsPermanent(t *testing.T) {
	e := newEnv(t)
	delete(e.clients, e.acct.ID)
	if err := e.svc.RefreshChatNames(e.ctx(), e.acct.ID); err == nil {
		t.Fatal("expected error")
	}
}

func TestHistoryUsesContactNameOverConversationName(t *testing.T) {
	e := newEnv(t)
	peer := types.NewJID("222", types.DefaultUserServer)
	e.client.Contacts.Set(peer, types.ContactInfo{FullName: "Saved As"})
	evt := historySync(waHistorySync.HistorySync_RECENT, 0, 10, conv(peer.String(), func(c *waHistorySync.Conversation) { c.Name = proto.String("conv name") }))
	if err := e.svc.HandleHistorySync(e.ctx(), e.acct.ID, evt); err != nil {
		t.Fatal(err)
	}
	if got := e.chat(peer.String()).Name; got != "Saved As" {
		t.Errorf("name = %q", got)
	}
}

func TestOnAccountDelete(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	peer, _ := e.importFixture()
	if _, err := e.svc.ImportChatFromInbox(ctx, e.acct.ID, peer.String(), time.Time{}, time.Time{}); err != nil {
		t.Fatal(err)
	}

	// Keeping the data changes nothing.
	if err := e.svc.OnAccountDelete(ctx, e.acct.ID, false); err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT count(*) FROM app.chats"); n == 0 {
		t.Fatal("data was deleted")
	}
	if len(storagetest.Keys(t, e.store, e.prefix)) != 1 {
		t.Fatal("inbox object was deleted")
	}

	if err := e.svc.OnAccountDelete(ctx, e.acct.ID, true); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"chats", "messages", "media", "participants", "history_blobs", "history_blob_chats"} {
		if n := e.count("SELECT count(*) FROM app." + table); n != 0 {
			t.Errorf("%s has %d rows", table, n)
		}
	}
	if keys := storagetest.Keys(t, e.store, e.prefix); len(keys) != 0 {
		t.Errorf("inbox objects left: %v", keys)
	}
}

// Deleting an account with its data removes the media files and the profile
// pictures from S3, and keeps the objects of other accounts.
func TestOnAccountDeleteRemovesMediaAndAvatarObjects(t *testing.T) {
	e := newEnv(t)
	ctx := e.ctx()
	other := e.acct.ID + 1000

	put := func(key string) string {
		t.Helper()
		full := e.prefix + key
		if err := e.store.Put(ctx, full, []byte("data"), "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
		return full
	}
	mine := []string{put("media/a/1.jpg"), put("media/a/2.mp4"), put("avatars/a/1.jpg")}
	theirs := []string{put("media/b/1.jpg"), put("avatars/b/1.jpg")}

	insertMedia := func(account int64, sha byte, key string) {
		t.Helper()
		if _, err := e.pool.Exec(ctx, `INSERT INTO app.media (account_id, file_sha256, kind, s3_key, state)
			VALUES ($1, $2, 2, $3, 'stored')`, account, []byte{sha}, key); err != nil {
			t.Fatal(err)
		}
	}
	insertMedia(e.acct.ID, 1, mine[0])
	insertMedia(e.acct.ID, 2, mine[1])
	// A media row that was never downloaded has no object.
	if _, err := e.pool.Exec(ctx, `INSERT INTO app.media (account_id, file_sha256, kind) VALUES ($1, '\x03', 2)`, e.acct.ID); err != nil {
		t.Fatal(err)
	}
	insertMedia(other, 4, theirs[0])
	for _, a := range []struct {
		account int64
		key     string
	}{{e.acct.ID, mine[2]}, {other, theirs[1]}} {
		if err := e.q.InsertAvatar(ctx, sqlcgen.InsertAvatarParams{AccountID: a.account, Jid: "x@s.whatsapp.net", PictureID: "p", S3Key: a.key}); err != nil {
			t.Fatal(err)
		}
	}

	if err := e.svc.OnAccountDelete(ctx, e.acct.ID, true); err != nil {
		t.Fatal(err)
	}
	left := storagetest.Keys(t, e.store, e.prefix)
	slices.Sort(left)
	want := slices.Clone(theirs)
	slices.Sort(want)
	if !slices.Equal(left, want) {
		t.Errorf("objects left = %v, want only the other account's %v", left, want)
	}
	if n := e.count("SELECT count(*) FROM app.media WHERE account_id = $1", e.acct.ID); n != 0 {
		t.Errorf("%d media rows left", n)
	}
	if n := e.count("SELECT count(*) FROM app.avatars WHERE account_id = $1", e.acct.ID); n != 0 {
		t.Errorf("%d avatar rows left", n)
	}
	if n := e.count("SELECT count(*) FROM app.media WHERE account_id = $1", other); n != 1 {
		t.Errorf("other account has %d media rows, want 1", n)
	}
}
