package auth

import (
	"errors"
	"net/http"
	"time"
)

// NewCookie returns the session cookie for a token. The cookie is HttpOnly,
// SameSite=Lax and lives as long as the absolute session TTL.
func (s *Service) NewCookie(token string) *http.Cookie {
	return &http.Cookie{
		Name:     CookieName,
		Value:    token,
		Path:     "/",
		MaxAge:   s.CookieMaxAge(),
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	}
}

// ClearCookie returns a cookie that makes the browser delete the session cookie.
func (s *Service) ClearCookie() *http.Cookie {
	return &http.Cookie{
		Name:     CookieName,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0),
		HttpOnly: true,
		Secure:   s.opts.CookieSecure,
		SameSite: http.SameSiteLaxMode,
	}
}

// RequireSession is HTTP middleware for plain routes (for example /files/*).
// It answers 401 when the request has no valid session. Otherwise it puts the
// identity into the request context.
func (s *Service) RequireSession(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ident, err := s.Authenticate(r.Context(), tokenFromCookies(r.Header.Values("Cookie")))
		if err != nil {
			if errors.Is(err, ErrUnauthenticated) {
				http.Error(w, "unauthenticated", http.StatusUnauthorized)
				return
			}
			s.log.Error("authenticate", "error", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithIdentity(r.Context(), ident)))
	})
}
