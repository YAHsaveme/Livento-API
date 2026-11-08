package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"

	usageconfig "github.com/livento/livento/cmd/usage-service/internal/config"
	usageconsumer "github.com/livento/livento/cmd/usage-service/internal/delivery/consumer"
	usagehttp "github.com/livento/livento/cmd/usage-service/internal/delivery/http"
	"github.com/livento/livento/cmd/usage-service/internal/repository"
	"github.com/livento/livento/cmd/usage-service/internal/usecase"
	pkgconfig "github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/httpserver"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
)

var version = "dev"

type dbPinger interface {
	Ping(ctx context.Context) error
}

func main() {
	cfg := usageconfig.Load()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLogLevel(cfg.RequestLogLevel),
	}))
	slog.SetDefault(logger)

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(rootCtx, "usage-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	logger.Info("starting usage-service",
		"version", version,
		"kafka_enabled", cfg.KafkaEnabled,
		"topics", cfg.NormalizedTopics(),
	)

	dbPool, err := database.NewPostgresPool(rootCtx, pkgconfig.LoadDatabaseConfig())
	if err != nil {
		logger.Error("failed to connect usage-service to database", "error", err)
		os.Exit(1)
	}
	defer database.Close(dbPool)

	usageRepo := repository.NewPostgresUsageRepository(dbPool)
	budgetRepo := repository.NewPostgresBudgetRepository(dbPool)
	budgetService := usecase.NewBudgetService(budgetRepo, usecase.BudgetServiceOptions{})
	budgetHandler := usagehttp.NewBudgetHandler(budgetService, cfg.BudgetInternalSecret)
	publisher, closePublisher := buildUsagePublisher(cfg, logger)
	defer closePublisher()

	billingUsecase := usecase.NewBillingConsumer(usageRepo, publisher, logger, usecase.BillingConsumerOptions{})
	billingConsumer := usageconsumer.NewBillingConsumer(billingUsecase, logger)
	startUsageConsumers(rootCtx, cfg, billingConsumer.Handle, logger)

	liveCreditHandler := startLiveCredit(rootCtx, cfg, dbPool, logger)

	router := buildRouter(cfg, dbPool, budgetHandler, liveCreditHandler)
	// The credit wallet (photo/video credit) is independent of LIVE_CREDIT_ENABLED: plan purchases grant into it.
	mountCreditWallet(router, usagehttp.NewCreditWalletHandler(repository.NewPostgresCreditWallet(dbPool), cfg.LiveCreditInternalSecret))
	addr := fmt.Sprintf(":%s", cfg.Port)
	if err := httpserver.Run(rootCtx, addr, router, logger, cfg.ReadHeaderTimeout, cfg.ReadTimeout, cfg.WriteTimeout, cfg.IdleTimeout, cfg.ShutdownTimeout); err != nil {
		logger.Error("usage-service server error", "error", err)
		os.Exit(1)
	}

	logger.Info("usage-service stopped")
}

func buildUsagePublisher(cfg usageconfig.Config, logger *slog.Logger) (usecase.EventPublisher, func()) {
	if !cfg.PublishRecordedEvents {
		logger.Info("billing usage recorded event publishing disabled")
		return nil, func() {}
	}
	producer := eventbus.NewProducer(pkgconfig.LoadKafkaConfig(), logger)
	return producer, func() {
		if err := producer.Close(); err != nil {
			logger.Warn("failed to close usage event publisher", "error", err)
		}
	}
}

func startUsageConsumers(ctx context.Context, cfg usageconfig.Config, handler eventbus.MessageHandler, logger *slog.Logger) {
	if !cfg.KafkaEnabled {
		logger.Info("usage billing consumer disabled")
		return
	}

	kafkaCfg := pkgconfig.LoadKafkaConfig()
	kafkaCfg.GroupID = cfg.KafkaGroupID
	for _, topic := range cfg.NormalizedTopics() {
		topic := topic
		go runUsageConsumer(ctx, kafkaCfg, topic, handler, cfg.ConsumerRestartBackoff, logger)
		logger.Info("usage billing consumer started", "topic", topic, "group_id", kafkaCfg.GroupID)
	}
}

func runUsageConsumer(ctx context.Context, kafkaCfg pkgconfig.KafkaConfig, topic string, handler eventbus.MessageHandler, restartBackoff time.Duration, logger *slog.Logger) {
	if restartBackoff <= 0 {
		restartBackoff = 2 * time.Second
	}
	for {
		if ctx.Err() != nil {
			return
		}

		consumer := eventbus.NewConsumer(kafkaCfg, topic, handler, logger)
		err := consumer.Start(ctx)
		if closeErr := consumer.Close(); closeErr != nil {
			logger.Warn("failed to close usage billing consumer", "topic", topic, "error", closeErr)
		}
		if ctx.Err() != nil {
			return
		}

		logger.Error("usage billing consumer stopped unexpectedly",
			"topic", topic,
			"error", err,
			"restart_backoff", restartBackoff.String(),
		)
		select {
		case <-ctx.Done():
			return
		case <-time.After(restartBackoff):
		}
	}
}

// startLiveCredit wires P0-FB-018 only when LIVE_CREDIT_ENABLED is set. Disabled, it returns nil:
// no worker runs, no route is mounted and no Live Credit table is touched.
func startLiveCredit(ctx context.Context, cfg usageconfig.Config, db *pgxpool.Pool, logger *slog.Logger) *usagehttp.LiveCreditHandler {
	if !cfg.LiveCreditEnabled {
		logger.Info("live credit disabled")
		return nil
	}
	creditCfg := usecase.LiveCreditConfig{
		BillingStartEnabled: cfg.LiveCreditBillingStartEnabled, ClosingReserveMS: int64(cfg.LiveCreditClosingReserveMS),
		LeaseMS: int64(cfg.LiveCreditLeaseMS), ReconciliationWait: cfg.LiveCreditReconciliationWait,
		HealthStaleness: time.Duration(cfg.LiveCreditHealthStalenessMS) * time.Millisecond, IntakeBatch: cfg.LiveCreditIntakeBatch,
		SupervisorEnabled: cfg.FailureSupervisorEnabled,
		// Same variable and default as ai-connector's lease loop: the go-live pre-check must use the floor the runtime enforces.
		GoLiveMinLeaseMS: pkgconfig.GetEnvDuration("LIVE_CREDIT_RENEW_MARGIN", 15*time.Second).Milliseconds(),
	}
	if err := creditCfg.Validate(); err != nil {
		logger.Error("invalid live credit configuration", "error", err)
		os.Exit(1)
	}
	repo := repository.NewPostgresLiveCreditRepository(db)
	if cfg.FailureSupervisorEnabled {
		if err := repo.CheckSupervisorTerminalReadable(ctx); err != nil {
			// Loud, never silent: settlement and leases fail (and are retried) until the grant exists.
			logger.Error("failure supervisor is enabled but the terminal table is not readable: settlement and leases will fail until it is granted", "error", err)
		}
	}
	settlement := usecase.NewLiveCreditSettlement(repo, repo, creditCfg, nil)
	intake := usecase.NewLiveCreditIntake(repo, settlement, creditCfg, nil, logger)
	leases := usecase.NewLiveCreditLeases(repo, settlement, repo, creditCfg, nil)
	go usecase.RunLiveCreditWorker(ctx, intake, cfg.LiveCreditPollInterval, logger)
	logger.Info("live credit enabled",
		"billing_start_enabled", cfg.LiveCreditBillingStartEnabled,
		"closing_reserve_ms", cfg.LiveCreditClosingReserveMS,
		"closing_reserve_note", "default confirmed by Anh 2026-10-03",
	)
	return usagehttp.NewLiveCreditHandler(leases, cfg.LiveCreditInternalSecret)
}

func buildRouter(cfg usageconfig.Config, db dbPinger, budgetHandler *usagehttp.BudgetHandler, liveCreditHandler *usagehttp.LiveCreditHandler) chi.Router {
	r := chi.NewRouter()
	if pool, ok := db.(*pgxpool.Pool); ok && pool != nil { // nil in unit tests
		r.Use(pkgmiddleware.CurrentWorkspaceMembership(pool))
	}
	r.Use(chimiddleware.RequestID)
	r.Use(pkgmiddleware.TrustedRealIP(strings.EqualFold(pkgconfig.GetEnv("APP_ENV", "development"), "production")))
	r.Use(chimiddleware.Logger)
	r.Use(chimiddleware.Recoverer)

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"service": "usage-service",
		})
	})

	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := db.Ping(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]any{
				"status":  "not_ready",
				"service": "usage-service",
				"error":   err.Error(),
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"status":        "ready",
			"service":       "usage-service",
			"kafka_enabled": cfg.KafkaEnabled,
			"topics":        cfg.NormalizedTopics(),
		})
	})

	if budgetHandler != nil {
		r.Route("/api/v1/workspaces/{tenantID}/budget", func(r chi.Router) {
			r.Use(pkgmiddleware.Auth(pkgconfig.LoadJWTConfig()))
			r.Use(pkgmiddleware.WorkspaceContext)
			r.Get("/summary", budgetHandler.GetSummary)
			r.Get("/policy", budgetHandler.GetPolicy)
			r.Put("/policy", budgetHandler.UpdatePolicy)
		})
		r.Post("/internal/v1/budget/evaluate", budgetHandler.Evaluate)
		r.Post("/internal/v1/budget/reservations/{requestID}/release", budgetHandler.Release)
	}

	if liveCreditHandler == nil && cfg.MerchantOutcomesEnabled {
		// P0-FB-021 A3: Live Credit is off; say so explicitly instead of a bare 404 (indistinguishable from an outage).
		r.Route("/api/v1/workspaces/{tenantID}/live-credits", func(r chi.Router) {
			r.Use(pkgmiddleware.Auth(pkgconfig.LoadJWTConfig()))
			r.Use(pkgmiddleware.WorkspaceContext)
			r.Get("/summary", usagehttp.LiveCreditsDisabledSummary)
		})
	}

	if liveCreditHandler != nil {
		r.Route("/api/v1/workspaces/{tenantID}/live-credits", func(r chi.Router) {
			r.Use(pkgmiddleware.Auth(pkgconfig.LoadJWTConfig()))
			r.Use(pkgmiddleware.WorkspaceContext)
			r.Get("/summary", liveCreditHandler.GetSummary)
		})
		r.Post("/internal/v1/live-credits/leases", liveCreditHandler.IssueLease)
		r.Post("/internal/v1/live-credits/grants", liveCreditHandler.Grant)
		r.Post("/internal/v1/live-credits/clawbacks", liveCreditHandler.Clawback)
		r.Post("/internal/v1/live-credits/deductions", liveCreditHandler.Deduct)
		r.Get("/internal/v1/live-credits/tenants/{tenantID}/summary", liveCreditHandler.GetTenantSummaryInternal)
		r.Get("/internal/v1/live-credits/tenants/{tenantID}/admin-view", liveCreditHandler.AdminView)
		r.Get("/internal/v1/live-credits/tenants/{tenantID}/go-live-check", liveCreditHandler.GoLiveCheckInternal)
		if cfg.FailureSupervisorEnabled {
			r.Post("/internal/v1/live-credits/liveness", liveCreditHandler.RecordLiveness)
		}
	}

	return r
}

// mountCreditWallet adds the internal credit wallet routes (internal secret, like the live-credit routes).
func mountCreditWallet(r chi.Router, h *usagehttp.CreditWalletHandler) {
	r.Post("/internal/v1/credit-wallet/grants", h.Grant)
	r.Post("/internal/v1/credit-wallet/consumptions", h.Consume)
	r.Post("/internal/v1/credit-wallet/refunds", h.Refund)
	r.Post("/internal/v1/credit-wallet/clawbacks", h.Clawback)
	r.Get("/internal/v1/credit-wallet/tenants/{tenantID}/summary", h.Summary)
	r.Get("/internal/v1/credit-wallet/tenants/{tenantID}/admin-view", h.AdminView)
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func parseLogLevel(raw string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}
