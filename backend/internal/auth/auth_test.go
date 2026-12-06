package auth

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dusansimic/wabkp/backend/internal/dbtest"
)

func TestHashAndVerify(t *testing.T) {
	hash, err := HashPassword("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Errorf("unexpected PHC string: %s", hash)
	}
	if err := VerifyPassword("correct horse", hash); err != nil {
		t.Errorf("good password: %v", err)
	}
	if err := VerifyPassword("wrong", hash); !errors.Is(err, ErrPasswordMismatch) {
		t.Errorf("wrong password: %v", err)
	}
	other, _ := HashPassword("correct horse")
	if other == hash {
		t.Error("two hashes of one password must differ (random salt)")
	}
}

func TestVerifyRejectsBadHashes(t *testing.T) {
	for _, h := range []string{
		"", "plain", "$argon2i$v=19$m=65536,t=3,p=2$c2FsdA$a2V5",
		"$argon2id$v=19$m=999999999,t=3,p=2$c2FsdA$a2V5",
		"$argon2id$v=19$m=65536,t=3,p=2$!!$a2V5",
	} {
		if err := VerifyPassword("x", h); !errors.Is(err, ErrInvalidHash) {
			t.Errorf("hash %q: got %v, want ErrInvalidHash", h, err)
		}
	}
}

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newTestService(t *testing.T) (*Service, *clock) {
	t.Helper()
	pool := dbtest.Pool(t)
	// The database uses the real time for created_at defaults, so the fake
	// clock starts at the real time.
	clk := &clock{t: time.Now()}
	svc, err := New(pool, Options{
		SessionTTL: 24 * time.Hour, IdleTTL: time.Hour, Now: clk.Now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.SetPassword(context.Background(), "owner", "secret-pass"); err != nil {
		t.Fatal(err)
	}
	return svc, clk
}

func TestLoginAndAuthenticate(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)

	if _, _, err := svc.Login(ctx, "owner", "nope", "1.1.1.1", "ua"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong password: %v", err)
	}
	if _, _, err := svc.Login(ctx, "nobody", "secret-pass", "1.1.1.1", "ua"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("unknown user: %v", err)
	}
	token, ident, err := svc.Login(ctx, "owner", "secret-pass", "1.1.1.1", "ua")
	if err != nil {
		t.Fatal(err)
	}
	if ident.User.Username != "owner" || ident.Session.IP != "1.1.1.1" || ident.Session.UserAgent != "ua" {
		t.Errorf("identity: %+v", ident)
	}
	got, err := svc.Authenticate(ctx, token)
	if err != nil || got.User.ID != ident.User.ID {
		t.Fatalf("authenticate: %v %+v", err, got)
	}
	// The database must hold only the hash, not the token.
	if string(ident.Session.ID) == token || len(ident.Session.ID) != 32 {
		t.Error("session ID must be a 32-byte hash")
	}
	if _, err := svc.Authenticate(ctx, "garbage"); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("garbage token: %v", err)
	}
	if _, err := svc.Authenticate(ctx, ""); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("empty token: %v", err)
	}
}

func TestAbsoluteExpiry(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	token, _, err := svc.Login(ctx, "owner", "secret-pass", "ip", "ua")
	if err != nil {
		t.Fatal(err)
	}
	// Keep the session active so only the absolute TTL can end it.
	for range 30 {
		clk.Advance(50 * time.Minute)
		if _, err := svc.Authenticate(ctx, token); err != nil {
			break
		}
	}
	if _, err := svc.Authenticate(ctx, token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("session must expire after the absolute TTL, got %v", err)
	}
}

func TestIdleExpiry(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	token, _, err := svc.Login(ctx, "owner", "secret-pass", "ip", "ua")
	if err != nil {
		t.Fatal(err)
	}
	clk.Advance(59 * time.Minute)
	if _, err := svc.Authenticate(ctx, token); err != nil {
		t.Fatalf("session is still inside idle TTL: %v", err)
	}
	// last_seen_at moved forward, so another 59 minutes is fine.
	clk.Advance(59 * time.Minute)
	if _, err := svc.Authenticate(ctx, token); err != nil {
		t.Fatalf("activity must extend the idle window: %v", err)
	}
	clk.Advance(61 * time.Minute)
	if _, err := svc.Authenticate(ctx, token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("idle session must expire: %v", err)
	}
}

func TestLastSeenUpdatedAtMostEveryFiveMinutes(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	token, ident, err := svc.Login(ctx, "owner", "secret-pass", "ip", "ua")
	if err != nil {
		t.Fatal(err)
	}
	seen := func() time.Time {
		list, err := svc.ListSessions(ctx, ident.User.ID)
		if err != nil || len(list) != 1 {
			t.Fatalf("list: %v %d", err, len(list))
		}
		return list[0].LastSeenAt
	}
	start := seen()
	clk.Advance(2 * time.Minute)
	if _, err := svc.Authenticate(ctx, token); err != nil {
		t.Fatal(err)
	}
	if !seen().Equal(start) {
		t.Error("last_seen_at changed within 5 minutes")
	}
	clk.Advance(4 * time.Minute)
	if _, err := svc.Authenticate(ctx, token); err != nil {
		t.Fatal(err)
	}
	if !seen().After(start) {
		t.Error("last_seen_at not updated after 5 minutes")
	}
}

func TestRevoke(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	tokenA, identA, _ := svc.Login(ctx, "owner", "secret-pass", "a", "ua")
	tokenB, identB, _ := svc.Login(ctx, "owner", "secret-pass", "b", "ua")
	tokenC, _, _ := svc.Login(ctx, "owner", "secret-pass", "c", "ua")

	if err := svc.RevokeSession(ctx, identB.User.ID, identB.Session.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Authenticate(ctx, tokenB); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("revoked session still works: %v", err)
	}
	if err := svc.RevokeSession(ctx, identB.User.ID, identB.Session.ID); !errors.Is(err, ErrSessionNotFound) {
		t.Errorf("second revoke: %v", err)
	}
	n, err := svc.RevokeOtherSessions(ctx, identA)
	if err != nil || n != 1 {
		t.Fatalf("revoke others: n=%d err=%v", n, err)
	}
	if _, err := svc.Authenticate(ctx, tokenA); err != nil {
		t.Errorf("current session must stay: %v", err)
	}
	if _, err := svc.Authenticate(ctx, tokenC); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("other session must be revoked: %v", err)
	}
}

func TestChangePassword(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	tokenA, identA, _ := svc.Login(ctx, "owner", "secret-pass", "a", "ua")
	tokenB, _, _ := svc.Login(ctx, "owner", "secret-pass", "b", "ua")

	if _, err := svc.ChangePassword(ctx, identA, "wrong", "new-secret"); !errors.Is(err, ErrInvalidCredentials) {
		t.Fatalf("wrong current password: %v", err)
	}
	n, err := svc.ChangePassword(ctx, identA, "secret-pass", "new-secret")
	if err != nil || n != 1 {
		t.Fatalf("change: n=%d err=%v", n, err)
	}
	if _, err := svc.Authenticate(ctx, tokenA); err != nil {
		t.Errorf("current session must survive: %v", err)
	}
	if _, err := svc.Authenticate(ctx, tokenB); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("other session must be revoked: %v", err)
	}
	if _, _, err := svc.Login(ctx, "owner", "secret-pass", "x", "ua"); !errors.Is(err, ErrInvalidCredentials) {
		t.Errorf("old password must fail: %v", err)
	}
	if _, _, err := svc.Login(ctx, "owner", "new-secret", "x", "ua"); err != nil {
		t.Errorf("new password: %v", err)
	}
}

func TestCleanupRemovesDeadSessions(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	if _, _, err := svc.Login(ctx, "owner", "secret-pass", "a", "ua"); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.DeleteExpired(ctx); err != nil || n != 0 {
		t.Fatalf("nothing is dead yet: n=%d err=%v", n, err)
	}
	clk.Advance(2 * time.Hour) // past the idle TTL
	if n, err := svc.DeleteExpired(ctx); err != nil || n != 1 {
		t.Fatalf("idle session must be removed: n=%d err=%v", n, err)
	}
}

func TestBootstrapOnlyWhenEmpty(t *testing.T) {
	ctx := context.Background()
	pool := dbtest.Pool(t)
	svc, err := New(pool, Options{SessionTTL: time.Hour, IdleTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if created, err := svc.Bootstrap(ctx, "", ""); err != nil || created {
		t.Fatalf("empty env: created=%v err=%v", created, err)
	}
	if _, err := svc.Bootstrap(ctx, "admin", ""); err == nil {
		t.Fatal("username without password must be an error")
	}
	if created, err := svc.Bootstrap(ctx, "admin", "first-pass"); err != nil || !created {
		t.Fatalf("first bootstrap: created=%v err=%v", created, err)
	}
	if created, err := svc.Bootstrap(ctx, "other", "second-pass"); err != nil || created {
		t.Fatalf("second bootstrap must do nothing: created=%v err=%v", created, err)
	}
	if _, _, err := svc.Login(ctx, "admin", "first-pass", "ip", "ua"); err != nil {
		t.Errorf("admin login: %v", err)
	}
	if _, _, err := svc.Login(ctx, "other", "second-pass", "ip", "ua"); err == nil {
		t.Error("second user must not exist")
	}
	// Changing the env password later must not touch the stored one.
	if _, err := svc.Bootstrap(ctx, "admin", "changed-pass"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := svc.Login(ctx, "admin", "first-pass", "ip", "ua"); err != nil {
		t.Errorf("stored password must stay: %v", err)
	}
}

func TestSetPasswordCreatesAndRevokes(t *testing.T) {
	ctx := context.Background()
	svc, _ := newTestService(t)
	token, _, _ := svc.Login(ctx, "owner", "secret-pass", "a", "ua")
	created, err := svc.SetPassword(ctx, "owner", "another-pass")
	if err != nil || created {
		t.Fatalf("existing user: created=%v err=%v", created, err)
	}
	if _, err := svc.Authenticate(ctx, token); !errors.Is(err, ErrUnauthenticated) {
		t.Error("set-password must revoke sessions")
	}
	created, err = svc.SetPassword(ctx, "second", "pass-two-two")
	if err != nil || !created {
		t.Fatalf("new user: created=%v err=%v", created, err)
	}
}

func TestLoginRateLimit(t *testing.T) {
	ctx := context.Background()
	svc, clk := newTestService(t)
	svc.limiter = NewLimiter(LimiterMaxFailures, LimiterWindow, clk.Now)

	for range LimiterMaxFailures {
		if _, _, err := svc.Login(ctx, "owner", "bad", "9.9.9.9", "ua"); !errors.Is(err, ErrInvalidCredentials) {
			t.Fatalf("expected invalid credentials: %v", err)
		}
	}
	// The next try is blocked, even with the right password.
	if _, _, err := svc.Login(ctx, "owner", "secret-pass", "9.9.9.9", "ua"); !errors.Is(err, ErrRateLimited) {
		t.Fatalf("expected rate limit: %v", err)
	}
	// Another IP is not affected.
	if _, _, err := svc.Login(ctx, "owner", "secret-pass", "8.8.8.8", "ua"); err != nil {
		t.Fatalf("other IP: %v", err)
	}
	clk.Advance(LimiterWindow + time.Second)
	if _, _, err := svc.Login(ctx, "owner", "secret-pass", "9.9.9.9", "ua"); err != nil {
		t.Fatalf("after the window: %v", err)
	}
}

func TestLimiterWindow(t *testing.T) {
	clk := &clock{t: time.Now()}
	l := NewLimiter(2, time.Minute, clk.Now)
	l.Fail("k")
	clk.Advance(40 * time.Second)
	l.Fail("k")
	if l.Allowed("k") {
		t.Error("two failures reach the limit")
	}
	clk.Advance(30 * time.Second) // first failure is now outside the window
	if !l.Allowed("k") {
		t.Error("old failure must expire")
	}
	l.Reset("k")
	l.Fail("k")
	if !l.Allowed("k") {
		t.Error("reset must clear failures")
	}
}
