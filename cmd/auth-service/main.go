package main

import (
	"context"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google"

	"github.com/livento/livento/cmd/auth-service/internal/accountstate"
	deliveryhttp "github.com/livento/livento/cmd/auth-service/internal/delivery/http"
	"github.com/livento/livento/cmd/auth-service/internal/repository"
	"github.com/livento/livento/cmd/auth-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/httpserver"
	"github.com/livento/livento/pkg/mailer"
	liventomiddleware "github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
)

var version = "dev"

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))
	slog.SetDefault(logger)
	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(rootCtx, "auth-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	dbCfg := config.LoadDatabaseConfig()
	jwtCfg := config.LoadJWTConfig()
	redisCfg := config.LoadRedisConfig()
	googleCfg := config.LoadGoogleOAuthConfig()
	serverCfg := config.LoadServerConfig()
	httpCfg := config.LoadHTTPServerConfig()

	ctx, cancel := context.WithTimeout(rootCtx, 10*time.Second)
	defer cancel()

	dbPool, err := database.NewPostgresPool(ctx, dbCfg)
	if err != nil {
		log.Fatalf("Failed to connect to database: %v", err)
	}
	defer database.Close(dbPool)

	authRepo := repository.NewPostgresAuthRepo(dbPool)

	redisClient, err := database.NewRedisClient(ctx, redisCfg)
	if err != nil {
		log.Fatalf("Failed to connect to redis: %v", err)
	}
	defer func() {
		if err := redisClient.Close(); err != nil {
			logger.Warn("failed to close redis client", "error_kind", "redis_close")
		}
	}()
	tokenRepo := repository.NewRedisTokenRepo(redisClient)

	var oauth2Cfg *oauth2.Config
	if googleCfg.ClientID != "" && googleCfg.ClientSecret != "" {
		oauth2Cfg = &oauth2.Config{
			ClientID:     googleCfg.ClientID,
			ClientSecret: googleCfg.ClientSecret,
			RedirectURL:  googleCfg.RedirectURL,
			Scopes: []string{
				"https://www.googleapis.com/auth/userinfo.email",
				"https://www.googleapis.com/auth/userinfo.profile",
			},
			Endpoint: google.Endpoint,
		}
	}

	smtpCfg := config.LoadSMTPConfig()
	mailerSvc := mailer.NewSMTPMailer(smtpCfg.Host, smtpCfg.Port, smtpCfg.Username, smtpCfg.Password, smtpCfg.Sender,
		mailer.WithReplyTo(smtpCfg.ReplyTo))

	authUsecase := usecase.NewAuthUsecase(authRepo, tokenRepo, jwtCfg, oauth2Cfg, mailerSvc)

	// Create base router with global middleware
	rateLimitStore := liventomiddleware.NewRedisRateLimitStore(redisClient, httpCfg.RateLimitRedisPrefix)
	r := httpserver.NewBaseRouterWithRateLimitStore(httpCfg, logger, rateLimitStore)

	r.Get("/healthz", func(w http.ResponseWriter, req *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		checkCtx, checkCancel := context.WithTimeout(req.Context(), 2*time.Second)
		defer checkCancel()
		if err := dbPool.Ping(checkCtx); err != nil {
			http.Error(w, "database not ready", http.StatusServiceUnavailable)
			return
		}
		if err := redisClient.Ping(checkCtx).Err(); err != nil {
			http.Error(w, "redis not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("READY"))
	})

	// Mount auth routes (with their specific local middleware) under /auth or root
	accountstate.Register(r, dbPool)
	// Since NewAuthHandler registers directly on the given router, we can wrap it in a group if needed
	// For now, it registers on root
	deliveryhttp.NewAuthHandler(
		r,
		authUsecase,
		oauth2Cfg,
		// AUTH_COOKIE_SECURE overrides the APP_ENV default, so a deployment that serves HTTPS but cannot run
		// APP_ENV=production (which forces DB/Redis/Kafka TLS) can still mark its cookies Secure.
		deliveryhttp.WithSecureCookies(config.GetEnvBool("AUTH_COOKIE_SECURE", httpCfg.AppEnv == "production")),
		deliveryhttp.WithRefreshCookieTTL(jwtCfg.RefreshTTL),
		deliveryhttp.WithWebBaseURL(config.GetEnv("AUTH_WEB_BASE_URL", "")),
	)

	addr := fmt.Sprintf(":%s", serverCfg.Port)

	// Start server using the shared Run function
	if err := httpserver.Run(rootCtx, addr, r, logger, httpCfg.ReadHeaderTimeout, httpCfg.ReadTimeout, httpCfg.WriteTimeout, httpCfg.IdleTimeout, 10*time.Second); err != nil {
		logger.Error("server error", "error", err)
		os.Exit(1)
	}
}
