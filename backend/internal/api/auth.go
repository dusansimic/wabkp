package api

import (
	"context"
	"encoding/hex"
	"errors"
	"net/http"
	"net/netip"
	"strings"
	"unicode/utf8"

	connect "connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/auth"
)

// MinPasswordLength is the shortest new password the API accepts.
const MinPasswordLength = 8

// AuthService implements wabkp.v1.AuthService.
type AuthService struct {
	wabkpv1connect.UnimplementedAuthServiceHandler
	Auth *auth.Service
	// TrustedProxies are the reverse proxies whose X-Forwarded-For is used.
	TrustedProxies []netip.Prefix
}

func userProto(u auth.User) *wabkpv1.User {
	return &wabkpv1.User{Id: u.ID, Username: u.Username, CreatedAt: timestamppb.New(u.CreatedAt)}
}

func sessionProto(s auth.Session, current []byte) *wabkpv1.Session {
	return &wabkpv1.Session{
		Id:         hex.EncodeToString(s.ID),
		UserAgent:  s.UserAgent,
		Ip:         s.IP,
		CreatedAt:  timestamppb.New(s.CreatedAt),
		LastSeenAt: timestamppb.New(s.LastSeenAt),
		ExpiresAt:  timestamppb.New(s.ExpiresAt),
		Current:    string(s.ID) == string(current),
	}
}

// clientIP returns the IP of the client. X-Forwarded-For is used only when the
// TCP peer is a trusted proxy (WABKP_TRUSTED_PROXIES). A client could fake the
// header to dodge the login rate limit.
func (s AuthService) clientIP(info *connect.CallInfo) string {
	return auth.ClientIP(info.PeerAddr, info.RequestHeader().Values("X-Forwarded-For"), s.TrustedProxies)
}

func setCookie(ctx context.Context, c *http.Cookie) {
	if info, ok := connect.CallInfoForServerContext(ctx); ok {
		info.ResponseHeader().Add("Set-Cookie", c.String())
	}
}

func identity(ctx context.Context) (auth.Identity, error) {
	ident, ok := auth.IdentityFromContext(ctx)
	if !ok {
		return auth.Identity{}, connect.NewError(connect.CodeUnauthenticated, "not authenticated")
	}
	return ident, nil
}

func internalErr(err error) error {
	return connect.NewError(connect.CodeInternal, "internal error").WithCause(err)
}

// Login checks the credentials and sets the session cookie.
func (s AuthService) Login(ctx context.Context, req *wabkpv1.LoginRequest) (*wabkpv1.LoginResponse, error) {
	info, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return nil, connect.NewError(connect.CodeInternal, "missing call info")
	}
	token, ident, err := s.Auth.Login(ctx, req.GetUsername(), req.GetPassword(),
		s.clientIP(info), info.RequestHeader().Get("User-Agent"))
	switch {
	case errors.Is(err, auth.ErrRateLimited):
		return nil, connect.NewError(connect.CodeResourceExhausted, "too many failed login attempts, try again later")
	case errors.Is(err, auth.ErrInvalidCredentials):
		return nil, connect.NewError(connect.CodeUnauthenticated, "invalid username or password")
	case err != nil:
		return nil, internalErr(err)
	}
	setCookie(ctx, s.Auth.NewCookie(token))
	return &wabkpv1.LoginResponse{User: userProto(ident.User)}, nil
}

// Logout revokes the current session and clears the cookie.
func (s AuthService) Logout(ctx context.Context, _ *wabkpv1.LogoutRequest) (*wabkpv1.LogoutResponse, error) {
	ident, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if err := s.Auth.Logout(ctx, ident); err != nil {
		return nil, internalErr(err)
	}
	setCookie(ctx, s.Auth.ClearCookie())
	return &wabkpv1.LogoutResponse{}, nil
}

// GetMe returns the user and session of the request.
func (s AuthService) GetMe(ctx context.Context, _ *wabkpv1.GetMeRequest) (*wabkpv1.GetMeResponse, error) {
	ident, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	return &wabkpv1.GetMeResponse{
		User:    userProto(ident.User),
		Session: sessionProto(ident.Session, ident.Session.ID),
	}, nil
}

// ChangePassword sets a new password and revokes all other sessions.
func (s AuthService) ChangePassword(ctx context.Context, req *wabkpv1.ChangePasswordRequest) (*wabkpv1.ChangePasswordResponse, error) {
	ident, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	if utf8.RuneCountInString(req.GetNewPassword()) < MinPasswordLength {
		return nil, connect.Errorf(connect.CodeInvalidArgument, "new password must have at least %d characters", MinPasswordLength)
	}
	n, err := s.Auth.ChangePassword(ctx, ident, req.GetCurrentPassword(), req.GetNewPassword())
	switch {
	case errors.Is(err, auth.ErrInvalidCredentials):
		return nil, connect.NewError(connect.CodeInvalidArgument, "current password is wrong")
	case err != nil:
		return nil, internalErr(err)
	}
	return &wabkpv1.ChangePasswordResponse{RevokedSessions: n}, nil
}

// ListSessions lists the live sessions of the user.
func (s AuthService) ListSessions(ctx context.Context, _ *wabkpv1.ListSessionsRequest) (*wabkpv1.ListSessionsResponse, error) {
	ident, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	sessions, err := s.Auth.ListSessions(ctx, ident.User.ID)
	if err != nil {
		return nil, internalErr(err)
	}
	res := &wabkpv1.ListSessionsResponse{Sessions: make([]*wabkpv1.Session, len(sessions))}
	for i, sess := range sessions {
		res.Sessions[i] = sessionProto(sess, ident.Session.ID)
	}
	return res, nil
}

// RevokeSession revokes one session. Revoking the current session also clears the cookie.
func (s AuthService) RevokeSession(ctx context.Context, req *wabkpv1.RevokeSessionRequest) (*wabkpv1.RevokeSessionResponse, error) {
	ident, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	id, err := hex.DecodeString(strings.TrimSpace(req.GetId()))
	if err != nil || len(id) != 32 {
		return nil, connect.NewError(connect.CodeInvalidArgument, "invalid session id")
	}
	switch err := s.Auth.RevokeSession(ctx, ident.User.ID, id); {
	case errors.Is(err, auth.ErrSessionNotFound):
		return nil, connect.NewError(connect.CodeNotFound, "session not found")
	case err != nil:
		return nil, internalErr(err)
	}
	if string(id) == string(ident.Session.ID) {
		setCookie(ctx, s.Auth.ClearCookie())
	}
	return &wabkpv1.RevokeSessionResponse{}, nil
}

// RevokeOtherSessions revokes all sessions except the current one.
func (s AuthService) RevokeOtherSessions(ctx context.Context, _ *wabkpv1.RevokeOtherSessionsRequest) (*wabkpv1.RevokeOtherSessionsResponse, error) {
	ident, err := identity(ctx)
	if err != nil {
		return nil, err
	}
	n, err := s.Auth.RevokeOtherSessions(ctx, ident)
	if err != nil {
		return nil, internalErr(err)
	}
	return &wabkpv1.RevokeOtherSessionsResponse{RevokedSessions: n}, nil
}
