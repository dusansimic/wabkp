package api_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"go.mau.fi/whatsmeow"

	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/api"
	"github.com/dusansimic/wabkp/backend/internal/auth"
	"github.com/dusansimic/wabkp/backend/internal/dbtest"
	"github.com/dusansimic/wabkp/backend/internal/wa"
	"github.com/dusansimic/wabkp/backend/internal/wa/watest"
)

type accountEnv struct {
	client   wabkpv1connect.AccountServiceClient
	raw      wabkpv1connect.AccountServiceClient // without cookie
	accounts *watest.Accounts
	factory  *watest.Factory
	manager  *wa.Manager
}

type cookieTransport struct{ cookie string }

func (c cookieTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	if c.cookie != "" {
		r.Header.Set("Cookie", auth.CookieName+"="+c.cookie)
	}
	return http.DefaultTransport.RoundTrip(r)
}

func newAccountEnv(t *testing.T) *accountEnv {
	t.Helper()
	pool := dbtest.Pool(t)
	svc, err := auth.New(pool, auth.Options{SessionTTL: time.Hour, IdleTTL: time.Hour, CookieSecure: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPassword(context.Background(), "owner", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	e := &accountEnv{accounts: watest.NewAccounts(), factory: &watest.Factory{}}
	e.manager = wa.NewManager(wa.Options{
		Log: slog.New(slog.DiscardHandler), Accounts: e.accounts, Devices: watest.NewDevices(),
		NewClient: e.factory.New, Guard: watest.Guard(true),
	})
	if err := e.manager.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.manager.Close)

	rpc := connect.NewServer(svc.Interceptor())
	wabkpv1connect.RegisterAccountServiceHandler(rpc, api.AccountService{
		Manager: e.manager, Accounts: e.accounts, Log: slog.New(slog.DiscardHandler),
	})
	wabkpv1connect.RegisterAuthServiceHandler(rpc, api.AuthService{Auth: svc})
	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	cookie := login(t, srv)
	mk := func(cookie string) wabkpv1connect.AccountServiceClient {
		hc := &http.Client{Transport: cookieTransport{cookie}}
		return wabkpv1connect.NewAccountServiceClient(connect.NewClient(connecthttp.NewTransport(hc, srv.URL)))
	}
	e.client, e.raw = mk(cookie), mk("")
	return e
}

func code(err error) connect.Code {
	var ce *connect.Error
	if errors.As(err, &ce) {
		return ce.Code()
	}
	return connect.CodeUnknown
}

func TestAccountsNeedSession(t *testing.T) {
	e := newAccountEnv(t)
	ctx := context.Background()
	if _, err := e.raw.ListAccounts(ctx, &wabkpv1.ListAccountsRequest{}); code(err) != connect.CodeUnauthenticated {
		t.Errorf("ListAccounts: %v", err)
	}
	stream, err := e.raw.StartPairing(ctx, &wabkpv1.StartPairingRequest{})
	if err == nil {
		_, err = stream.Receive()
	}
	if code(err) != connect.CodeUnauthenticated {
		t.Errorf("StartPairing: %v", err)
	}
}

func TestListGetAccounts(t *testing.T) {
	e := newAccountEnv(t)
	ctx := context.Background()
	a := e.accounts.Put("111:1@s.whatsapp.net", wa.StatusUnlinked)

	list, err := e.client.ListAccounts(ctx, &wabkpv1.ListAccountsRequest{})
	if err != nil || len(list.GetAccounts()) != 1 {
		t.Fatalf("list: %v %v", list, err)
	}
	got := list.GetAccounts()[0]
	if got.GetId() != a.ID || got.GetStatus() != wabkpv1.AccountStatus_ACCOUNT_STATUS_UNLINKED {
		t.Errorf("account: %v", got)
	}
	if _, err := e.client.GetAccount(ctx, &wabkpv1.GetAccountRequest{Id: 99}); code(err) != connect.CodeNotFound {
		t.Errorf("GetAccount unknown: %v", err)
	}
	// Unlinked accounts cannot reconnect or unlink.
	if _, err := e.client.Reconnect(ctx, &wabkpv1.ReconnectRequest{Id: a.ID}); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("Reconnect unlinked: %v", err)
	}
	if _, err := e.client.Unlink(ctx, &wabkpv1.UnlinkRequest{Id: a.ID}); code(err) != connect.CodeFailedPrecondition {
		t.Errorf("Unlink unlinked: %v", err)
	}
	if _, err := e.client.DeleteAccount(ctx, &wabkpv1.DeleteAccountRequest{Id: a.ID}); err != nil {
		t.Errorf("DeleteAccount: %v", err)
	}
	if _, err := e.client.GetAccount(ctx, &wabkpv1.GetAccountRequest{Id: a.ID}); code(err) != connect.CodeNotFound {
		t.Errorf("after delete: %v", err)
	}
}

func TestStartPairingStream(t *testing.T) {
	e := newAccountEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	stream, err := e.client.StartPairing(ctx, &wabkpv1.StartPairingRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()

	first, err := stream.Receive()
	if err != nil || first.GetStarted().GetPairingId() == "" {
		t.Fatalf("first message: %v %v", first, err)
	}
	id := first.GetStarted().GetPairingId()
	fake := e.factory.Clients()[0]

	// A second pairing is refused.
	s2, err := e.client.StartPairing(ctx, &wabkpv1.StartPairingRequest{})
	if err == nil {
		_, err = s2.Receive()
	}
	if code(err) != connect.CodeFailedPrecondition {
		t.Errorf("second pairing: %v", err)
	}

	fake.QR <- whatsmeow.QRChannelItem{Event: whatsmeow.QRChannelEventCode, Code: "2@abc", Timeout: 60 * time.Second}
	msg, err := stream.Receive()
	if err != nil || msg.GetQrCode().GetCode() != "2@abc" || msg.GetQrCode().GetExpiresInSeconds() != 60 {
		t.Fatalf("qr message: %v %v", msg, err)
	}

	resp, err := e.client.RequestPairCode(ctx, &wabkpv1.RequestPairCodeRequest{PairingId: id, Phone: "+49 151 1234 5678"})
	if err != nil || resp.GetCode() != "ABCD-EFGH" {
		t.Fatalf("pair code: %v %v", resp, err)
	}
	msg, err = stream.Receive()
	if err != nil || msg.GetPairCode().GetCode() != "ABCD-EFGH" {
		t.Fatalf("pair code message: %v %v", msg, err)
	}
	if _, err := e.client.RequestPairCode(ctx, &wabkpv1.RequestPairCodeRequest{PairingId: "other", Phone: "1"}); code(err) != connect.CodeNotFound {
		t.Errorf("unknown pairing: %v", err)
	}
	fake.PairPhoneFn = func(string) (string, error) { return "", wa.ErrInvalidPhone }
	if _, err := e.client.RequestPairCode(ctx, &wabkpv1.RequestPairCodeRequest{PairingId: id, Phone: "1"}); code(err) != connect.CodeInvalidArgument {
		t.Errorf("invalid phone: %v", err)
	}

	// Closing the stream cancels the pairing and cleans up.
	cancel()
	deadline := time.Now().Add(3 * time.Second)
	for !fake.Called("Disconnect") && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !fake.Called("Disconnect") || fake.HandlerCount() != 0 {
		t.Error("pairing was not cleaned up after the stream closed")
	}
	// A new pairing can start.
	deadline = time.Now().Add(3 * time.Second)
	for {
		p, err := e.manager.StartPairing(context.Background())
		if err == nil {
			p.Cancel()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("pairing slot not freed: %v", err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestPairingExpiredIsStreamed(t *testing.T) {
	e := newAccountEnv(t)
	ctx := context.Background()
	stream, err := e.client.StartPairing(ctx, &wabkpv1.StartPairingRequest{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stream.Close() }()
	if _, err := stream.Receive(); err != nil {
		t.Fatal(err)
	}
	e.factory.Clients()[0].QR <- whatsmeow.QRChannelTimeout
	msg, err := stream.Receive()
	if err != nil || msg.GetExpired() == nil {
		t.Fatalf("want expired: %v %v", msg, err)
	}
	if _, err := stream.Receive(); !errors.Is(err, io.EOF) {
		t.Errorf("stream must end, got %v", err)
	}
}
