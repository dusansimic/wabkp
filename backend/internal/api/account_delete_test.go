package api_test

import (
	"context"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/internal/api"
	"github.com/dusansimic/wabkp/backend/internal/archive"
	"github.com/dusansimic/wabkp/backend/internal/archive/archivetest"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/ingest"
	"github.com/dusansimic/wabkp/backend/internal/queue"
	"github.com/dusansimic/wabkp/backend/internal/storage/storagetest"
	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

type noClients struct{}

func (noClients) Client(int64) (wa.Client, bool) { return nil, false }

// seedAccountData fills every store that holds data of one account: chat,
// participants, staged and sealed messages, a dictionary, media (row and
// object), a profile picture, an inbox blob and a backup job. It returns the
// S3 keys of the account.
func seedAccountData(t *testing.T, pool *pgxpool.Pool, arch *archive.Service, put func(string) string, account int64, seed uint64) []string {
	t.Helper()
	ctx := context.Background()
	q := sqlcgen.New(pool)

	chat, err := q.UpsertChat(ctx, sqlcgen.UpsertChatParams{AccountID: account, Jid: "1@s.whatsapp.net", Kind: "dm", Name: "Ann", NameRank: 2})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO app.participants (account_id, jid, push_name) VALUES ($1, 'p@s.whatsapp.net', 'P')`, account); err != nil {
		t.Fatal(err)
	}

	msgs := archivetest.Messages(archivetest.Options{Messages: 60, Seed: seed, Start: time.Now().Add(-72 * time.Hour)})
	rows := make([][]any, len(msgs))
	for i, m := range msgs {
		raw, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		rows[i] = []any{chat.ID, m.WaId, time.UnixMilli(m.TsMs).UTC(), m.SenderJid, m.FromMe, int16(m.Kind), m.TargetWaId, nil, raw}
	}
	if _, err := pool.CopyFrom(ctx, pgx.Identifier{"app", "messages"},
		[]string{"chat_id", "wa_id", "ts", "sender_jid", "from_me", "kind", "target_wa_id", "media_id", "raw"}, pgx.CopyFromRows(rows)); err != nil {
		t.Fatal(err)
	}
	// Seal the old messages into a segment (object plus rows). Then stage a few new ones.
	if _, err := arch.SealChatNow(ctx, chat.ID); err != nil {
		t.Fatal(err)
	}

	mediaKey := put("media/" + string(rune('a'+seed)) + "/1.jpg")
	if _, err := pool.Exec(ctx, `INSERT INTO app.media (account_id, file_sha256, kind, s3_key, state)
		VALUES ($1, $2, 2, $3, 'stored')`, account, []byte{byte(seed)}, mediaKey); err != nil {
		t.Fatal(err)
	}
	avatarKey := put("avatars/" + string(rune('a'+seed)) + "/1.jpg")
	if err := q.InsertAvatar(ctx, sqlcgen.InsertAvatarParams{AccountID: account, Jid: "1@s.whatsapp.net", PictureID: "p", S3Key: avatarKey}); err != nil {
		t.Fatal(err)
	}
	blobKey := put("history/" + string(rune('a'+seed)) + "/1.bin")
	if err := q.InsertHistoryBlob(ctx, sqlcgen.InsertHistoryBlobParams{
		ID: int64(seed), AccountID: account, S3Key: blobKey, RawBytes: 1, StoredBytes: 1, ContentSha256: []byte{byte(seed)},
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO app.backup_jobs (chat_id, mode) VALUES ($1, 'snapshot')`, chat.ID); err != nil {
		t.Fatal(err)
	}
	return []string{mediaKey, avatarKey, blobKey}
}

func countRows(t *testing.T, pool *pgxpool.Pool, query string, args ...any) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// TestDeleteAccountRemovesAllDataOfThatAccountOnly runs the real delete hooks
// in the order of cmd/wabkp (archive first, then ingest) and checks the
// database and the object storage. The other account must stay complete.
func TestDeleteAccountRemovesAllDataOfThatAccountOnly(t *testing.T) {
	pool := dbtest.Pool(t)
	store, prefix := storagetest.Store(t)
	ctx := context.Background()

	arch, err := archive.New(archive.Options{Pool: pool, Objects: store, KeyPrefix: prefix})
	if err != nil {
		t.Fatal(err)
	}
	ing, err := ingest.New(ingest.Options{
		Pool: pool, Objects: store, Clients: noClients{}, Queue: queue.New(pool, queue.Options{}),
		KeyPrefix: prefix, GroupInfoDelay: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(ing.Close)

	accounts := watest.NewAccounts()
	mgr := wa.NewManager(wa.Options{
		Log: slog.New(slog.DiscardHandler), Accounts: accounts, Devices: watest.NewDevices(),
		NewClient: (&watest.Factory{}).New, Guard: watest.Guard(true),
	})
	if err := mgr.Start(ctx); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	mgr.OnDelete(arch.OnAccountDelete)
	mgr.OnDelete(ing.OnAccountDelete)

	victim := accounts.Put("111:1@s.whatsapp.net", wa.StatusDisconnected)
	keeper := accounts.Put("222:1@s.whatsapp.net", wa.StatusDisconnected)

	put := func(key string) string {
		t.Helper()
		full := prefix + key
		if err := store.Put(ctx, full, []byte("data"), "application/octet-stream"); err != nil {
			t.Fatal(err)
		}
		return full
	}
	victimKeys := seedAccountData(t, pool, arch, put, victim.ID, 1)
	keeperKeys := seedAccountData(t, pool, arch, put, keeper.ID, 2)
	allBefore := storagetest.Keys(t, store, prefix)
	if len(allBefore) != 8 { // 3 plain objects and 1 segment for each account
		t.Fatalf("seeded %d objects: %v", len(allBefore), allBefore)
	}

	svc := api.AccountService{Manager: mgr, Accounts: accounts, Log: slog.New(slog.DiscardHandler)}

	// Without delete_data the account row goes, the archive stays.
	if _, err := svc.DeleteAccount(ctx, &wabkpv1.DeleteAccountRequest{Id: keeper.ID, DeleteData: false}); err != nil {
		t.Fatal(err)
	}
	if got := storagetest.Keys(t, store, prefix); len(got) != 8 {
		t.Fatalf("delete without data removed objects: %v", got)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM app.chats WHERE account_id = $1`, keeper.ID); n != 1 {
		t.Fatalf("delete without data removed %d chats", 1-n)
	}

	if _, err := svc.DeleteAccount(ctx, &wabkpv1.DeleteAccountRequest{Id: victim.ID, DeleteData: true}); err != nil {
		t.Fatal(err)
	}

	for _, table := range []string{"chats", "participants", "media", "avatars", "history_blobs", "zstd_dicts"} {
		if n := countRows(t, pool, `SELECT count(*) FROM app.`+table+` WHERE account_id = $1`, victim.ID); n != 0 {
			t.Errorf("%s: %d rows left for the deleted account", table, n)
		}
	}
	// Tables without an account column: check through the chats.
	if n := countRows(t, pool, `SELECT count(*) FROM app.segments s LEFT JOIN app.chats c ON c.id = s.chat_id WHERE c.id IS NULL`); n != 0 {
		t.Errorf("%d orphan segments", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM app.messages m LEFT JOIN app.chats c ON c.id = m.chat_id WHERE c.id IS NULL`); n != 0 {
		t.Errorf("%d orphan messages", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM app.backup_jobs j LEFT JOIN app.chats c ON c.id = j.chat_id WHERE c.id IS NULL`); n != 0 {
		t.Errorf("%d orphan jobs", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM app.history_blob_chats b LEFT JOIN app.history_blobs h ON h.id = b.blob_id WHERE h.id IS NULL`); n != 0 {
		t.Errorf("%d orphan blob chats", n)
	}

	left := storagetest.Keys(t, store, prefix)
	for _, k := range left {
		if strings.Contains(k, "/archive/"+strconv.FormatInt(victim.ID, 10)+"/") || slices.Contains(victimKeys, k) {
			t.Errorf("object of the deleted account is left: %s", k)
		}
	}
	// The other account keeps its three plain objects and its segment.
	if len(left) != 4 {
		t.Errorf("objects left = %v, want the 4 of the other account", left)
	}
	for _, k := range keeperKeys {
		if !slices.Contains(left, k) {
			t.Errorf("object of the other account is gone: %s", k)
		}
	}
	// Account B (kept in the database, only its WhatsApp row is gone) is complete.
	if n := countRows(t, pool, `SELECT count(*) FROM app.segments s JOIN app.chats c ON c.id = s.chat_id WHERE c.account_id = $1`, keeper.ID); n != 1 {
		t.Errorf("other account has %d segments, want 1", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM app.chats WHERE account_id = $1`, keeper.ID); n != 1 {
		t.Errorf("other account has %d chats, want 1", n)
	}
	if n := countRows(t, pool, `SELECT count(*) FROM app.backup_jobs`); n != 1 {
		t.Errorf("%d jobs left, want 1", n)
	}
}
