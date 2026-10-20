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

	"github.com/livento/livento/pkg/httpserver"

	"github.com/go-chi/chi/v5"

	httpdelivery "github.com/livento/livento/cmd/tenant-service/internal/delivery/http"
	"github.com/livento/livento/cmd/tenant-service/internal/notification"
	"github.com/livento/livento/cmd/tenant-service/internal/repository"
	"github.com/livento/livento/cmd/tenant-service/internal/usecase"
	"github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/mailer"
	"github.com/livento/livento/pkg/middleware"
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
	stopTracing, err := observability.BootstrapTracing(rootCtx, "tenant-service", version)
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
	port := config.GetEnv("PORT", "8002")

	ctx, cancel := context.WithTimeout(rootCtx, 10*time.Second)
	defer cancel()

	dbPool, err := database.NewPostgresPool(ctx, dbCfg)
	if err != nil {
		log.Fatalf("failed to connect to database: %v", err)
	}
	defer database.Close(dbPool)

	tenantRepo := repository.NewPostgresTenantRepository(dbPool)
	smtpConfig := config.LoadSMTPConfig()
	invitationNotifier := notification.NewEmailNotifier(
		mailer.NewSMTPMailer(smtpConfig.Host, smtpConfig.Port, smtpConfig.Username, smtpConfig.Password, smtpConfig.Sender,
			mailer.WithReplyTo(smtpConfig.ReplyTo)),
	)
	tenantUsecase := usecase.NewTenantUsecase(
		tenantRepo,
		usecase.WithInvitationNotifier(invitationNotifier),
		usecase.WithPublicWebURL(config.GetEnv("PUBLIC_WEB_URL", "http://localhost:5173")),
		usecase.WithInvitationTTL(config.GetEnvDuration("WORKSPACE_INVITATION_TTL", 72*time.Hour)),
	)
	tenantHandler := httpdelivery.NewTenantHandler(tenantUsecase, jwtCfg)

	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Logger(logger))
	r.Use(middleware.Recovery(logger))

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("OK"))
	})
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("READY"))
	})

	tenantHandler.RegisterRoutes(r)

	addr := fmt.Sprintf(":%s", port)
	if err := httpserver.Run(rootCtx, addr, r, logger, 5*time.Second, 10*time.Second, 10*time.Second, 60*time.Second, 10*time.Second); err != nil {
		logger.Error("server error", "error", err)
		os.Exit(1)
	}
}
