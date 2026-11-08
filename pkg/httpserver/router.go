package httpserver

import (
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"
	"github.com/go-chi/cors"
	"github.com/go-chi/httprate"
	"github.com/unrolled/secure"

	"github.com/livento/livento/pkg/config"
	liventometrics "github.com/livento/livento/pkg/metrics"
	"github.com/livento/livento/pkg/middleware"
)

// NewBaseRouter creates a chi.Router with a standard middleware stack for production.
func NewBaseRouter(cfg config.HTTPServerConfig, logger *slog.Logger) *chi.Mux {
	return NewBaseRouterWithRateLimitStore(cfg, logger, nil)
}

// NewBaseRouterWithRateLimitStore applies a replica-safe logical quota when a
// shared store is provided. NewBaseRouter remains available for isolated local
// tests and single-process tools that intentionally use the legacy local gate.
//
// extra middlewares are installed after the base chain and before /metrics is registered: chi panics
// if Use is called once a route exists, so callers cannot add them to the returned mux.
func NewBaseRouterWithRateLimitStore(cfg config.HTTPServerConfig, logger *slog.Logger, store middleware.RateLimitStore, extra ...func(http.Handler) http.Handler) *chi.Mux {
	r := chi.NewRouter()

	// 1. Request identity
	r.Use(chimw.RequestID)

	// 2. Client IP
	// Production ingress is Cloudflare -> ALB. Trust only Cloudflare's
	// single-value header; never accept a client-seeded X-Forwarded-For chain.
	r.Use(middleware.TrustedRealIP(cfg.AppEnv == "production"))

	// 3. Panic recovery
	r.Use(chimw.Recoverer)

	// 4. Security headers
	r.Use(SecurityHeaders(cfg))

	// 5. CORS - top-level
	r.Use(cors.Handler(cors.Options{
		AllowedOrigins:   cfg.AllowedOrigins,
		AllowedMethods:   []string{"GET", "POST", "PUT", "PATCH", "DELETE", "OPTIONS"},
		AllowedHeaders:   []string{"Accept", "Authorization", "Content-Type", "Idempotency-Key", "X-CSRF-Token", "X-Livento-Client", "X-Request-ID", "X-Support-Token"},
		ExposedHeaders:   []string{"X-Request-ID", "RateLimit-Limit", "RateLimit-Remaining", "RateLimit-Reset", "Retry-After"},
		AllowCredentials: cfg.AllowCredentials,
		MaxAge:           300,
	}))

	// 6. Logging. OpenTelemetry wraps the final handler in Run so every router
	// shape is instrumented exactly once.
	r.Use(middleware.Logger(logger)) // Using our custom slog middleware

	// 7. Timeout
	// Ensure this is slightly less than the Server's WriteTimeout to allow writing a timeout response.
	r.Use(chimw.Timeout(cfg.WriteTimeout - 1*time.Second))

	// 8. Rate limit global
	if cfg.RateLimitGlobalMinute > 0 {
		if store != nil || cfg.RateLimitFailClosed {
			r.Use(middleware.SharedRateLimit(middleware.SharedRateLimitOptions{
				Store:         store,
				Limit:         int64(cfg.RateLimitGlobalMinute),
				Window:        time.Minute,
				Scope:         "global",
				FailClosed:    cfg.RateLimitFailClosed,
				ExcludedPaths: []string{"/healthz", "/readyz", "/metrics"},
				Logger:        logger,
			}))
		} else {
			r.Use(httprate.LimitByIP(cfg.RateLimitGlobalMinute, 1*time.Minute))
		}
	}

	// 9. JSON APIs stay small; large media uploads use signed object-storage URLs.
	maxBodyBytes := cfg.MaxBodyBytes
	if maxBodyBytes <= 0 {
		maxBodyBytes = 1 << 20
	}
	r.Use(BodyLimit(maxBodyBytes))

	// 10. Compression
	r.Use(chimw.Compress(5))

	r.Use(extra...)

	r.Handle("/metrics", liventometrics.Handler(cfg))

	return r
}

// SecurityHeaders applies standard security headers using unrolled/secure.
func SecurityHeaders(cfg config.HTTPServerConfig) func(http.Handler) http.Handler {
	secureMiddleware := secure.New(secure.Options{
		FrameDeny:             true,
		ContentTypeNosniff:    true,
		BrowserXssFilter:      true,
		ReferrerPolicy:        "strict-origin-when-cross-origin",
		SSLRedirect:           cfg.AppEnv == "production",
		STSSeconds:            31536000,
		STSIncludeSubdomains:  true,
		STSPreload:            true,
		ContentSecurityPolicy: "default-src 'self'; frame-ancestors 'none'; object-src 'none'; base-uri 'self'",
	})

	return secureMiddleware.Handler
}

// BodyLimit limits the maximum size of a request body.
func BodyLimit(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			next.ServeHTTP(w, r)
		})
	}
}
