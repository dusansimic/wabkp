package auth

import (
	"context"
	"errors"

	connect "connectrpc.com/connect/v2"

	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
)

// PublicProcedures can be called without a session. Every other procedure
// needs one (deny by default).
var PublicProcedures = map[string]bool{
	wabkpv1connect.AuthServiceLoginProcedure:        true,
	wabkpv1connect.SystemServiceGetVersionProcedure: true,
}

// Interceptor returns the server interceptor that checks the session cookie.
// It runs before the handler and before the request body is decoded. For
// protected procedures it puts the Identity into the context, see
// IdentityFromContext.
//
// CSRF protection has three layers:
//  1. The cookie is SameSite=Lax, so browsers do not send it on cross-site
//     POST requests.
//  2. The Connect HTTP handler accepts only POST requests with the content
//     types application/proto or application/json (or the streaming variants).
//     A cross-site page cannot send these without a CORS preflight, and this
//     server answers no CORS preflight.
//  3. connect-web always sends the Connect-Protocol-Version header, which also
//     needs a preflight.
//
// Plain HTML forms can only send other content types, so they are rejected.
func (s *Service) Interceptor() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if PublicProcedures[spec.Procedure] {
				return next(ctx, spec, stream)
			}
			info, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return connect.NewError(connect.CodeInternal, "missing call info")
			}
			ident, err := s.Authenticate(ctx, tokenFromCookies(info.RequestHeader().Values("Cookie")))
			if err != nil {
				if errors.Is(err, ErrUnauthenticated) {
					return connect.NewError(connect.CodeUnauthenticated, "not authenticated")
				}
				s.log.Error("authenticate", "error", err)
				return connect.NewError(connect.CodeInternal, "internal error")
			}
			return next(WithIdentity(ctx, ident), spec, stream)
		}
	}
}
