package httpdelivery

import (
	"net/http"
	"strings"

	pkgconfig "github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/middleware"
)

type AuthMiddlewareOptions struct {
	AllowQueryToken bool
	CookieName      string
}

func AuthMiddleware(jwtCfg pkgconfig.JWTConfig, opts AuthMiddlewareOptions) func(http.Handler) http.Handler {
	if strings.TrimSpace(opts.CookieName) == "" {
		opts.CookieName = "livento_access_token"
	}
	jwtAuth := middleware.Auth(jwtCfg)

	return func(next http.Handler) http.Handler {
		return WithSSEBearerFallback(opts, jwtAuth(next))
	}
}

func WithSSEBearerFallback(opts AuthMiddlewareOptions, next http.Handler) http.Handler {
	if strings.TrimSpace(opts.CookieName) == "" {
		opts.CookieName = "livento_access_token"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
			next.ServeHTTP(w, r)
			return
		}

		token := tokenFromCookie(r, opts.CookieName)
		if token == "" && opts.AllowQueryToken {
			token = tokenFromQuery(r)
		}
		if token == "" {
			next.ServeHTTP(w, r)
			return
		}

		cloned := r.Clone(r.Context())
		cloned.Header = r.Header.Clone()
		cloned.Header.Set("Authorization", "Bearer "+token)
		next.ServeHTTP(w, cloned)
	})
}

func tokenFromCookie(r *http.Request, cookieName string) string {
	cookie, err := r.Cookie(cookieName)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(cookie.Value)
}

func tokenFromQuery(r *http.Request) string {
	for _, key := range []string{"access_token", "sse_token", "token"} {
		if token := strings.TrimSpace(r.URL.Query().Get(key)); token != "" {
			return token
		}
	}
	return ""
}
