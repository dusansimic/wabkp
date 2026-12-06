package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/dusansimic/wabkp/backend/gen/sqlcgen"
)

const (
	// CookieName is the name of the session cookie.
	CookieName = "wabkp_session"

	tokenBytes = 32
	// touchInterval is the minimum time between two last_seen_at updates of a session.
	touchInterval = 5 * time.Minute
)

var (
	// ErrInvalidCredentials is returned for an unknown user or a wrong password.
	// It does not tell which one of the two.
	ErrInvalidCredentials = errors.New("invalid username or password")
	// ErrRateLimited is returned when a client IP made too many failed logins.
	ErrRateLimited = errors.New("too many failed login attempts")
	// ErrUnauthenticated is returned for a missing, unknown, expired or revoked session.
	ErrUnauthenticated = errors.New("not authenticated")
	// ErrSessionNotFound is returned when a session to revoke does not exist.
	ErrSessionNotFound = errors.New("session not found")
)

// Options configure the Service.
type Options struct {
	// SessionTTL is the absolute session lifetime.
	SessionTTL time.Duration
	// IdleTTL is how long a session may stay unused.
	IdleTTL time.Duration
	// CookieSecure sets the Secure flag of the session cookie.
	CookieSecure bool
	// Now is the clock. Tests set it. A nil value uses time.Now.
	Now func() time.Time
	// Limiter is the login rate limiter. A nil value creates the default one.
	Limiter *Limiter
	// Log is the logger. A nil value uses slog.Default.
	Log *slog.Logger
}

// Service holds the auth logic. It is safe for concurrent use.
type Service struct {
	q       *sqlcgen.Queries
	opts    Options
	limiter *Limiter
	log     *slog.Logger
	// dummyHash is checked when the user does not exist, so the time of a
	// failed login does not show whether the user exists.
	dummyHash string
}

// New returns a Service that uses db for storage.
func New(db sqlcgen.DBTX, opts Options) (*Service, error) {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Limiter == nil {
		opts.Limiter = NewLimiter(LimiterMaxFailures, LimiterWindow, opts.Now)
	}
	if opts.Log == nil {
		opts.Log = slog.Default()
	}
	dummy, err := HashPassword("wabkp-dummy-password")
	if err != nil {
		return nil, err
	}
	return &Service{q: sqlcgen.New(db), opts: opts, limiter: opts.Limiter, log: opts.Log, dummyHash: dummy}, nil
}

// User is the authenticated user.
type User struct {
	ID        int64
	Username  string
	CreatedAt time.Time
}

// Session is one login session.
type Session struct {
	// ID is the sha256 of the cookie token.
	ID         []byte
	UserID     int64
	CreatedAt  time.Time
	LastSeenAt time.Time
	ExpiresAt  time.Time
	UserAgent  string
	IP         string
}

// Identity is the user and the session of an authenticated request.
type Identity struct {
	User    User
	Session Session
}

func userFromRow(u sqlcgen.AppUser) User {
	return User{ID: u.ID, Username: u.Username, CreatedAt: u.CreatedAt.Time}
}

func sessionFromRow(s sqlcgen.AppSession) Session {
	return Session{
		ID: s.ID, UserID: s.UserID, CreatedAt: s.CreatedAt.Time, LastSeenAt: s.LastSeenAt.Time,
		ExpiresAt: s.ExpiresAt.Time, UserAgent: s.UserAgent, IP: s.Ip,
	}
}

func ts(t time.Time) pgtype.Timestamptz { return pgtype.Timestamptz{Time: t, Valid: true} }

// hashToken returns the session ID for a cookie token.
func hashToken(token string) []byte {
	sum := sha256.Sum256([]byte(token))
	return sum[:]
}

// Login checks the credentials. On success it creates a session and returns
// the cookie token. clientIP is used for the rate limit and is stored with
// the session.
func (s *Service) Login(ctx context.Context, username, password, clientIP, userAgent string) (string, Identity, error) {
	if !s.limiter.Allowed(clientIP) {
		return "", Identity{}, ErrRateLimited
	}
	user, err := s.q.GetUserByUsername(ctx, username)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		_ = VerifyPassword(password, s.dummyHash)
		s.limiter.Fail(clientIP)
		return "", Identity{}, ErrInvalidCredentials
	case err != nil:
		return "", Identity{}, fmt.Errorf("get user: %w", err)
	}
	if err := VerifyPassword(password, user.PasswordHash); err != nil {
		if !errors.Is(err, ErrPasswordMismatch) {
			s.log.Error("stored password hash is not usable", "user", user.Username, "error", err)
		}
		s.limiter.Fail(clientIP)
		return "", Identity{}, ErrInvalidCredentials
	}
	s.limiter.Reset(clientIP)

	raw := make([]byte, tokenBytes)
	if _, err := rand.Read(raw); err != nil {
		return "", Identity{}, fmt.Errorf("read random token: %w", err)
	}
	token := base64.RawURLEncoding.EncodeToString(raw)
	now := s.opts.Now()
	row, err := s.q.CreateSession(ctx, sqlcgen.CreateSessionParams{
		ID:        hashToken(token),
		UserID:    user.ID,
		ExpiresAt: ts(now.Add(s.opts.SessionTTL)),
		UserAgent: truncate(userAgent, 512),
		Ip:        clientIP,
	})
	if err != nil {
		return "", Identity{}, fmt.Errorf("create session: %w", err)
	}
	return token, Identity{User: userFromRow(user), Session: sessionFromRow(row)}, nil
}

// Authenticate finds the session for a cookie token. It returns
// ErrUnauthenticated if there is none, or if it expired or was idle too long.
// Dead sessions are deleted. It updates last_seen_at at most every 5 minutes.
func (s *Service) Authenticate(ctx context.Context, token string) (Identity, error) {
	if token == "" {
		return Identity{}, ErrUnauthenticated
	}
	id := hashToken(token)
	row, err := s.q.GetSession(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Identity{}, ErrUnauthenticated
	}
	if err != nil {
		return Identity{}, fmt.Errorf("get session: %w", err)
	}
	now := s.opts.Now()
	sess := sessionFromRow(row)
	if !sess.ExpiresAt.After(now) || !sess.LastSeenAt.Add(s.opts.IdleTTL).After(now) {
		if _, err := s.q.DeleteSession(ctx, sqlcgen.DeleteSessionParams{ID: id, UserID: sess.UserID}); err != nil {
			s.log.Warn("delete expired session", "error", err)
		}
		return Identity{}, ErrUnauthenticated
	}
	user, err := s.q.GetUserByID(ctx, sess.UserID)
	if err != nil {
		return Identity{}, fmt.Errorf("get user: %w", err)
	}
	if now.Sub(sess.LastSeenAt) >= touchInterval {
		if err := s.q.TouchSession(ctx, sqlcgen.TouchSessionParams{ID: id, LastSeenAt: ts(now)}); err != nil {
			// Not fatal. The next request tries again.
			s.log.Warn("touch session", "error", err)
		} else {
			sess.LastSeenAt = now
		}
	}
	return Identity{User: userFromRow(user), Session: sess}, nil
}

// Logout revokes the session.
func (s *Service) Logout(ctx context.Context, ident Identity) error {
	_, err := s.q.DeleteSession(ctx, sqlcgen.DeleteSessionParams{ID: ident.Session.ID, UserID: ident.User.ID})
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	return nil
}

// ListSessions returns the live sessions of the user, most recently used first.
func (s *Service) ListSessions(ctx context.Context, userID int64) ([]Session, error) {
	now := s.opts.Now()
	rows, err := s.q.ListSessions(ctx, sqlcgen.ListSessionsParams{
		UserID: userID, ExpiresAt: ts(now), LastSeenAt: ts(now.Add(-s.opts.IdleTTL)),
	})
	if err != nil {
		return nil, fmt.Errorf("list sessions: %w", err)
	}
	out := make([]Session, len(rows))
	for i, r := range rows {
		out[i] = sessionFromRow(r)
	}
	return out, nil
}

// RevokeSession deletes one session of the user.
func (s *Service) RevokeSession(ctx context.Context, userID int64, sessionID []byte) error {
	n, err := s.q.DeleteSession(ctx, sqlcgen.DeleteSessionParams{ID: sessionID, UserID: userID})
	if err != nil {
		return fmt.Errorf("delete session: %w", err)
	}
	if n == 0 {
		return ErrSessionNotFound
	}
	return nil
}

// RevokeOtherSessions deletes all sessions of the user except the current one.
func (s *Service) RevokeOtherSessions(ctx context.Context, ident Identity) (int64, error) {
	n, err := s.q.DeleteOtherSessions(ctx, sqlcgen.DeleteOtherSessionsParams{UserID: ident.User.ID, ID: ident.Session.ID})
	if err != nil {
		return 0, fmt.Errorf("delete other sessions: %w", err)
	}
	return n, nil
}

// ChangePassword checks the current password, stores the new one and revokes
// all other sessions. It returns the number of revoked sessions.
func (s *Service) ChangePassword(ctx context.Context, ident Identity, current, next string) (int64, error) {
	user, err := s.q.GetUserByID(ctx, ident.User.ID)
	if err != nil {
		return 0, fmt.Errorf("get user: %w", err)
	}
	if err := VerifyPassword(current, user.PasswordHash); err != nil {
		return 0, ErrInvalidCredentials
	}
	hash, err := HashPassword(next)
	if err != nil {
		return 0, err
	}
	if err := s.q.UpdateUserPassword(ctx, sqlcgen.UpdateUserPasswordParams{ID: user.ID, PasswordHash: hash}); err != nil {
		return 0, fmt.Errorf("update password: %w", err)
	}
	return s.RevokeOtherSessions(ctx, ident)
}

// CookieMaxAge returns the lifetime of the session cookie in seconds.
func (s *Service) CookieMaxAge() int { return int(s.opts.SessionTTL / time.Second) }

// CookieSecure reports whether the cookie gets the Secure flag.
func (s *Service) CookieSecure() bool { return s.opts.CookieSecure }

// DeleteExpired removes all dead sessions and returns how many it removed.
func (s *Service) DeleteExpired(ctx context.Context) (int64, error) {
	now := s.opts.Now()
	n, err := s.q.DeleteExpiredSessions(ctx, sqlcgen.DeleteExpiredSessionsParams{
		ExpiresAt: ts(now), LastSeenAt: ts(now.Add(-s.opts.IdleTTL)),
	})
	if err != nil {
		return 0, fmt.Errorf("delete expired sessions: %w", err)
	}
	return n, nil
}

// RunCleanup deletes dead sessions every interval until ctx ends.
func (s *Service) RunCleanup(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		n, err := s.DeleteExpired(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			s.log.Error("session cleanup failed", "error", err)
		case n > 0:
			s.log.Info("expired sessions removed", "count", n)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// SetPassword sets the password of a user. It creates the user if it does
// not exist. For an existing user it also revokes all sessions. It returns
// true if the user was created.
func (s *Service) SetPassword(ctx context.Context, username, password string) (bool, error) {
	hash, err := HashPassword(password)
	if err != nil {
		return false, err
	}
	user, err := s.q.GetUserByUsername(ctx, username)
	if errors.Is(err, pgx.ErrNoRows) {
		if _, err := s.q.CreateUser(ctx, sqlcgen.CreateUserParams{Username: username, PasswordHash: hash}); err != nil {
			return false, fmt.Errorf("create user: %w", err)
		}
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("get user: %w", err)
	}
	if err := s.q.UpdateUserPassword(ctx, sqlcgen.UpdateUserPasswordParams{ID: user.ID, PasswordHash: hash}); err != nil {
		return false, fmt.Errorf("update password: %w", err)
	}
	if _, err := s.q.DeleteUserSessions(ctx, user.ID); err != nil {
		return false, fmt.Errorf("revoke sessions: %w", err)
	}
	return false, nil
}

// Bootstrap creates the owner from the given credentials, but only if the
// users table is empty. It returns true if it created the user. With an empty
// username or password it does nothing.
func (s *Service) Bootstrap(ctx context.Context, username, password string) (bool, error) {
	if username == "" && password == "" {
		return false, nil
	}
	if username == "" || password == "" {
		return false, errors.New("WABKP_ADMIN_USERNAME and WABKP_ADMIN_PASSWORD must be set together")
	}
	n, err := s.q.CountUsers(ctx)
	if err != nil {
		return false, fmt.Errorf("count users: %w", err)
	}
	if n > 0 {
		return false, nil
	}
	hash, err := HashPassword(password)
	if err != nil {
		return false, err
	}
	if _, err := s.q.CreateUser(ctx, sqlcgen.CreateUserParams{Username: username, PasswordHash: hash}); err != nil {
		return false, fmt.Errorf("create owner: %w", err)
	}
	return true, nil
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}
