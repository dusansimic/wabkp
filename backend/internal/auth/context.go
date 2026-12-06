package auth

import (
	"context"
	"net/http"
)

type identityKey struct{}

// WithIdentity returns a context that carries the authenticated identity.
func WithIdentity(ctx context.Context, ident Identity) context.Context {
	return context.WithValue(ctx, identityKey{}, ident)
}

// IdentityFromContext returns the user and session of the request. The second
// result is false when the request is not authenticated (public procedures).
func IdentityFromContext(ctx context.Context) (Identity, bool) {
	ident, ok := ctx.Value(identityKey{}).(Identity)
	return ident, ok
}

// tokenFromCookies reads the session token from Cookie header values.
func tokenFromCookies(values []string) string {
	r := http.Request{Header: http.Header{"Cookie": values}}
	c, err := r.Cookie(CookieName)
	if err != nil {
		return ""
	}
	return c.Value
}
