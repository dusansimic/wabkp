package wa_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/types/events"

	"github.com/dusansimic/wabkp/backend/internal/wa"
)

func startedEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t, true)
	if err := e.m.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	return e
}

func next(t *testing.T, p *wa.Pairing) wa.PairingEvent {
	t.Helper()
	select {
	case ev, ok := <-p.Events():
		if !ok {
			t.Fatal("event channel closed")
		}
		return ev
	case <-time.After(3 * time.Second):
		t.Fatal("timeout waiting for a pairing event")
		return nil
	}
}

func waitClosed(t *testing.T, p *wa.Pairing) {
	t.Helper()
	select {
	case _, ok := <-p.Events():
		if ok {
			t.Fatal("unexpected extra event")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("event channel was not closed")
	}
}

func TestPairingOnlyOneAtATime(t *testing.T) {
	e := startedEnv(t)
	ctx := context.Background()

	p, err := e.m.StartPairing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.StartPairing(ctx); !errors.Is(err, wa.ErrPairingInProgress) {
		t.Fatalf("second pairing: %v", err)
	}
	p.Cancel()
	p2, err := e.m.StartPairing(ctx)
	if err != nil {
		t.Fatalf("pairing after cancel: %v", err)
	}
	p2.Cancel()
}

func TestPairingCancelCleansUp(t *testing.T) {
	e := startedEnv(t)
	p, err := e.m.StartPairing(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fake := e.factory.Clients()[0]
	fake.QR <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "qr-1", Timeout: 60 * time.Second}
	if ev, ok := next(t, p).(wa.QRCodeEvent); !ok || ev.Code != "qr-1" || ev.ExpiresIn != 60*time.Second {
		t.Fatalf("first event: %+v", ev)
	}

	p.Cancel()

	waitClosed(t, p)
	if fake.HandlerCount() != 0 || fake.IsConnected() {
		t.Error("client was not cleaned up")
	}
	if !fake.Called("Disconnect") {
		t.Error("client was not disconnected")
	}
	// Never paired, so nothing was stored and nothing needs deleting.
	if got := e.devices.Container.DeletedJIDs(); len(got) != 0 {
		t.Errorf("deleted devices: %v", got)
	}
	if _, ok := e.m.Client(1); ok {
		t.Error("client registered")
	}
}

func TestPairingStreamContextCancel(t *testing.T) {
	e := startedEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	p, err := e.m.StartPairing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	waitClosed(t, p)
	if !e.factory.Clients()[0].Called("Disconnect") {
		t.Error("client was not disconnected")
	}
	// The slot is free again.
	p2, err := e.m.StartPairing(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p2.Cancel()
}

func TestPairingSuccess(t *testing.T) {
	e := startedEnv(t)
	p, err := e.m.StartPairing(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fake := e.factory.Clients()[0]
	fake.QR <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "qr-1", Timeout: time.Minute}
	next(t, p)

	// What whatsmeow does after the scan: the device gets its JID, then the
	// PairSuccess event goes to all handlers, then the QR channel ends.
	id := jid("555", 7)
	fake.Dev.ID = &id
	fake.SetPushName("Dusan")
	fake.Emit(&events.PairSuccess{ID: id, LID: types.JID{User: "999", Server: types.HiddenUserServer}})
	fake.QR <- whatsmeow.QRChannelSuccess

	paired, ok := next(t, p).(wa.PairedEvent)
	if !ok {
		t.Fatalf("want PairedEvent")
	}
	if paired.Account.JID != id.String() || paired.Account.Status != wa.StatusPairing || paired.Account.PushName != "Dusan" {
		t.Errorf("account: %+v", paired.Account)
	}
	waitClosed(t, p)

	// The client stays and is managed.
	if _, ok := e.m.Client(paired.Account.ID); !ok {
		t.Fatal("paired client is not registered")
	}
	if fake.Called("Disconnect") {
		t.Error("paired client was disconnected")
	}
	if got := e.devices.Container.DeletedJIDs(); len(got) != 0 {
		t.Errorf("device deleted: %v", got)
	}
	// Later events are mapped to the account status.
	fake.Emit(&events.Connected{})
	if got := status(t, e, paired.Account.ID).Status; got != wa.StatusConnected {
		t.Errorf("status = %q", got)
	}
	// The pairing slot is free.
	p2, err := e.m.StartPairing(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	p2.Cancel()
}

func TestPairingEndEvents(t *testing.T) {
	tests := []struct {
		name  string
		item  whatsmeow.QRChannelItem
		check func(wa.PairingEvent) bool
	}{
		{"timeout", whatsmeow.QRChannelTimeout, func(ev wa.PairingEvent) bool { _, ok := ev.(wa.ExpiredEvent); return ok }},
		{"passkey request", whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventPasskeyRequest}, func(ev wa.PairingEvent) bool {
			u, ok := ev.(wa.UnsupportedEvent)
			return ok && u.Reason != ""
		}},
		{"error", whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventError, Error: errors.New("bad")}, func(ev wa.PairingEvent) bool {
			x, ok := ev.(wa.ErrorEvent)
			return ok && x.Message == "bad"
		}},
		{"client outdated", whatsmeow.QRChannelClientOutdated, func(ev wa.PairingEvent) bool { _, ok := ev.(wa.ErrorEvent); return ok }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			e := startedEnv(t)
			p, err := e.m.StartPairing(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			fake := e.factory.Clients()[0]
			fake.QR <- tt.item
			if ev := next(t, p); !tt.check(ev) {
				t.Fatalf("unexpected event %#v", ev)
			}
			waitClosed(t, p)
			if !fake.Called("Disconnect") || fake.HandlerCount() != 0 {
				t.Error("client was not cleaned up")
			}
			p2, err := e.m.StartPairing(context.Background())
			if err != nil {
				t.Fatalf("slot not free: %v", err)
			}
			p2.Cancel()
		})
	}
}

func TestPairedButNotSavedDeletesDevice(t *testing.T) {
	e := startedEnv(t)
	e.accounts.FailInsert = errors.New("db down")
	p, err := e.m.StartPairing(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	fake := e.factory.Clients()[0]
	id := jid("555", 7)
	fake.Dev.ID = &id
	fake.Emit(&events.PairSuccess{ID: id})
	fake.QR <- whatsmeow.QRChannelSuccess

	if _, ok := next(t, p).(wa.ErrorEvent); !ok {
		t.Fatal("want ErrorEvent")
	}
	waitClosed(t, p)
	if got := e.devices.Container.DeletedJIDs(); len(got) != 1 || got[0] != id {
		t.Errorf("deleted devices: %v", got)
	}
}

func TestRequestPairCode(t *testing.T) {
	e := startedEnv(t)
	ctx := context.Background()
	p, err := e.m.StartPairing(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer p.Cancel()
	fake := e.factory.Clients()[0]

	if _, err := e.m.RequestPairCode(ctx, "nope", "+49 1234 5678"); !errors.Is(err, wa.ErrPairingNotFound) {
		t.Errorf("unknown pairing: %v", err)
	}

	// The call waits for the first QR code (connection ready).
	type res struct {
		code string
		err  error
	}
	ch := make(chan res, 1)
	go func() {
		code, err := e.m.RequestPairCode(ctx, p.ID, "+49 1234 5678")
		ch <- res{code, err}
	}()
	select {
	case <-ch:
		t.Fatal("RequestPairCode returned before the connection was ready")
	case <-time.After(50 * time.Millisecond):
	}
	fake.QR <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "qr-1", Timeout: time.Minute}

	r := <-ch
	if r.err != nil || r.code != "ABCD-EFGH" {
		t.Fatalf("code = %q err = %v", r.code, r.err)
	}
	// The stream gets the QR code and the pair code.
	if _, ok := next(t, p).(wa.QRCodeEvent); !ok {
		t.Fatal("want QRCodeEvent")
	}
	if pc, ok := next(t, p).(wa.PairCodeEvent); !ok || pc.Code != "ABCD-EFGH" {
		t.Fatalf("want PairCodeEvent")
	}

	fake.PairPhoneFn = func(string) (string, error) { return "", wa.ErrInvalidPhone }
	if _, err := e.m.RequestPairCode(ctx, p.ID, "1"); !errors.Is(err, wa.ErrInvalidPhone) {
		t.Errorf("invalid phone: %v", err)
	}
}
