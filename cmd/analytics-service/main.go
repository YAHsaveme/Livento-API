package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/ClickHouse/clickhouse-go/v2"
	"github.com/go-chi/chi/v5"
	chimiddleware "github.com/go-chi/chi/v5/middleware"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/segmentio/kafka-go"

	analyticsconfig "github.com/livento/livento/cmd/analytics-service/internal/config"
	analyticsconsumer "github.com/livento/livento/cmd/analytics-service/internal/delivery/consumer"
	analyticshttp "github.com/livento/livento/cmd/analytics-service/internal/delivery/http"
	"github.com/livento/livento/cmd/analytics-service/internal/repository"
	"github.com/livento/livento/cmd/analytics-service/internal/usecase"
	analyticsmigration "github.com/livento/livento/cmd/analytics-service/migrations"
	pkgconfig "github.com/livento/livento/pkg/config"
	"github.com/livento/livento/pkg/database"
	"github.com/livento/livento/pkg/eventbus"
	"github.com/livento/livento/pkg/httpserver"
	pkgmiddleware "github.com/livento/livento/pkg/middleware"
	"github.com/livento/livento/pkg/observability"
)

var version = "dev"

type pinger interface{ PingContext(context.Context) error }

func main() {
	cfg := analyticsconfig.Load()
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: parseLogLevel(cfg.LogLevel)}))
	slog.SetDefault(logger)
	rootCtx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	stopTracing, err := observability.BootstrapTracing(rootCtx, "analytics-service", version)
	if err != nil {
		logger.Error("failed to initialize tracing", "error_kind", "otel_initialization", "reason", err.Error())
		os.Exit(1)
	}
	defer func() {
		if err := stopTracing(); err != nil {
			logger.Error("failed to flush tracing", "error_kind", "otel_shutdown")
		}
	}()

	db, err := openClickHouse(rootCtx, cfg)
	if err != nil {
		logger.Error("failed to connect analytics-service to ClickHouse", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	if cfg.MigrationsEnabled {
		migrator := analyticsmigration.New(db, analyticsmigration.Options{RawRetentionDays: cfg.RawRetentionDays, FactRetentionDays: cfg.FactRetentionDays})
		if err := migrator.Up(rootCtx); err != nil {
			logger.Error("failed to migrate ClickHouse analytics schema", "error", err)
			os.Exit(1)
		}
		logger.Info("ClickHouse analytics schema is current")
	}
	if cfg.MigrateOnly {
		logger.Info("analytics migration-only mode completed")
		return
	}

	repo := repository.NewClickHouseRepository(db)
	ingestor := usecase.NewIngestor(repo, cfg.ViewerHashSalt, nil)
	closeConsumers, err := startConsumers(rootCtx, cfg, ingestor, logger)
	if err != nil {
		logger.Error("failed to initialize secure analytics Kafka transport", "error", err)
		os.Exit(1)
	}
	defer closeConsumers()

	queryService := usecase.NewQueryService(repo, cfg.QueryTimeout)
	metricsService := usecase.NewMetricsService(repo, cfg.QueryTimeout)
	handlerOptions := []analyticshttp.HandlerOption{analyticshttp.WithMetricsService(metricsService)}
	var productPool *pgxpool.Pool
	if cfg.ProductUsageEnabled {
		if err := validateProductUsageConfig(cfg); err != nil {
			logger.Error("invalid product usage configuration", "error", err)
			os.Exit(1)
		}
		productPool, err = database.NewPostgresPool(rootCtx, pkgconfig.LoadDatabaseConfig())
		if err != nil {
			logger.Error("product usage PostgreSQL unavailable", "error_kind", "postgres_connect")
			os.Exit(1)
		}
		defer productPool.Close()
		handlerOptions = append(handlerOptions, analyticshttp.WithProductUsageService(usecase.NewProductUsageService(repository.NewProductConsentRepository(productPool), repo, cfg.ProductUsageSalt, cfg.ProductUsageRetentionDays)))
	}
	var webTrafficHandler *analyticshttp.WebTrafficIngestHandler
	var webTrafficRateLimitStore pkgmiddleware.RateLimitStore
	if cfg.WebTrafficEnabled || cfg.ProductUsageEnabled {
		if err := validateWebTrafficConfig(cfg); err != nil {
			logger.Error("invalid first-party web traffic configuration", "error", err)
			os.Exit(1)
		}
		redisCtx, redisCancel := context.WithTimeout(rootCtx, 5*time.Second)
		redisClient, redisErr := database.NewRedisClient(redisCtx, pkgconfig.LoadRedisConfig())
		redisCancel()
		if redisErr != nil {
			if cfg.WebTrafficRateLimitFailClosed || cfg.ProductUsageEnabled {
				logger.Error("failed to connect web traffic rate limit store", "error_kind", "redis_connect")
				os.Exit(1)
			}
			logger.Warn("web traffic rate limit store unavailable; development fail-open is active", "error_kind", "redis_connect")
		} else {
			defer func() {
				if err := redisClient.Close(); err != nil {
					logger.Warn("failed to close web traffic rate limit store", "error_kind", "redis_close")
				}
			}()
			webTrafficRateLimitStore = pkgmiddleware.NewRedisRateLimitStore(redisClient, "livento:ratelimit:web-traffic")
		}
		if cfg.WebTrafficEnabled {
			webTrafficService := usecase.NewWebTrafficService(
				repo, cfg.WebTrafficTenantID, cfg.WebTrafficSiteID,
				cfg.WebTrafficVisitorHashSalt, cfg.QueryTimeout, nil,
			)
			handlerOptions = append(handlerOptions, analyticshttp.WithWebTrafficService(webTrafficService))
			webTrafficHandler = analyticshttp.NewWebTrafficIngestHandler(webTrafficService, analyticshttp.WebTrafficIngestOptions{
				AllowedOrigins: cfg.WebTrafficAllowedOrigins, SecureCookie: cfg.WebTrafficSecureCookie,
				CookieMaxAgeDays: cfg.WebTrafficCookieMaxAgeDays, MaxBodyBytes: cfg.WebTrafficMaxBodyBytes,
			})
		}
	}
	handler := analyticshttp.NewHandler(queryService, cfg.QueryMaxRangeDays, handlerOptions...)
	var membership func(http.Handler) http.Handler
	if productPool != nil {
		membership = pkgmiddleware.CurrentWorkspaceMembership(productPool)
	}
	router := buildRouter(cfg, db, handler, webTrafficHandler, webTrafficRateLimitStore, membership)
	logger.Info("starting analytics-service", "version", version, "port", cfg.Port, "topics", cfg.NormalizedTopics())
	if err := httpserver.Run(rootCtx, ":"+cfg.Port, router, logger, 5*time.Second, 10*time.Second, 15*time.Second, 120*time.Second, cfg.ShutdownTimeout); err != nil {
		logger.Error("analytics-service server error", "error", err)
		os.Exit(1)
	}
}

func openClickHouse(ctx context.Context, cfg analyticsconfig.Config) (*sql.DB, error) {
	options, err := clickHouseOptions(cfg)
	if err != nil {
		return nil, err
	}
	db := clickhouse.OpenDB(options)
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(5)
	db.SetConnMaxLifetime(30 * time.Minute)
	pingCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(pingCtx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func clickHouseOptions(cfg analyticsconfig.Config) (*clickhouse.Options, error) {
	dsn := strings.TrimSpace(cfg.ClickHouseDSN)
	if dsn == "" {
		return nil, fmt.Errorf("CLICKHOUSE_DSN is required")
	}
	options, err := clickhouse.ParseDSN(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse CLICKHOUSE_DSN: %w", err)
	}
	if options.TLS == nil {
		if cfg.ClickHouseRequireTLS || strings.TrimSpace(cfg.ClickHouseTLSCACertPEM) != "" || strings.TrimSpace(cfg.ClickHouseTLSServerName) != "" {
			return nil, fmt.Errorf("ClickHouse TLS is required but CLICKHOUSE_DSN does not set secure=true")
		}
		return options, nil
	}
	if options.TLS.InsecureSkipVerify {
		return nil, fmt.Errorf("ClickHouse skip_verify is not allowed")
	}

	tlsConfig := options.TLS.Clone()
	tlsConfig.MinVersion = tls.VersionTLS12
	if serverName := strings.TrimSpace(cfg.ClickHouseTLSServerName); serverName != "" {
		tlsConfig.ServerName = serverName
	}
	if caPEM := strings.TrimSpace(cfg.ClickHouseTLSCACertPEM); caPEM != "" {
		roots, err := x509.SystemCertPool()
		if err != nil || roots == nil {
			roots = x509.NewCertPool()
		}
		if !roots.AppendCertsFromPEM([]byte(caPEM)) {
			return nil, fmt.Errorf("CLICKHOUSE_TLS_CA_PEM contains no valid certificate")
		}
		tlsConfig.RootCAs = roots
	}
	options.TLS = tlsConfig
	return options, nil
}

func buildRouter(
	cfg analyticsconfig.Config,
	db pinger,
	handler *analyticshttp.Handler,
	webTrafficHandler *analyticshttp.WebTrafficIngestHandler,
	rateLimitStore pkgmiddleware.RateLimitStore,
	productMembership ...func(http.Handler) http.Handler,
) chi.Router {
	r := chi.NewRouter()
	r.Use(chimiddleware.RequestID)
	r.Use(pkgmiddleware.TrustedRealIP(strings.EqualFold(pkgconfig.GetEnv("APP_ENV", "development"), "production")))
	r.Use(chimiddleware.Logger, chimiddleware.Recoverer)
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "service": "analytics-service"})
	})
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		ctx, cancel := context.WithTimeout(req.Context(), 2*time.Second)
		defer cancel()
		if err := db.PingContext(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "not_ready", "service": "analytics-service"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "service": "analytics-service", "consumer_enabled": cfg.KafkaEnabled, "topics": cfg.NormalizedTopics()})
	})
	if handler != nil {
		registerProductUsageRoutes(r, cfg, handler, rateLimitStore, productMembership)
		handler.RegisterPlatformAdminRoutes(r, os.Getenv("LIVENTO_PLATFORM_ADMIN_ANALYTICS_INTERNAL_SECRET"))
		r.Route("/api/v1/workspaces/{tenantID}/analytics", func(r chi.Router) {
			r.Use(pkgmiddleware.Auth(pkgconfig.LoadJWTConfig()))
			r.Use(pkgmiddleware.WorkspaceContext)
			handler.RegisterRoutes(r)
		})
	}
	if webTrafficHandler != nil {
		r.Route("/api/v1/analytics/web-traffic", func(r chi.Router) {
			r.Use(pkgmiddleware.SharedRateLimit(pkgmiddleware.SharedRateLimitOptions{
				Store: rateLimitStore, Limit: int64(cfg.WebTrafficRateLimitPerMinute),
				Window: time.Minute, Scope: "web-traffic", FailClosed: cfg.WebTrafficRateLimitFailClosed,
			}))
			r.Post("/consent", webTrafficHandler.Consent)
			r.Post("/events", webTrafficHandler.Collect)
		})
	}
	return r
}

func validateWebTrafficConfig(cfg analyticsconfig.Config) error {
	if !cfg.WebTrafficEnabled {
		return nil
	}
	if strings.TrimSpace(cfg.WebTrafficTenantID) == "" {
		return fmt.Errorf("ANALYTICS_WEB_TRAFFIC_TENANT_ID is required")
	}
	if strings.TrimSpace(cfg.WebTrafficSiteID) == "" {
		return fmt.Errorf("ANALYTICS_WEB_TRAFFIC_SITE_ID is required")
	}
	if len(cfg.WebTrafficVisitorHashSalt) < 32 {
		return fmt.Errorf("ANALYTICS_WEB_TRAFFIC_VISITOR_HASH_SALT must contain at least 32 characters")
	}
	if len(cfg.WebTrafficAllowedOrigins) == 0 {
		return fmt.Errorf("ANALYTICS_WEB_TRAFFIC_ALLOWED_ORIGINS must contain at least one exact origin")
	}
	for _, rawOrigin := range cfg.WebTrafficAllowedOrigins {
		origin := strings.TrimSuffix(strings.TrimSpace(rawOrigin), "/")
		parsed, err := url.Parse(origin)
		if err != nil || (parsed.Scheme != "https" && parsed.Scheme != "http") || parsed.Host == "" || parsed.Path != "" || parsed.RawQuery != "" || parsed.Fragment != "" {
			return fmt.Errorf("ANALYTICS_WEB_TRAFFIC_ALLOWED_ORIGINS contains invalid origin %q", rawOrigin)
		}
	}
	if cfg.WebTrafficRateLimitPerMinute < 1 || cfg.WebTrafficMaxBodyBytes < 1024 || cfg.WebTrafficMaxBodyBytes > 64<<10 {
		return fmt.Errorf("web traffic limits are outside the supported range")
	}
	return nil
}

func startConsumers(ctx context.Context, cfg analyticsconfig.Config, ingestor *usecase.Ingestor, logger *slog.Logger) (func(), error) {
	if !cfg.KafkaEnabled {
		return func() {}, nil
	}
	kafkaCfg := pkgconfig.LoadKafkaConfig()
	dialer, err := eventbus.NewKafkaDialer(kafkaCfg)
	if err != nil {
		return nil, err
	}
	dlq, err := analyticsconsumer.NewKafkaDeadLetterPublisher(kafkaCfg, "analytics.dead-letter")
	if err != nil {
		return nil, err
	}
	for _, topic := range cfg.NormalizedTopics() {
		topic := topic
		go superviseConsumer(ctx, kafkaCfg, dialer, cfg.KafkaGroupID, topic, cfg.ConsumerRestartBackoff, ingestor, dlq, logger)
	}
	return func() {
		if err := dlq.Close(); err != nil {
			logger.Warn("failed to close analytics dead-letter publisher", "error", err)
		}
	}, nil
}

func superviseConsumer(ctx context.Context, kafkaCfg pkgconfig.KafkaConfig, dialer *kafka.Dialer, groupID, topic string, backoff time.Duration, ingestor *usecase.Ingestor, dlq analyticsconsumer.DeadLetterPublisher, logger *slog.Logger) {
	if backoff <= 0 {
		backoff = 2 * time.Second
	}
	for ctx.Err() == nil {
		reader := kafka.NewReader(kafka.ReaderConfig{Brokers: kafkaCfg.Brokers, GroupID: groupID, Topic: topic, MinBytes: 1e3, MaxBytes: 10e6, CommitInterval: 0, Dialer: dialer})
		runner := analyticsconsumer.NewRunner(reader, ingestor, dlq, logger)
		err := runner.Run(ctx)
		_ = reader.Close()
		if ctx.Err() != nil {
			return
		}
		logger.Error("analytics consumer restarting", "topic", topic, "error", err, "backoff", backoff.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(backoff):
		}
	}
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func parseLogLevel(value string) slog.Level {
	switch strings.ToLower(strings.TrimSpace(value)) {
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
