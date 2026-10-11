package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/livento/livento/cmd/realtime-gateway/internal/broker"
	gatewayconfig "github.com/livento/livento/cmd/realtime-gateway/internal/config"
	consumerdelivery "github.com/livento/livento/cmd/realtime-gateway/internal/delivery/consumer"
	httpdelivery "github.com/livento/livento/cmd/realtime-gateway/internal/delivery/http"
	"github.com/livento/livento/cmd/realtime-gateway/internal/observability"
	"github.com/livento/livento/cmd/realtime-gateway/internal/repository"
	pkgconfig "github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/httpserver"
	liventometrics "github.com/livento/livento/pkg/metrics"
	liventomw "github.com/livento/livento/pkg/middleware"
	pkgobservability "github.com/livento/livento/pkg/observability"
	"github.com/livento/livento/pkg/response"
)

var version = "dev"

func main() {
	cfg := gatewayconfig.Load()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: parseLogLevel(cfg.RequestLogLevel),
	}))
	slog.SetDefault(logger)

	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := pkgobservability.BootstrapTracing(rootCtx, "realtime-gateway", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	logger.Info("starting realtime-gateway",
		"version", version,
		"kafka_enabled", cfg.KafkaEnabled,
		"kafka_group_id", cfg.EffectiveKafkaGroupID(),
		"kafka_group_scope", cfg.KafkaGroupScope,
		"topics", cfg.NormalizedTopics(),
	)

	hub := broker.NewHub(broker.Options{
		SubscriberBuffer: cfg.SubscriberBuffer,
		ReplayLimit:      cfg.ReplayLimit,
		Logger:           logger,
	})
	tenantAccessStore, closeTenantAccessStore := buildTenantAccessStore(rootCtx, cfg, logger)
	defer closeTenantAccessStore()
	eventSubscriber := buildEventSubscriber(cfg, hub, logger)
	defer eventSubscriber.Close()
	realtimeCollector := observability.NewRealtimeCollector(hub, eventSubscriber)
	prometheus.MustRegister(realtimeCollector)
	defer prometheus.Unregister(realtimeCollector)

	sseHandler := httpdelivery.NewSSEHandler(hub, logger, httpdelivery.SSEHandlerOptions{
		HeartbeatInterval: cfg.HeartbeatInterval,
		ReconnectRetry:    cfg.ReconnectRetry,
		InternalSecret:    cfg.InternalSecret,
		SubscriberStats: func() any {
			return eventSubscriber.Stats()
		},
		AccessValidator: httpdelivery.NewAccessValidator(httpdelivery.AccessValidatorOptions{
			Mode:                cfg.TenantValidationMode,
			TenantAccessStore:   tenantAccessStore,
			TenantLookupTimeout: cfg.TenantLookupTimeout,
			Logger:              logger,
		}),
	})

	if err := eventSubscriber.Start(rootCtx); err != nil {
		logger.Error("failed to start realtime event subscriber", "error", err)
		os.Exit(1)
	}

	router := buildRouter(cfg, sseHandler, logger)
	server := &http.Server{
		Addr:              fmt.Sprintf(":%s", cfg.Port),
		Handler:           httpserver.InstrumentHandler(router),
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		ReadTimeout:       cfg.ReadTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    1 << 20,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("realtime-gateway listening", "port", cfg.Port)
		if err := server.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case <-rootCtx.Done():
		logger.Info("realtime-gateway shutting down")
	case err := <-errCh:
		if err != nil {
			logger.Error("realtime-gateway failed", "error", err)
			os.Exit(1)
		}
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), cfg.ShutdownTimeout)
	defer cancel()
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Error("realtime-gateway forced to shutdown", "error", err)
		os.Exit(1)
	}

	logger.Info("realtime-gateway stopped")
}

func buildRouter(cfg gatewayconfig.Config, sseHandler *httpdelivery.SSEHandler, logger *slog.Logger) chi.Router {
	r := chi.NewRouter()
	r.Use(liventomw.RequestID)
	r.Use(liventomw.Logger(logger))
	r.Use(liventomw.Recovery(logger))
	r.Use(cors(cfg.AllowedOrigins))

	r.Get("/healthz", func(w http.ResponseWriter, r *http.Request) {
		response.JSON(w, r, http.StatusOK, map[string]any{"status": "ok", "service": "realtime-gateway"})
	})
	r.Get("/readyz", func(w http.ResponseWriter, r *http.Request) {
		if cfg.KafkaEnabled {
			checkCtx, cancel := context.WithTimeout(r.Context(), cfg.KafkaReadyTimeout)
			defer cancel()
			if err := eventbus.CheckKafkaBrokers(checkCtx, pkgconfig.LoadKafkaConfig()); err != nil {
				response.JSON(w, r, http.StatusServiceUnavailable, map[string]any{
					"status":  "not_ready",
					"service": "realtime-gateway",
					"reason":  "kafka_unavailable",
				})
				return
			}
		}
		response.JSON(w, r, http.StatusOK, map[string]any{
			"status":        "ready",
			"service":       "realtime-gateway",
			"kafka_enabled": cfg.KafkaEnabled,
		})
	})
	r.Handle("/metrics", liventometrics.Handler(pkgconfig.LoadHTTPServerConfig()))

	registerPublic := func(r chi.Router) {
		if cfg.RequireAuth {
			r.Use(httpdelivery.AuthMiddleware(pkgconfig.LoadJWTConfig(), httpdelivery.AuthMiddlewareOptions{
				AllowQueryToken: cfg.AllowQueryToken,
				CookieName:      cfg.AuthCookieName,
			}))
		}
		sseHandler.RegisterPublicRoutes(r)
	}
	registerRoutes := func(r chi.Router) {
		r.Group(registerPublic)
		if cfg.EnableInternalRoutes {
			sseHandler.RegisterInternalRoutes(r)
		}
	}

	registerRoutes(r)
	r.Route("/api/v1/realtime", registerRoutes)

	return r
}

func buildEventSubscriber(cfg gatewayconfig.Config, hub *broker.Hub, logger *slog.Logger) *consumerdelivery.Subscriber {
	var factory consumerdelivery.ConsumerFactory
	if cfg.KafkaEnabled {
		kafkaCfg := pkgconfig.LoadKafkaConfig()
		kafkaCfg.GroupID = cfg.EffectiveKafkaGroupID()
		factory = func(topic string, handler eventbus.MessageHandler) consumerdelivery.TopicConsumer {
			// A consumer that joined before its topic had partitions would keep zero forever (Studio
			// then never receives comments). REALTIME_KAFKA_PARTITION_WATCH=true makes it re-check
			// every 5s; it stays opt-in because with broker auto-creation OFF a missing topic would
			// make the whole shared group rejoin repeatedly.
			var options []eventbus.ConsumerOption
			if strings.EqualFold(strings.TrimSpace(os.Getenv("REALTIME_KAFKA_PARTITION_WATCH")), "true") {
				options = append(options, eventbus.WithPartitionWatch())
			}
			if cfg.UsesInstanceKafkaGroup() {
				options = append(options, eventbus.WithStartAtLatest())
			}
			return eventbus.NewConsumer(kafkaCfg, topic, handler, logger, options...)
		}
	}
	return consumerdelivery.NewSubscriber(consumerdelivery.SubscriberOptions{
		Enabled:        cfg.KafkaEnabled,
		Topics:         cfg.NormalizedTopics(),
		Factory:        factory,
		Relay:          consumerdelivery.NewRelayWithOptions(hub, logger, consumerdelivery.RelayOptions{DedupeWindow: cfg.EventDedupeWindow}),
		RestartBackoff: cfg.SubscriberBackoff,
		Logger:         logger,
	})
}

func buildTenantAccessStore(ctx context.Context, cfg gatewayconfig.Config, logger *slog.Logger) (httpdelivery.TenantAccessStore, func()) {
	if tenantValidationDisabled(cfg.TenantValidationMode) {
		logger.Warn("realtime tenant access validation disabled")
		return nil, func() {}
	}

	switch strings.ToLower(strings.TrimSpace(cfg.TenantAccessSource)) {
	case "", "database", "db", "postgres", "postgresql":
		dbCtx, cancel := context.WithTimeout(ctx, cfg.TenantLookupTimeout)
		dbPool, err := database.NewPostgresPool(dbCtx, pkgconfig.LoadDatabaseConfig())
		cancel()
		if err != nil {
			logger.Error("failed to initialize realtime tenant access store", "error", err)
			os.Exit(1)
		}
		logger.Info("realtime tenant access validation enabled", "source", "database")
		return repository.NewTenantAccessRepository(dbPool), func() {
			database.Close(dbPool)
		}
	case "jwt", "claims", "claim", "none", "disabled":
		logger.Info("realtime tenant access validation will use JWT claims only", "source", cfg.TenantAccessSource)
		return nil, func() {}
	default:
		logger.Warn("unknown realtime tenant access source, falling back to JWT claims only", "source", cfg.TenantAccessSource)
		return nil, func() {}
	}
}

func tenantValidationDisabled(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "disabled", "off", "none":
		return true
	default:
		return false
	}
}

func cors(allowedOrigins []string) func(http.Handler) http.Handler {
	allowed := make(map[string]struct{}, len(allowedOrigins))
	allowAll := false
	for _, origin := range allowedOrigins {
		origin = strings.TrimSpace(origin)
		if origin == "" {
			continue
		}
		if origin == "*" {
			allowAll = true
			continue
		}
		allowed[origin] = struct{}{}
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			origin := strings.TrimSpace(r.Header.Get("Origin"))
			if allowAll && origin != "" {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
			} else if allowAll {
				w.Header().Set("Access-Control-Allow-Origin", "*")
			} else if _, ok := allowed[origin]; ok {
				w.Header().Set("Access-Control-Allow-Origin", origin)
				w.Header().Set("Vary", "Origin")
			}
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Last-Event-ID, X-Request-ID, X-Tenant-ID, X-Workspace-ID, X-Livento-Internal-Secret, X-Realtime-Internal-Secret")
			w.Header().Set("Access-Control-Expose-Headers", "X-Request-ID")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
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
