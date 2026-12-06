package wa_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

type env struct {
	m        *wa.Manager
	accounts *watest.Accounts
	devices  *watest.Devices
	factory  *watest.Factory
}

func newEnv(t *testing.T, guard bool) *env {
	t.Helper()
	e := &env{accounts: watest.NewAccounts(), devices: watest.NewDevices(), factory: &watest.Factory{}}
	e.m = wa.NewManager(wa.Options{
		Log:       slog.New(slog.DiscardHandler),
		Accounts:  e.accounts,
		Devices:   e.devices,
		NewClient: e.factory.New,
		Guard:     watest.Guard(guard),
	})
	t.Cleanup(e.m.Close)
	return e
}

func jid(user string, device uint16) types.JID {
	return types.JID{User: user, Device: device, Server: types.DefaultUserServer}
}

// eventually polls until cond is true.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timeout waiting for %s", what)
}

func status(t *testing.T, e *env, id int64) wa.Account {
	t.Helper()
	a, err := e.accounts.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func TestStartNeedsLock(t *testing.T) {
	e := newEnv(t, false)
	e.devices.Add(jid("111", 1))
	e.accounts.Put(jid("111", 1).String(), wa.StatusConnected)

	err := e.m.Start(context.Background())
	if !errors.Is(err, wa.ErrLockNotHeld) {
		t.Fatalf("err = %v, want ErrLockNotHeld", err)
	}
	if n := len(e.factory.Clients()); n != 0 {
		t.Errorf("%d clients were created without the lock", n)
	}
	if _, err := e.m.StartPairing(context.Background()); !errors.Is(err, wa.ErrNotStarted) {
		t.Errorf("StartPairing err = %v, want ErrNotStarted", err)
	}
}

func TestStartConnectsActiveAccounts(t *testing.T) {
	e := newEnv(t, true)
	ctx := context.Background()
	e.devices.Add(jid("111", 1))
	e.devices.Add(jid("222", 1)) // device without account
	linked := e.accounts.Put(jid("111", 1).String(), wa.StatusConnected)
	unlinked := e.accounts.Put(jid("333", 1).String(), wa.StatusUnlinked)
	missing := e.accounts.Put(jid("444", 1).String(), wa.StatusDisconnected) // no device keys

	if err := e.m.Start(ctx); err != nil {
		t.Fatal(err)
	}

	if n := len(e.factory.Clients()); n != 1 {
		t.Fatalf("clients = %d, want 1", n)
	}
	cli, ok := e.m.Client(linked.ID)
	if !ok || !cli.IsConnected() {
		t.Fatal("linked account is not connected")
	}
	if _, ok := e.m.Client(unlinked.ID); ok {
		t.Error("unlinked account has a client")
	}
	if got := status(t, e, missing.ID).Status; got != wa.StatusUnlinked {
		t.Errorf("account without keys: status = %q, want unlinked", got)
	}
	// The stale "connected" value is replaced until the Connected event arrives.
	if got := status(t, e, linked.ID).Status; got != wa.StatusDisconnected {
		t.Errorf("status after start = %q, want disconnected", got)
	}

	fake := e.factory.Clients()[0]
	fake.SetPushName("Dusan")
	fake.Emit(&events.Connected{})
	got := status(t, e, linked.ID)
	if got.Status != wa.StatusConnected || got.PushName != "Dusan" || got.LastConnectedAt == nil {
		t.Errorf("after Connected: %+v", got)
	}
}

func TestStartConnectErrorShowsInStatus(t *testing.T) {
	e := newEnv(t, true)
	e.factory.Hook = func(c *watest.FakeClient) { c.ConnectErr = errors.New("no network") }
	e.devices.Add(jid("111", 1))
	acct := e.accounts.Put(jid("111", 1).String(), wa.StatusConnected)

	if err := e.m.Start(context.Background()); err != nil {
		t.Fatalf("Start must not fail on a connect error: %v", err)
	}
	got := status(t, e, acct.ID)
	if got.Status != wa.StatusDisconnected || got.StatusDetail != "connect failed: no network" {
		t.Errorf("status = %q %q", got.Status, got.StatusDetail)
	}
}

func startOne(t *testing.T) (*env, wa.Account, *watest.FakeClient) {
	t.Helper()
	e := newEnv(t, true)
	e.devices.Add(jid("111", 1))
	acct := e.accounts.Put(jid("111", 1).String(), wa.StatusConnected)
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e, acct, e.factory.Clients()[0]
}

func TestConnectionEventsUpdateStatus(t *testing.T) {
	e, acct, fake := startOne(t)

	fake.Emit(&events.Disconnected{})
	if got := status(t, e, acct.ID).Status; got != wa.StatusDisconnected {
		t.Errorf("after Disconnected: %q", got)
	}
	fake.Emit(&events.ClientOutdated{})
	if got := status(t, e, acct.ID); got.StatusDetail != wa.DetailClientOutdated {
		t.Errorf("after ClientOutdated: detail %q", got.StatusDetail)
	}
	fake.Emit(&events.TemporaryBan{Code: events.TempBanBlockedByUsers, Expire: time.Hour})
	got := status(t, e, acct.ID)
	if got.Status != wa.StatusBanned || got.BannedUntil == nil || time.Until(*got.BannedUntil) < 50*time.Minute {
		t.Errorf("after ban: %+v", got)
	}
	fake.Emit(&events.PushNameSetting{})
}

func TestLoggedOutKeepsAccountAndDropsClient(t *testing.T) {
	e, acct, fake := startOne(t)

	fake.Emit(&events.LoggedOut{})

	if got := status(t, e, acct.ID).Status; got != wa.StatusUnlinked {
		t.Errorf("status = %q, want unlinked", got)
	}
	eventually(t, "client removed", func() bool { _, ok := e.m.Client(acct.ID); return !ok })
	eventually(t, "handler removed", func() bool { return fake.HandlerCount() == 0 })
	if !fake.Called("Disconnect") {
		t.Error("client was not disconnected")
	}
}

func TestRouterGetsEventsAndErrorFailsAck(t *testing.T) {
	e, acct, fake := startOne(t)

	var gotID int64
	var fail error
	wa.Subscribe(e.m.Router(), func(_ context.Context, id int64, _ *events.Message) error {
		gotID = id
		return fail
	})

	if !fake.Emit(&events.Message{}) {
		t.Fatal("handler reported failure")
	}
	if gotID != acct.ID {
		t.Errorf("subscriber got account %d, want %d", gotID, acct.ID)
	}
	fail = errors.New("db down")
	if fake.Emit(&events.Message{}) {
		t.Error("handler must return false when a subscriber fails")
	}
}

func TestReconnect(t *testing.T) {
	e, acct, fake := startOne(t)
	fake.Disconnect()

	got, err := e.m.Reconnect(context.Background(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != acct.ID || !fake.IsConnected() {
		t.Errorf("not reconnected: %+v", got)
	}
	if _, err := e.m.Reconnect(context.Background(), 999); !errors.Is(err, wa.ErrAccountNotFound) {
		t.Errorf("unknown account: %v", err)
	}
	e.accounts.Put("x", wa.StatusUnlinked)
	if _, err := e.m.Reconnect(context.Background(), 2); !errors.Is(err, wa.ErrNotLinked) {
		t.Errorf("unlinked account: %v", err)
	}
}

func TestUnlink(t *testing.T) {
	e, acct, fake := startOne(t)

	got, err := e.m.Unlink(context.Background(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != wa.StatusUnlinked {
		t.Errorf("status = %q", got.Status)
	}
	if !fake.Called("Logout") {
		t.Error("Logout was not called")
	}
	if _, ok := e.m.Client(acct.ID); ok {
		t.Error("client still registered")
	}
	// Row stays.
	if _, err := e.accounts.Get(context.Background(), acct.ID); err != nil {
		t.Errorf("row is gone: %v", err)
	}
	if _, err := e.m.Unlink(context.Background(), acct.ID); !errors.Is(err, wa.ErrNotLinked) {
		t.Errorf("second unlink: %v", err)
	}
}

func TestUnlinkFailureKeepsClient(t *testing.T) {
	e, acct, fake := startOne(t)
	fake.LogoutErr = errors.New("not connected")

	_, err := e.m.Unlink(context.Background(), acct.ID)
	if !errors.Is(err, wa.ErrUnlinkFailed) {
		t.Fatalf("err = %v", err)
	}
	if _, ok := e.m.Client(acct.ID); !ok {
		t.Error("client was dropped after a failed unlink")
	}
	// Events are processed again.
	fake.Emit(&events.Connected{})
	if got := status(t, e, acct.ID).Status; got != wa.StatusConnected {
		t.Errorf("status = %q", got)
	}
}

func TestDelete(t *testing.T) {
	e, acct, fake := startOne(t)
	fake.Emit(&events.Connected{})

	var hookID int64
	var hookData bool
	e.m.OnDelete(func(_ context.Context, id int64, deleteData bool) error {
		hookID, hookData = id, deleteData
		return nil
	})

	if err := e.m.Delete(context.Background(), acct.ID, true); err != nil {
		t.Fatal(err)
	}
	if hookID != acct.ID || !hookData {
		t.Errorf("hook got id=%d deleteData=%v", hookID, hookData)
	}
	if !fake.Called("Logout") {
		t.Error("device was not removed from the phone")
	}
	if _, err := e.accounts.Get(context.Background(), acct.ID); !errors.Is(err, wa.ErrAccountNotFound) {
		t.Errorf("row still exists: %v", err)
	}
	if _, ok := e.m.Client(acct.ID); ok {
		t.Error("client still registered")
	}
	if err := e.m.Delete(context.Background(), acct.ID, false); !errors.Is(err, wa.ErrAccountNotFound) {
		t.Errorf("second delete: %v", err)
	}
}

func TestDeleteHookErrorAborts(t *testing.T) {
	e, acct, fake := startOne(t)
	e.m.OnDelete(func(context.Context, int64, bool) error { return errors.New("storage down") })

	if err := e.m.Delete(context.Background(), acct.ID, true); err == nil {
		t.Fatal("want error")
	}
	if _, err := e.accounts.Get(context.Background(), acct.ID); err != nil {
		t.Errorf("row was deleted: %v", err)
	}
	if _, ok := e.m.Client(acct.ID); !ok {
		t.Error("client was dropped")
	}
	if fake.Called("Logout") {
		t.Error("device was removed although a hook failed")
	}
}

func TestDeleteUnlinkedAccountWithoutClient(t *testing.T) {
	e := newEnv(t, true)
	acct := e.accounts.Put("x", wa.StatusUnlinked)
	if err := e.m.Delete(context.Background(), acct.ID, false); err != nil {
		t.Fatal(err)
	}
}

func TestCloseDisconnectsAll(t *testing.T) {
	e, _, fake := startOne(t)
	e.m.Close()
	if fake.IsConnected() || fake.HandlerCount() != 0 {
		t.Error("client still connected or has handlers after Close")
	}
}
